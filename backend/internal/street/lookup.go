package street

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/giopera/pun-viewer/backend/internal/config"
	"github.com/giopera/pun-viewer/backend/internal/db"
	"github.com/giopera/pun-viewer/backend/internal/netx"
	"github.com/giopera/pun-viewer/backend/internal/pyval"
)

// The names of the OSM streets near each PUN station come from the OSM
// updater's POST /v1/nearby, which reads its regional extract (about a
// minute for Italy). They are cached in street_lookup and asked again only
// for new stations, stations that moved, and every StreetRefreshDays.

// Filters are the OSM objects whose names are street names.
var Filters = []string{"w/highway", "w/place=square"}

// Cached returns the cached street names around each station.
func Cached(ctx context.Context, q db.Querier) (map[string][]Candidate, error) {
	rows, err := q.Query(ctx, "SELECT ref, candidates FROM street_lookup")
	if err != nil {
		return nil, err
	}
	out := map[string][]Candidate{}
	var ref string
	var raw []byte
	_, err = pgx.ForEachRow(rows, []any{&ref, &raw}, func() error {
		var c []Candidate
		if err := json.Unmarshal(raw, &c); err != nil {
			return err
		}
		out[ref] = c
		return nil
	})
	return out, err
}

// Apply sets addr:street and addr:housenumber from addr:street_address (the
// PUN address). Without one, an addr:street already there is normalized.
func Apply(tags map[string]any, near []Candidate) {
	raw, _ := tags["addr:street_address"].(string)
	if raw == "" {
		if s, _ := tags["addr:street"].(string); s != "" {
			if name, _ := Resolve(Parse(s), near); name != "" {
				tags["addr:street"] = name
			}
		}
		return
	}
	delete(tags, "addr:street")
	delete(tags, "addr:housenumber")
	for k, v := range Tags(raw, near) {
		tags[k] = v
	}
}

type nearbyObject struct {
	Distance float64           `json:"distance_m"`
	Tags     map[string]string `json:"tags"`
}

// Run asks the updater for the stations that need it and updates the street
// names of those stations. It returns how many stations were looked up.
func Run(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool) (int, error) {
	rows, err := pool.Query(ctx, `
		SELECT p.ref, ST_X(p.geom), ST_Y(p.geom) FROM pun_station p
		LEFT JOIN street_lookup s ON s.ref = p.ref
		WHERE s.ref IS NULL OR s.checked_at < now() - make_interval(days => $1)
		   OR ST_DistanceSphere(s.geom, p.geom) > 20`, cfg.StreetRefreshDays)
	if err != nil {
		return 0, err
	}
	type point struct {
		ID  string  `json:"id"`
		Lon float64 `json:"lon"`
		Lat float64 `json:"lat"`
	}
	var pts []point
	var p point
	if _, err := pgx.ForEachRow(rows, []any{&p.ID, &p.Lon, &p.Lat}, func() error {
		pts = append(pts, p)
		return nil
	}); err != nil {
		return 0, err
	}
	if len(pts) == 0 {
		return 0, nil
	}

	t0 := time.Now()
	body, _ := json.Marshal(map[string]any{"points": pts, "radius_m": cfg.StreetRadiusM, "filters": Filters,
		"require": []string{"name"}, "tags": []string{"name"}, "distinct": "name", "limit": 30})
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(cfg.UpdaterURL, "/")+"/v1/nearby", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.UpdaterToken != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.UpdaterToken)
	}
	resp, err := netx.Client(cfg.UserAgent, 30*time.Minute).Do(req)
	if err != nil {
		return 0, err
	}
	if err := netx.Check(resp); err != nil {
		return 0, fmt.Errorf("nearby streets: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		ExtractTimestamp *string                   `json:"extract_timestamp"`
		Results          map[string][]nearbyObject `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, fmt.Errorf("nearby streets: %w", err)
	}

	src := make([][]any, 0, len(pts))
	for _, p := range pts {
		cands := []Candidate{}
		for _, o := range out.Results[p.ID] {
			if n := o.Tags["name"]; n != "" {
				cands = append(cands, Candidate{Name: n, Distance: o.Distance})
			}
		}
		b, _ := json.Marshal(cands)
		src = append(src, []any{p.ID, p.Lon, p.Lat, string(b)})
	}
	changed := 0
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `CREATE TEMP TABLE street_in (ref text PRIMARY KEY, lon float8, lat float8, candidates jsonb)
			ON COMMIT DROP`); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"street_in"}, []string{"ref", "lon", "lat", "candidates"}, pgx.CopyFromRows(src)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO street_lookup (ref, geom, candidates, extract_timestamp, checked_at)
			SELECT ref, ST_SetSRID(ST_MakePoint(lon, lat), 4326), candidates, $1::timestamptz, now() FROM street_in
			ON CONFLICT (ref) DO UPDATE SET geom = EXCLUDED.geom, candidates = EXCLUDED.candidates,
				extract_timestamp = EXCLUDED.extract_timestamp, checked_at = now()`, out.ExtractTimestamp); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM street_lookup s WHERE NOT EXISTS (SELECT 1 FROM pun_station p WHERE p.ref = s.ref)"); err != nil {
			return err
		}
		// Street names of the stations looked up.
		rows, err := tx.Query(ctx, `SELECT p.ref, p.tags, i.candidates FROM pun_station p JOIN street_in i ON i.ref = p.ref`)
		if err != nil {
			return err
		}
		var updates [][]any
		var ref string
		var rawTags, rawCands []byte
		if _, err := pgx.ForEachRow(rows, []any{&ref, &rawTags, &rawCands}, func() error {
			tags, err := pyval.DecodeTags(rawTags)
			if err != nil {
				return err
			}
			var cands []Candidate
			if err := json.Unmarshal(rawCands, &cands); err != nil {
				return err
			}
			before := [2]any{tags["addr:street"], tags["addr:housenumber"]}
			Apply(tags, cands)
			if before != [2]any{tags["addr:street"], tags["addr:housenumber"]} {
				b, err := json.Marshal(tags)
				if err != nil {
					return err
				}
				updates = append(updates, []any{ref, string(b)})
			}
			return nil
		}); err != nil {
			return err
		}
		for _, u := range updates {
			if _, err := tx.Exec(ctx, "UPDATE pun_station SET tags = $2::jsonb WHERE ref = $1", u...); err != nil {
				return err
			}
		}
		changed = len(updates)
		if err := db.SetState(ctx, tx, "streets", map[string]any{"looked_up": len(pts), "changed": changed,
			"extract_timestamp": out.ExtractTimestamp, "at": pyval.IsoNow()}); err != nil {
			return err
		}
		if changed > 0 {
			return db.MarkDirty(ctx, tx, "streets")
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	slog.Info("street names looked up", "stations", len(pts), "changed", changed, "took", time.Since(t0).Round(time.Second))
	return len(pts), nil
}
