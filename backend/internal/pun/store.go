// Package pun imports the PUN stations: directly from the PUN public API, or
// from the All The Places export as a fallback.
package pun

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/giopera/pun-viewer/backend/internal/config"
	"github.com/giopera/pun-viewer/backend/internal/db"
	"github.com/giopera/pun-viewer/backend/internal/pyval"
	"github.com/giopera/pun-viewer/backend/internal/street"
)

// Row is one PUN location.
type Row struct {
	Ref      string
	Lon, Lat float64
	Tags     map[string]any
}

// Store replaces the PUN snapshot with rows. It returns true if stored. A
// snapshot much smaller than the previous one is treated as a broken run and
// kept out (unless force).
func Store(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, rows []Row, meta map[string]any, force bool) (bool, error) {
	state, err := db.GetMap(ctx, pool, "atp")
	if err != nil {
		return false, err
	}
	runID := meta["run_id"]
	prev, _ := pyval.Float(state["count"])
	if len(rows) == 0 {
		return false, fmt.Errorf("PUN snapshot %v (%v) is empty", runID, meta["source"])
	}
	if prev > 0 && float64(len(rows)) < prev*cfg.ATPMinRatio && !force {
		slog.Warn("PUN snapshot looks incomplete; keeping old data", "run", runID, "count", len(rows), "previous", prev)
		err := db.SetState(ctx, pool, "atp.warning", map[string]any{
			"run_id": runID, "count": len(rows), "previous": int(prev),
			"message": "new PUN snapshot looks incomplete, previous one kept",
			"at":      pyval.IsoNow(),
		})
		return false, err
	}

	// Street names: addr:street (with its DUG, from the OSM streets nearby
	// when known) and addr:housenumber, from the PUN address.
	near, err := street.Cached(ctx, pool)
	if err != nil {
		return false, err
	}
	seen := map[string]bool{}
	src := make([][]any, 0, len(rows))
	for _, r := range rows {
		if seen[r.Ref] {
			continue
		}
		seen[r.Ref] = true
		street.Apply(r.Tags, near[r.Ref])
		b, err := json.Marshal(r.Tags)
		if err != nil {
			return false, err
		}
		src = append(src, []any{r.Ref, r.Lon, r.Lat, string(b)})
	}
	var removed int64
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `CREATE TEMP TABLE pun_in (ref text PRIMARY KEY, lon float8, lat float8, tags jsonb)
			ON COMMIT DROP`); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"pun_in"}, []string{"ref", "lon", "lat", "tags"}, pgx.CopyFromRows(src)); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "DELETE FROM pun_station p WHERE NOT EXISTS (SELECT 1 FROM pun_in i WHERE i.ref = p.ref)")
		if err != nil {
			return err
		}
		removed = tag.RowsAffected()
		if _, err := tx.Exec(ctx, `
			INSERT INTO pun_station (ref, geom, tags, atp_run, first_seen, last_seen)
			SELECT ref, ST_SetSRID(ST_MakePoint(lon, lat), 4326), tags, $1, now(), now() FROM pun_in
			ON CONFLICT (ref) DO UPDATE SET geom = EXCLUDED.geom, tags = EXCLUDED.tags,
				atp_run = EXCLUDED.atp_run, last_seen = now()`, pyval.Str(runID)); err != nil {
			return err
		}
		st := map[string]any{}
		for k, v := range meta {
			st[k] = v
		}
		st["count"], st["removed"], st["imported_at"] = len(seen), removed, pyval.IsoNow()
		if err := db.SetState(ctx, tx, "atp", st); err != nil {
			return err
		}
		if err := db.DeleteState(ctx, tx, "atp.warning"); err != nil {
			return err
		}
		return db.MarkDirty(ctx, tx, pyval.Str(meta["source"]))
	})
	if err != nil {
		return false, err
	}
	slog.Info("imported PUN snapshot", "run", runID, "source", meta["source"], "stations", len(seen), "removed", removed)
	return true, nil
}
