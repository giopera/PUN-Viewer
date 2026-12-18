package pun

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/giopera/pun-viewer/backend/internal/config"
	"github.com/giopera/pun-viewer/backend/internal/conflate"
	"github.com/giopera/pun-viewer/backend/internal/db"
	"github.com/giopera/pun-viewer/backend/internal/netx"
	"github.com/giopera/pun-viewer/backend/internal/pyval"
)

// SpiderURL gives the per-spider GeoJSON of an ATP run.
func SpiderURL(latest map[string]any, spider string) string {
	out := pyval.Str(latest["output_url"]) // .../runs/<run_id>/output.zip
	base := out[:strings.LastIndex(out, "/")]
	return base + "/output/" + spider + ".geojson"
}

// ParseFeatures reads the PUN locations of an ATP GeoJSON file.
func ParseFeatures(path string) ([]Row, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var fc struct {
		Features []struct {
			Geometry *struct {
				Type        string        `json:"type"`
				Coordinates []json.Number `json:"coordinates"`
			} `json:"geometry"`
			Properties map[string]any `json:"properties"`
		} `json:"features"`
	}
	if err := pyval.Decode(data, &fc); err != nil {
		return nil, err
	}
	var out []Row
	for _, f := range fc.Features {
		ref := f.Properties["ref"]
		if f.Geometry == nil || f.Geometry.Type != "Point" || !pyval.Truthy(ref) || len(f.Geometry.Coordinates) < 2 {
			continue
		}
		lon, err1 := f.Geometry.Coordinates[0].Float64()
		lat, err2 := f.Geometry.Coordinates[1].Float64()
		if err1 != nil || err2 != nil || lon < -180 || lon > 180 || lat < -90 || lat > 90 || (lon == 0 && lat == 0) {
			continue
		}
		tags := map[string]any{}
		for k, v := range f.Properties {
			// ATP bookkeeping keys we do not need to keep.
			if k == "@source_uri" || k == "@spider" || pyval.Empty(v) {
				continue
			}
			tags[k] = v
		}
		out = append(out, Row{Ref: pyval.Str(ref), Lon: lon, Lat: lat, Tags: conflate.NormalizePUNTags(tags)})
	}
	return out, nil
}

// RunATP imports the latest ATP run if it is new. It returns true if data changed.
func RunATP(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, force bool) (bool, error) {
	http := netx.Client(cfg.UserAgent, 60*time.Second)
	resp, err := http.Get(cfg.ATPLatestURL)
	if err != nil {
		return false, err
	}
	if err := netx.Check(resp); err != nil {
		return false, err
	}
	var latest map[string]any
	err = json.NewDecoder(resp.Body).Decode(&latest)
	resp.Body.Close()
	if err != nil {
		return false, err
	}
	runID := pyval.Str(latest["run_id"])
	state, err := db.GetMap(ctx, pool, "atp")
	if err != nil {
		return false, err
	}
	if state["run_id"] == any(runID) && !force {
		slog.Info("ATP run already imported", "run", runID)
		return false, nil
	}
	dir := filepath.Join(cfg.DataDir, "atp")
	dest := filepath.Join(dir, runID+"-"+cfg.ATPSpider+".geojson")
	if _, err := os.Stat(dest); err != nil {
		url := SpiderURL(latest, cfg.ATPSpider)
		slog.Info("downloading", "url", url)
		if err := netx.Download(http, url, dest, ""); err != nil {
			return false, err
		}
	}
	rows, err := ParseFeatures(dest)
	if err != nil {
		return false, err
	}
	meta := map[string]any{"source": "atp", "run_id": runID, "run_start": latest["start_time"], "run_end": latest["end_time"]}
	stored, err := Store(ctx, cfg, pool, rows, meta, force)
	if err != nil || !stored {
		return false, err
	}
	// Keep only the latest two raw files.
	files, _ := filepath.Glob(filepath.Join(dir, "*-"+cfg.ATPSpider+".geojson"))
	sort.Strings(files)
	for i := 0; i < len(files)-2; i++ {
		os.Remove(files[i])
	}
	return true, nil
}
