// Package export writes the comparison as an OSM PBF snapshot (opens in JOSM
// and QGIS): one node per row with pun:*, osm:* and match:* tags.
package export

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/giopera/pun-viewer/backend/internal/config"
	"github.com/giopera/pun-viewer/backend/internal/db"
	"github.com/giopera/pun-viewer/backend/internal/netx"
	"github.com/giopera/pun-viewer/backend/internal/pyval"
)

// MaxValue is the OSM limit for tag values, in characters (libosmium refuses longer ones).
const MaxValue = 255

// tagList is an ordered tag set; setting an existing key keeps its position.
type tagList struct {
	tags []Tag
	pos  map[string]int
}

func (t *tagList) set(k, v string) {
	if t.pos == nil {
		t.pos = map[string]int{}
	}
	if i, ok := t.pos[k]; ok {
		t.tags[i].Value = v
		return
	}
	t.pos[k] = len(t.tags)
	t.tags = append(t.tags, Tag{k, v})
}

func runeCut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// fit splits a long value (many ref:EU:EVSE ids, say) over key, key:2,
// key:3... Lists are cut at ';' so no id is broken; anything else is truncated.
func fit(t *tagList, key, value string) {
	if utf8.RuneCountInString(value) <= MaxValue {
		t.set(key, value)
		return
	}
	if !strings.Contains(value, ";") {
		t.set(key, runeCut(value, MaxValue-1)+"…")
		return
	}
	name := func(n int) string {
		if n == 1 {
			return key
		}
		return fmt.Sprintf("%s:%d", key, n)
	}
	chunk, n := "", 1
	for _, item := range strings.Split(value, ";") {
		cand := item
		if chunk != "" {
			cand = chunk + ";" + item
		}
		if utf8.RuneCountInString(cand) > MaxValue && chunk != "" {
			t.set(name(n), chunk)
			n, chunk = n+1, runeCut(item, MaxValue)
		} else {
			chunk = runeCut(cand, MaxValue)
		}
	}
	t.set(name(n), chunk)
}

func prefixed(t *tagList, prefix string, raw []byte) error {
	if raw == nil {
		return nil
	}
	tags, err := pyval.DecodeTags(raw)
	if err != nil {
		return err
	}
	// jsonb returns keys ordered by length, then bytes; keep that order.
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) < len(keys[j])
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys {
		fit(t, prefix+":"+k, pyval.Str(tags[k]))
	}
	return nil
}

// real32 widens a real column through its shortest decimal form (0.7395, not
// 0.73949998), as PostgreSQL prints it, so that rounding matches.
func real32(f float32) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(float64(f), 'g', -1, 32), 64)
	return v
}

var osmTypeName = map[string]string{"n": "node", "w": "way", "r": "relation"}

// Run writes a new snapshot, points latest.osm.pbf at it and prunes old ones.
func Run(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool) (string, error) {
	outDir := filepath.Join(cfg.DataDir, "exports")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", err
	}
	state, err := db.GetMap(ctx, pool, "conflation")
	if err != nil {
		return "", err
	}
	gen, _ := pyval.Float(state["generation"])
	now := time.Now().UTC()
	final := filepath.Join(outDir, fmt.Sprintf("pun-viewer-%s-g%d.osm.pbf", now.Format("20060102T150405Z"), int(gen)))
	tmp := final + ".tmp.osm.pbf"
	os.Remove(tmp)

	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	defer func() {
		if f != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()
	w, err := NewPBFWriter(f, "pun-viewer", now.Unix())
	if err != nil {
		return "", err
	}
	rows, err := pool.Query(ctx, `SELECT id, match_type, ST_X(geom), ST_Y(geom), pun_ref, pun_tags, osm_type::text, osm_id,
			osm_version, ST_X(osm_geom), ST_Y(osm_geom), osm_tags, distance_m, score, tag_status, ambiguous
		FROM result ORDER BY id`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var nid int64
	for rows.Next() {
		var (
			id, mtype         string
			lon, lat          float64
			pref, ot, tstatus *string
			ptags, otags      []byte
			oid               *int64
			over              *int32
			olon, olat        *float64
			dist, score       *float32
			amb               bool
		)
		if err := rows.Scan(&id, &mtype, &lon, &lat, &pref, &ptags, &ot, &oid, &over, &olon, &olat, &otags,
			&dist, &score, &tstatus, &amb); err != nil {
			return "", err
		}
		nid--
		t := &tagList{}
		t.set("amenity", "charging_station")
		t.set("match:type", mtype)
		t.set("match:id", id)
		if tstatus != nil && *tstatus != "" {
			t.set("match:tags", *tstatus)
		}
		if amb {
			t.set("match:ambiguous", "yes")
		}
		if err := prefixed(t, "pun", ptags); err != nil {
			return "", err
		}
		if pref != nil && *pref != "" {
			t.set("pun:ref", *pref)
		}
		if err := prefixed(t, "osm", otags); err != nil {
			return "", err
		}
		if ot != nil && *ot != "" {
			t.set("osm:object", fmt.Sprintf("%s/%d", osmTypeName[*ot], *oid))
			v := "None"
			if over != nil {
				v = fmt.Sprint(*over)
			}
			t.set("osm:version", v)
			t.set("osm:lat", fmt.Sprintf("%.7f", *olat))
			t.set("osm:lon", fmt.Sprintf("%.7f", *olon))
		}
		if dist != nil {
			t.set("match:distance_m", fmt.Sprintf("%.1f", real32(*dist)))
			t.set("match:score", fmt.Sprintf("%.3f", real32(*score)))
		}
		if err := w.Add(Node{ID: nid, Version: 1, Lon: lon, Lat: lat, Tags: t.tags}); err != nil {
			return "", err
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	rows.Close()
	if err := w.Close(); err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	f = nil
	if err := os.Rename(tmp, final); err != nil {
		return "", err
	}
	latest := filepath.Join(outDir, "latest.osm.pbf")
	linkTmp := latest + ".tmp"
	os.Remove(linkTmp)
	if err := os.Symlink(filepath.Base(final), linkTmp); err != nil {
		return "", err
	}
	if err := os.Rename(linkTmp, latest); err != nil {
		return "", err
	}
	if err := netx.FsyncDir(outDir); err != nil {
		return "", err
	}
	old, _ := filepath.Glob(filepath.Join(outDir, "pun-viewer-*.osm.pbf"))
	sort.Strings(old)
	for i := 0; i < len(old)-cfg.ExportsKeep; i++ {
		os.Remove(old[i])
	}
	slog.Info("exported", "file", filepath.Base(final))
	return final, nil
}
