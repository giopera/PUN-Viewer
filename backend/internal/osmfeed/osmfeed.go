// Package osmfeed follows the OSM charging stations kept by the OSM updater.
//
// CSCS does not download OpenStreetMap data itself. It asks the OSM updater
// (github.com/giopera/osm-updater, on the same Docker network) to track
// charging stations, and reads them from the updater's PostGIS through the
// view osm_feeds.<OSM_FEED_NAME>. The local view osm_station keeps the columns
// the comparison has always used.
//
// The updater advances the subscription's data_version whenever one of its
// objects changes; a new value marks the comparison for a rebuild.
package osmfeed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/giopera/pun-viewer/backend/internal/config"
	"github.com/giopera/pun-viewer/backend/internal/db"
	"github.com/giopera/pun-viewer/backend/internal/netx"
	"github.com/giopera/pun-viewer/backend/internal/pyval"
)

var Filters = []string{"nwr/amenity=charging_station", "nwr/man_made=charge_point"}

// Register creates (or confirms) the subscription with the updater's control
// API. Idempotent.
func Register(ctx context.Context, cfg *config.Config) (map[string]any, error) {
	body, _ := json.Marshal(map[string]any{"filters": Filters, "description": "CSCS: OSM charging stations compared with PUN"})
	u := strings.TrimRight(cfg.UpdaterURL, "/") + "/v1/subscriptions/" + cfg.OSMFeedName
	req, err := http.NewRequestWithContext(ctx, "PUT", u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.UpdaterToken != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.UpdaterToken)
	}
	resp, err := netx.Client(cfg.UserAgent, 30*time.Second).Do(req)
	if err != nil {
		return nil, err
	}
	if err := netx.Check(resp); err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var sub map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&sub); err != nil {
		return nil, err
	}
	slog.Info("OSM feed registered with the updater", "view", sub["view"], "status", sub["status"])
	return sub, nil
}

// EnsureView (re)creates the local osm_station view over the feed. It returns
// false if the feed does not exist yet.
func EnsureView(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool) (bool, error) {
	var reg *string
	if err := pool.QueryRow(ctx, "SELECT to_regclass($1)::text", "osm_feeds."+cfg.OSMFeedName).Scan(&reg); err != nil {
		return false, err
	}
	if reg == nil {
		return false, nil
	}
	feed := pgx.Identifier{"osm_feeds", cfg.OSMFeedName}.Sanitize()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// The table of earlier versions, which downloaded OSM data themselves.
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relname = 'osm_station' AND c.relkind = 'r'
			  AND n.nspname = ANY(current_schemas(false))`).Scan(&one)
		if err == nil {
			if _, err := tx.Exec(ctx, "DROP TABLE osm_station"); err != nil {
				return err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		_, err = tx.Exec(ctx, `CREATE OR REPLACE VIEW osm_station AS
			SELECT osm_type, osm_id, version,
			       CASE WHEN tags->>'amenity' = 'charging_station' THEN 'station' ELSE 'charge_point' END AS kind,
			       point AS geom, tags, updated_at
			FROM `+feed)
		return err
	})
	return err == nil, err
}

// Sync mirrors the feed state into kv_state and flags a rebuild when its data
// changed. It returns the feed status ("backfill", "catching_up", "ready") or
// "" if the feed is not registered.
func Sync(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool) (string, error) {
	var status *string
	var version *int64
	err := pool.QueryRow(ctx, "SELECT status, data_version FROM osmu.subscription WHERE name = $1", cfg.OSMFeedName).
		Scan(&status, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	rep := map[string]any{}
	var raw []byte
	err = pool.QueryRow(ctx, "SELECT value FROM osmu.state WHERE key = 'replication'").Scan(&raw)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if raw != nil {
		var v any
		if err := pyval.Decode(raw, &v); err != nil {
			return "", err
		}
		if m, ok := v.(map[string]any); ok {
			rep = m
		}
	}
	var reg *string
	if err := pool.QueryRow(ctx, "SELECT to_regclass('osm_station')::text").Scan(&reg); err != nil {
		return "", err
	}
	if reg == nil {
		if _, err := EnsureView(ctx, cfg, pool); err != nil {
			return "", err
		}
	}
	st := ""
	if status != nil {
		st = *status
	}
	osm := db.Normalize(map[string]any{
		"timestamp": rep["timestamp"], "granularity": rep["granularity"], "sequence": rep["sequence"],
		"source": rep["source"], "bootstrap_at": rep["imported_at"], "feed": "osm_feeds." + cfg.OSMFeedName,
		"feed_status": status,
	})
	feed := db.Normalize(map[string]any{"status": status, "data_version": version})
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var prev, oldOSM any
		if _, err := db.GetState(ctx, tx, "osm.feed", &prev); err != nil {
			return err
		}
		if _, err := db.GetState(ctx, tx, "osm", &oldOSM); err != nil {
			return err
		}
		if !reflect.DeepEqual(osm, oldOSM) {
			if err := db.SetState(ctx, tx, "osm", osm); err != nil {
				return err
			}
		}
		if !reflect.DeepEqual(feed, prev) {
			if err := db.SetState(ctx, tx, "osm.feed", feed); err != nil {
				return err
			}
			p, _ := prev.(map[string]any)
			if st == "ready" && (!reflect.DeepEqual(p["data_version"], feed.(map[string]any)["data_version"]) || p["status"] != "ready") {
				return db.MarkDirty(ctx, tx, "osm")
			}
		}
		return nil
	})
	return st, err
}
