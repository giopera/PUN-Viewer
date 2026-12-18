package street_test

// Street lookups against a real PostGIS (set DATABASE_URL) and a fake updater.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/giopera/pun-viewer/backend/internal/config"
	"github.com/giopera/pun-viewer/backend/internal/db"
	"github.com/giopera/pun-viewer/backend/internal/pun"
	"github.com/giopera/pun-viewer/backend/internal/street"
)

func TestRun(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("needs DATABASE_URL")
	}
	ctx := context.Background()
	calls := 0
	var asked []string
	updater := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/nearby" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad request", 400)
			return
		}
		var in struct {
			Points []struct{ ID string }
		}
		json.NewDecoder(r.Body).Decode(&in)
		asked = asked[:0]
		for _, p := range in.Points {
			asked = append(asked, p.ID)
		}
		w.Write([]byte(`{"extract_timestamp": "2026-12-14T21:00:00Z", "results": {
			"a": [{"osm_type": "w", "osm_id": 1, "distance_m": 8.5, "tags": {"name": "Via Giuseppe Garibaldi"}},
			      {"osm_type": "w", "osm_id": 2, "distance_m": 30, "tags": {"name": "Piazza Roma"}}]}}`))
	}))
	defer updater.Close()
	t.Setenv("UPDATER_URL", updater.URL)
	t.Setenv("UPDATER_TOKEN", "tok")
	cfg := config.Load()
	// A schema of its own: other packages' tests use the same database at the same time.
	setup, err := db.Connect(ctx, cfg.DatabaseURL, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	_, err = setup.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS postgis; DROP SCHEMA IF EXISTS street_test CASCADE; CREATE SCHEMA street_test")
	setup.Close()
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", "street_test,public")
	u.RawQuery = q.Encode()
	pool, err := db.Connect(ctx, u.String(), 4, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rows := func() []pun.Row {
		return []pun.Row{
			{Ref: "a", Lon: 9, Lat: 45, Tags: map[string]any{"addr:street_address": "Garibaldi, 3"}},
			{Ref: "b", Lon: 10, Lat: 45, Tags: map[string]any{"addr:street_address": "VIA ROMA 1"}},
		}
	}
	meta := map[string]any{"source": "pun", "run_id": "1"}
	if _, err := pun.Store(ctx, cfg, pool, rows(), meta, true); err != nil {
		t.Fatal(err)
	}
	tags := func(ref string) map[string]any {
		var raw []byte
		if err := pool.QueryRow(ctx, "SELECT tags FROM pun_station WHERE ref = $1", ref).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		json.Unmarshal(raw, &m)
		return m
	}
	// Before any lookup: the address split, the name as the PUN writes it.
	if m := tags("a"); m["addr:street"] != "Garibaldi" || m["addr:housenumber"] != "3" {
		t.Fatal(m)
	}

	n, err := street.Run(ctx, cfg, pool)
	if err != nil || n != 2 || calls != 1 {
		t.Fatal(n, err, calls)
	}
	if m := tags("a"); m["addr:street"] != "Via Giuseppe Garibaldi" || m["addr:housenumber"] != "3" || m["addr:street_address"] != "Garibaldi, 3" {
		t.Fatal(m)
	}
	if m := tags("b"); m["addr:street"] != "VIA ROMA" || m["addr:housenumber"] != "1" {
		t.Fatal(m)
	}
	if dirty, _ := db.GetMap(ctx, pool, "conflation.dirty"); dirty["source"] != "streets" {
		t.Fatal(dirty)
	}

	// The next PUN import uses the cache; nothing to look up again.
	if _, err := pun.Store(ctx, cfg, pool, rows(), meta, true); err != nil {
		t.Fatal(err)
	}
	if m := tags("a"); m["addr:street"] != "Via Giuseppe Garibaldi" {
		t.Fatal(m)
	}
	if n, err := street.Run(ctx, cfg, pool); err != nil || n != 0 || calls != 1 {
		t.Fatal(n, err, calls)
	}

	// A station that moved is looked up again, alone.
	moved := rows()
	moved[1].Lon = 10.01
	if _, err := pun.Store(ctx, cfg, pool, moved, meta, true); err != nil {
		t.Fatal(err)
	}
	if n, err := street.Run(ctx, cfg, pool); err != nil || n != 1 || calls != 2 || len(asked) != 1 || asked[0] != "b" {
		t.Fatal(n, err, calls, asked)
	}
}
