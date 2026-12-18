package api_test

// End-to-end test against a real PostGIS (set DATABASE_URL).

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/paulmach/osm"
	"github.com/paulmach/osm/osmpbf"

	"github.com/giopera/pun-viewer/backend/internal/api"
	"github.com/giopera/pun-viewer/backend/internal/config"
	"github.com/giopera/pun-viewer/backend/internal/conflate"
	"github.com/giopera/pun-viewer/backend/internal/db"
	"github.com/giopera/pun-viewer/backend/internal/export"
	"github.com/giopera/pun-viewer/backend/internal/osmfeed"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestConflationAndAPI(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("needs DATABASE_URL")
	}
	ctx := context.Background()
	t.Setenv("DATA_DIR", t.TempDir())
	cfg := config.Load()
	pool, err := db.Connect(ctx, cfg.DatabaseURL, 4, 3)
	must(t, err)
	defer pool.Close()

	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		must(t, err)
	}
	exec("CREATE EXTENSION IF NOT EXISTS postgis")
	exec("DROP VIEW IF EXISTS osm_station")
	exec("DROP SCHEMA IF EXISTS osm_feeds CASCADE")
	exec("DROP SCHEMA IF EXISTS osmu CASCADE")
	// What the OSM updater provides (github.com/giopera/osm-updater), reduced
	// to the columns CSCS reads.
	exec(`CREATE SCHEMA osmu;
		CREATE TABLE osmu.subscription (name text PRIMARY KEY, status text, data_version bigint);
		CREATE TABLE osmu.state (key text PRIMARY KEY, value jsonb);
		CREATE SCHEMA osm_feeds;
		CREATE TABLE osm_feeds.cscs_charging (osm_type char(1), osm_id bigint, version int, timestamp timestamptz,
			tags jsonb, geom geometry, point geometry(Point, 4326), updated_at timestamptz DEFAULT now())`)
	must(t, db.Migrate(ctx, pool))
	exec("DELETE FROM result; DELETE FROM pun_station; DELETE FROM kv_state")

	st, err := osmfeed.Sync(ctx, cfg, pool)
	must(t, err)
	if st != "" {
		t.Fatal("feed should not be registered yet")
	}
	pun := func(ref string, lon, lat float64, tags string) {
		exec("INSERT INTO pun_station (ref, geom, tags, atp_run) VALUES ($1, ST_SetSRID(ST_MakePoint($2::float8, $3::float8), 4326), $4::jsonb, 't')",
			ref, lon, lat, tags)
	}
	pun("A", 9.1900, 45.4640, `{"operator": "ENEL X WAY ITALIA SRL", "socket:type2": "2"}`)
	pun("B", 9.2000, 45.4700, `{"operator": "BEC"}`)
	pun("C", 12.0000, 42.0000, `{"operator": "EWIVA SRL"}`)
	for _, o := range []struct {
		t    string
		id   int64
		lon  float64
		lat  float64
		tags string
	}{
		{"n", 1, 9.19005, 45.46405, `{"amenity": "charging_station", "operator": "Enel X"}`},
		{"n", 2, 9.20010, 45.47005, `{"amenity": "charging_station"}`},
		{"n", 3, 11.0, 44.0, `{"amenity": "charging_station", "operator": "Tesla"}`},
	} {
		exec(`INSERT INTO osm_feeds.cscs_charging (osm_type, osm_id, version, tags, geom, point)
			VALUES ($1, $2, 1, $3::jsonb, ST_SetSRID(ST_MakePoint($4::float8, $5::float8), 4326), ST_SetSRID(ST_MakePoint($4::float8, $5::float8), 4326))`,
			o.t, o.id, o.tags, o.lon, o.lat)
	}
	exec("INSERT INTO osmu.subscription VALUES ('cscs_charging', 'catching_up', 1)")
	exec(`INSERT INTO osmu.state VALUES ('replication', '{"timestamp": "2026-12-18T08:00:00+00:00"}')`)

	st, err = osmfeed.Sync(ctx, cfg, pool)
	must(t, err)
	if st != "catching_up" {
		t.Fatal(st)
	}
	raw, _ := db.GetStateRaw(ctx, pool, "conflation.dirty")
	if raw != nil {
		t.Fatal("partial data must not trigger a rebuild")
	}
	exec("UPDATE osmu.subscription SET status = 'ready'")
	st, err = osmfeed.Sync(ctx, cfg, pool)
	must(t, err)
	if st != "ready" {
		t.Fatal(st)
	}
	dirty, _ := db.GetMap(ctx, pool, "conflation.dirty")
	osmState, _ := db.GetMap(ctx, pool, "osm")
	if dirty["source"] != "osm" || osmState["timestamp"] != "2026-12-18T08:00:00+00:00" {
		t.Fatal(dirty, osmState)
	}

	stats, err := conflate.Run(ctx, cfg, pool)
	must(t, err)
	counts := stats["counts"].(map[string]int)
	if len(counts) != 3 || counts["near"] != 2 || counts["pun_only"] != 1 || counts["osm_only"] != 1 {
		t.Fatal(counts)
	}
	path, err := export.Run(ctx, cfg, pool)
	must(t, err)
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "exports", "latest.osm.pbf")); err != nil {
		t.Fatal(err)
	}
	// Read the snapshot back.
	f, err := os.Open(path)
	must(t, err)
	sc := osmpbf.New(ctx, f, 1)
	nodes := map[string]*osm.Node{}
	for sc.Scan() {
		n := sc.Object().(*osm.Node)
		nodes[n.Tags.Find("match:id")] = n
	}
	must(t, sc.Err())
	sc.Close()
	f.Close()
	a := nodes["pun:A"]
	if len(nodes) != 4 || a == nil || a.Tags.Find("match:type") != "near" || a.Tags.Find("osm:object") != "node/1" ||
		a.Tags.Find("pun:operator") != "ENEL X WAY ITALIA SRL" || math.Abs(a.Lat-45.464) > 1e-9 || math.Abs(a.Lon-9.19) > 1e-9 || a.Version != 1 || a.ID >= 0 {
		t.Fatalf("%+v", a)
	}

	if raw, _ := db.GetStateRaw(ctx, pool, "conflation.dirty"); raw != nil {
		t.Fatal("dirty flag should be cleared")
	}
	exec("UPDATE osmu.subscription SET data_version = 2") // the updater saw a change
	_, err = osmfeed.Sync(ctx, cfg, pool)
	must(t, err)
	if raw, _ := db.GetStateRaw(ctx, pool, "conflation.dirty"); raw == nil {
		t.Fatal("a new data_version must flag a rebuild")
	}

	srv := httptest.NewServer(api.New(cfg, pool))
	defer srv.Close()
	get := func(path string, hdr map[string]string, out any) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		must(t, err)
		defer resp.Body.Close()
		if out != nil {
			must(t, json.NewDecoder(resp.Body).Decode(out))
		}
		return resp
	}
	type fc struct {
		Clustered bool `json:"clustered"`
		Features  []struct {
			ID         string         `json:"id"`
			Properties map[string]any `json:"properties"`
		} `json:"features"`
	}
	var r fc
	resp := get("/v1/stations?bbox=9,45,10,46", nil, &r)
	if resp.StatusCode != 200 || len(r.Features) != 2 || r.Features[0].ID[:4] != "pun:" {
		t.Fatal(resp.StatusCode, r)
	}
	etag := resp.Header.Get("ETag")
	if get("/v1/stations?bbox=9,45,10,46", map[string]string{"If-None-Match": etag}, nil).StatusCode != 304 {
		t.Fatal("etag")
	}
	get("/v1/stations?bbox=6,35,19,48&limit=2", nil, &r)
	total := 0.0
	for _, f := range r.Features {
		total += f.Properties["count"].(float64)
		for k := range f.Properties["counts"].(map[string]any) {
			if len(k) < 3 {
				t.Fatal(k)
			}
		}
	}
	if !r.Clustered || total != 4 {
		t.Fatal(r)
	}
	get("/v1/stations?bbox=6,35,19,48&limit=2&grid=1", nil, &r)
	if len(r.Features) > 2 {
		t.Fatal("coarse grid")
	}
	var d struct{ Properties map[string]any }
	get("/v1/stations/pun:A", nil, &d)
	p := d.Properties
	if p["match_type"] != "near" || p["ambiguous"] != false || p["osm"].(map[string]any)["id"].(float64) != 1 ||
		p["distance_m"].(float64) >= 10 || (p["tag_status"] != "ok" && p["tag_status"] != "missing") {
		t.Fatal(p)
	}
	if get("/v1/stations/pun:nope", nil, nil).StatusCode != 404 {
		t.Fatal("404")
	}
	var stt struct {
		Counts    map[string]int `json:"counts"`
		TagCounts map[string]int `json:"tag_counts"`
		Ambiguous int            `json:"ambiguous"`
	}
	get("/v1/stats", nil, &stt)
	if stt.Counts["pun_only"] != 1 || stt.Ambiguous != 0 || stt.TagCounts["ok"]+stt.TagCounts["missing"]+stt.TagCounts["conflict"] != 2 {
		t.Fatal(stt)
	}
	var rows struct {
		Rows []struct{ Total int } `json:"rows"`
	}
	get("/v1/stats?by=operator", nil, &rows)
	sum := 0
	for _, r := range rows.Rows {
		sum += r.Total
	}
	if sum != 3 {
		t.Fatal(rows)
	}
	var status struct {
		Conflation struct{ Generation int } `json:"conflation"`
		Pending    bool                     `json:"pending_rebuild"`
	}
	get("/v1/status", nil, &status)
	if status.Conflation.Generation != 1 || !status.Pending {
		t.Fatal(status)
	}
	if get("/v1/stations?bbox=bad", nil, nil).StatusCode != 400 {
		t.Fatal("bad bbox")
	}
	if get("/v1/stats?by=nope", nil, nil).StatusCode != 422 {
		t.Fatal("bad by")
	}
	if resp := get("/v1/dumps/latest.osm.pbf", nil, nil); resp.StatusCode != 200 ||
		resp.Header.Get("Content-Type") != "application/vnd.openstreetmap.data+pbf" {
		t.Fatal(resp.StatusCode)
	}
	resp = get("/v1/stations?bbox=9,45,10,46", map[string]string{"Origin": "https://charging.giope.re"}, nil)
	if resp.Header.Get("Access-Control-Allow-Origin") != "https://charging.giope.re" {
		t.Fatal("cors")
	}
	if get("/healthz", nil, nil).StatusCode != 200 {
		t.Fatal("healthz")
	}
}
