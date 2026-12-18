// Package api is the read-only HTTP API serving the comparison result.
package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/giopera/pun-viewer/backend/internal/config"
	"github.com/giopera/pun-viewer/backend/internal/db"
	"github.com/giopera/pun-viewer/backend/internal/pyval"
)

// Version of the API, reported by / and /v1/status.
const Version = "0.2.0"

//go:embed openapi.json
var openapiJSON []byte

var (
	matchTypes  = []string{"ref", "near", "probable", "shared", "pun_only", "osm_only"}
	tagStatuses = []string{"ok", "missing", "conflict"}
	summaryKeys = []string{"operator", "charging_station:output", "capacity", "name", "network", "brand"}
)

// Server serves the API.
type Server struct {
	cfg     *config.Config
	pool    *pgxpool.Pool
	origins map[string]bool
	anyOrig bool
}

// New builds the handler.
func New(cfg *config.Config, pool *pgxpool.Pool) http.Handler {
	s := &Server{cfg: cfg, pool: pool, origins: map[string]bool{}}
	for _, o := range strings.Split(cfg.CORSOrigins, ",") {
		if o = strings.TrimSpace(o); o == "*" {
			s.anyOrig = true
		} else if o != "" {
			s.origins[o] = true
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.root)
	mux.HandleFunc("GET /v1/stations", s.stations)
	mux.HandleFunc("GET /v1/stations/{id}", s.station)
	mux.HandleFunc("GET /v1/stats", s.stats)
	mux.HandleFunc("GET /v1/status", s.status)
	mux.HandleFunc("GET /v1/dumps/latest.osm.pbf", s.latestDump)
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /docs", docs)
	mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(openapiJSON)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, r, http.StatusNotFound, map[string]string{"detail": "Not Found"})
	})
	return s.cors(recoverer(mux))
}

// ---- helpers ---------------------------------------------------------------

// F32 is a real column, written with float32 precision (6.3, not 6.300000190734863).
type F32 float32

func (f F32) MarshalJSON() ([]byte, error) {
	return strconv.AppendFloat(nil, float64(f), 'g', -1, 32), nil
}

func f32(p *float32) *F32 {
	if p == nil {
		return nil
	}
	v := F32(*p)
	return &v
}

// rawJSON passes jsonb through unchanged; NULL becomes null.
func rawJSON(b []byte) json.RawMessage {
	if b == nil {
		return json.RawMessage("null")
	}
	return json.RawMessage(b)
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		slog.Error("encoding response", "err", err)
		http.Error(w, `{"detail":"Internal Server Error"}`, http.StatusInternalServerError)
		return
	}
	body := bytes.TrimRight(buf.Bytes(), "\n")
	h := w.Header()
	h.Set("Content-Type", "application/json")
	if len(body) >= 1024 {
		h.Add("Vary", "Accept-Encoding")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			var z bytes.Buffer
			zw, _ := gzip.NewWriterLevel(&z, 6)
			zw.Write(body)
			zw.Close()
			body = z.Bytes()
			h.Set("Content-Encoding", "gzip")
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	w.Write(body)
}

func detail(w http.ResponseWriter, r *http.Request, status int, msg string) {
	writeJSON(w, r, status, map[string]string{"detail": msg})
}

// fail answers a database error: 503 when the database is unreachable.
func fail(w http.ResponseWriter, r *http.Request, err error) {
	if db.IsUnavailable(err) || errors.Is(err, context.DeadlineExceeded) {
		slog.Warn("database unavailable", "err", err)
		w.Header().Set("Retry-After", "30")
		detail(w, r, http.StatusServiceUnavailable, "database temporarily unavailable")
		return
	}
	slog.Error("request failed", "path", r.URL.Path, "err", err)
	detail(w, r, http.StatusInternalServerError, "Internal Server Error")
}

func recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				slog.Error("panic", "path", r.URL.Path, "err", v)
				detail(w, r, http.StatusInternalServerError, "Internal Server Error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// cors follows Starlette's CORSMiddleware with allow_methods=GET, allow_headers=*.
func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowed := origin != "" && (s.anyOrig || s.origins[origin])
		if r.Method == http.MethodOptions && origin != "" && r.Header.Get("Access-Control-Request-Method") != "" {
			h := w.Header()
			h.Set("Vary", "Origin")
			h.Set("Access-Control-Allow-Methods", "GET")
			h.Set("Access-Control-Max-Age", "86400")
			if rh := r.Header.Get("Access-Control-Request-Headers"); rh != "" {
				h.Set("Access-Control-Allow-Headers", rh)
			}
			if !allowed || r.Header.Get("Access-Control-Request-Method") != "GET" {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte("Disallowed CORS method or origin"))
				return
			}
			if s.anyOrig {
				h.Set("Access-Control-Allow-Origin", "*")
			} else {
				h.Set("Access-Control-Allow-Origin", origin)
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte("OK"))
			return
		}
		if allowed {
			if s.anyOrig {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) generation(ctx context.Context) (int, error) {
	var g *string
	err := s.pool.QueryRow(ctx, "SELECT value->>'generation' FROM kv_state WHERE key = 'conflation'").Scan(&g)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (g == nil || *g == "")) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(*g)
}

// cached sets ETag and Cache-Control and reports whether the client already
// has this generation of the response (then 304 has been written).
func cached(w http.ResponseWriter, r *http.Request, gen int) bool {
	sum := sha1.Sum([]byte(fmt.Sprintf("%d|%s|%s", gen, r.URL.RawQuery, r.URL.Path)))
	tag := `W/"` + hex.EncodeToString(sum[:])[:20] + `"`
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", "public, max-age=60")
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	return false
}

func ctxTimeout(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 30*time.Second)
}

func summary(raw []byte, base map[string]any) (map[string]any, error) {
	tags, err := pyval.DecodeTags(raw)
	if err != nil {
		return nil, err
	}
	for _, k := range summaryKeys {
		if v, ok := tags[k]; ok {
			base[k] = v
		}
	}
	return base, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseBool accepts the values FastAPI accepts for a boolean query parameter.
func parseBool(s string) (bool, bool) {
	switch strings.ToLower(s) {
	case "1", "true", "on", "yes", "t", "y":
		return true, true
	case "0", "false", "off", "no", "f", "n":
		return false, true
	}
	return false, false
}

func intParam(q map[string][]string, name string, def, lo, hi int) (int, error) {
	v, ok := q[name]
	if !ok || len(v) == 0 {
		return def, nil
	}
	n, err := strconv.Atoi(v[0])
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", name, lo, hi)
	}
	return n, nil
}

// ---- endpoints -------------------------------------------------------------

func (s *Server) root(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, r, 200, map[string]any{"name": "PUN Viewer API", "version": Version, "docs": "/docs",
		"endpoints": []string{"/v1/stations", "/v1/stations/{id}", "/v1/stats", "/v1/status", "/v1/dumps/latest.osm.pbf"}})
}

type stationsQuery struct {
	minx, miny, maxx, maxy float64
	types, tags            []string
	ambiguous              *bool
	operator               string
	limit, grid            int
	cluster                bool
}

func (s *Server) parseStations(r *http.Request) (*stationsQuery, int, string) {
	q := r.URL.Query()
	p := &stationsQuery{cluster: true}
	bbox := q.Get("bbox")
	if _, ok := q["bbox"]; !ok {
		return nil, 422, "query parameter bbox is required"
	}
	parts := strings.Split(bbox, ",")
	var a [4]float64
	if len(parts) != 4 {
		return nil, 400, "bbox must be minLon,minLat,maxLon,maxLat"
	}
	for i, x := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return nil, 400, "bbox must be minLon,minLat,maxLon,maxLat"
		}
		a[i] = f
	}
	p.minx, p.miny, p.maxx, p.maxy = a[0], a[1], a[2], a[3]
	if !(-180 <= p.minx && p.minx < p.maxx && p.maxx <= 180 && -90 <= p.miny && p.miny < p.maxy && p.maxy <= 90) {
		return nil, 400, "invalid bbox"
	}
	if t := q.Get("types"); t != "" {
		p.types = splitList(t)
		var bad []string
		for _, x := range p.types {
			if !contains(matchTypes, x) {
				bad = append(bad, x)
			}
		}
		if len(bad) > 0 {
			return nil, 400, "unknown match type(s): " + strings.Join(bad, ", ")
		}
	}
	if t := q.Get("tags"); t != "" {
		p.tags = splitList(t)
		for _, x := range p.tags {
			if !contains(tagStatuses, x) {
				return nil, 400, "tags must be among " + strings.Join(tagStatuses, ", ")
			}
		}
	}
	if v, ok := q["ambiguous"]; ok {
		b, ok := parseBool(v[0])
		if !ok {
			return nil, 422, "ambiguous must be a boolean"
		}
		p.ambiguous = &b
	}
	if v, ok := q["cluster"]; ok {
		b, ok := parseBool(v[0])
		if !ok {
			return nil, 422, "cluster must be a boolean"
		}
		p.cluster = b
	}
	p.operator = q.Get("operator")
	var err error
	if p.limit, err = intParam(q, "limit", 4000, 1, 20000); err != nil {
		return nil, 422, err.Error()
	}
	if p.grid, err = intParam(q, "grid", 48, 1, 256); err != nil {
		return nil, 422, err.Error()
	}
	p.limit = min(p.limit, s.cfg.APIMaxFeatures)
	return p, 0, ""
}

// where builds the filter; placeholders start at $first.
func (p *stationsQuery) where(first int) (string, []any) {
	args := []any{p.minx, p.miny, p.maxx, p.maxy}
	n := first + 4
	ph := func() string { n++; return "$" + strconv.Itoa(n-1) }
	sql := fmt.Sprintf("geom && ST_MakeEnvelope($%d::float8, $%d::float8, $%d::float8, $%d::float8, 4326)", first, first+1, first+2, first+3)
	if len(p.types) > 0 {
		sql += " AND match_type = ANY(" + ph() + "::text[])"
		args = append(args, p.types)
	}
	if len(p.tags) > 0 {
		sql += " AND tag_status = ANY(" + ph() + "::text[])"
		args = append(args, p.tags)
	}
	if p.ambiguous != nil {
		sql += " AND ambiguous = " + ph() + "::boolean"
		args = append(args, *p.ambiguous)
	}
	if p.operator != "" {
		a, b := ph(), ph()
		sql += " AND (pun_tags->>'operator' ILIKE " + a + "::text OR osm_tags->>'operator' ILIKE " + b + "::text)"
		args = append(args, "%"+p.operator+"%", "%"+p.operator+"%")
	}
	return sql, args
}

func (s *Server) stations(w http.ResponseWriter, r *http.Request) {
	p, code, msg := s.parseStations(r)
	if p == nil {
		detail(w, r, code, msg)
		return
	}
	ctx, cancel := ctxTimeout(r)
	defer cancel()
	gen, err := s.generation(ctx)
	if err != nil {
		fail(w, r, err)
		return
	}
	if cached(w, r, gen) {
		return
	}
	where, args := p.where(1)
	rows, err := s.pool.Query(ctx, `
		SELECT id, match_type, ST_X(geom), ST_Y(geom), pun_ref, ST_X(pun_geom), ST_Y(pun_geom), pun_tags,
		       osm_type::text, osm_id, ST_X(osm_geom), ST_Y(osm_geom), osm_tags, distance_m, score,
		       (SELECT count(*) FROM jsonb_object_keys(COALESCE(diff, '{}'::jsonb))), tag_status, ambiguous,
		       CASE WHEN ambiguous THEN candidates END
		FROM result WHERE `+where+` LIMIT `+strconv.Itoa(p.limit+1), args...)
	if err != nil {
		fail(w, r, err)
		return
	}
	type rec struct {
		id, mtype           string
		x, y                float64
		pref, ot, tstatus   *string
		px, py, ox, oy      *float64
		ptags, otags, cands []byte
		oid                 *int64
		dist, score         *float32
		ndiff               int64
		amb                 bool
	}
	var recs []rec
	for rows.Next() {
		var c rec
		if err := rows.Scan(&c.id, &c.mtype, &c.x, &c.y, &c.pref, &c.px, &c.py, &c.ptags, &c.ot, &c.oid, &c.ox, &c.oy,
			&c.otags, &c.dist, &c.score, &c.ndiff, &c.tstatus, &c.amb, &c.cands); err != nil {
			rows.Close()
			fail(w, r, err)
			return
		}
		recs = append(recs, c)
	}
	if err := rows.Err(); err != nil {
		fail(w, r, err)
		return
	}

	if len(recs) > p.limit && p.cluster {
		// Too many points for the client: aggregate on a grid (`grid` cells
		// across the bbox). Cells are anchored at 0,0, so adjacent tiles
		// requested separately line up.
		cell := max(p.maxx-p.minx, p.maxy-p.miny) / float64(p.grid)
		cwhere, cargs := p.where(2)
		crow, err := s.pool.Query(ctx, `
			SELECT ST_X(c), ST_Y(c), n, counts FROM (
				SELECT ST_Centroid(ST_Collect(geom)) AS c, sum(k)::int AS n,
				       jsonb_object_agg(combo, k) AS counts
				FROM (SELECT ST_SnapToGrid(geom, $1::float8) AS cellg,
				             match_type || '|' || COALESCE(tag_status, '') || '|' || (CASE WHEN ambiguous THEN 1 ELSE 0 END) AS combo,
				             count(*) AS k, ST_Collect(geom) AS geom
				      FROM result WHERE `+cwhere+` GROUP BY 1, 2) s
				GROUP BY cellg) t`, append([]any{cell}, cargs...)...)
		if err != nil {
			fail(w, r, err)
			return
		}
		feats := []any{}
		total := 0
		for crow.Next() {
			var x, y float64
			var n int
			var counts []byte
			if err := crow.Scan(&x, &y, &n, &counts); err != nil {
				crow.Close()
				fail(w, r, err)
				return
			}
			total += n
			feats = append(feats, map[string]any{"type": "Feature",
				"geometry":   map[string]any{"type": "Point", "coordinates": []float64{x, y}},
				"properties": map[string]any{"cluster": true, "count": n, "counts": rawJSON(counts)}})
		}
		if err := crow.Err(); err != nil {
			fail(w, r, err)
			return
		}
		writeJSON(w, r, 200, map[string]any{"type": "FeatureCollection", "clustered": true, "generation": gen,
			"total": total, "features": feats})
		return
	}

	truncated := len(recs) > p.limit
	if truncated {
		recs = recs[:p.limit]
	}
	feats := make([]any, 0, len(recs))
	for _, c := range recs {
		var cands any
		if c.cands != nil {
			var list []map[string]any
			if err := pyval.Decode(c.cands, &list); err != nil {
				fail(w, r, err)
				return
			}
			if len(list) > 0 {
				out := []map[string]any{}
				for _, cd := range list {
					if _, ok := cd["lon"]; !ok {
						continue
					}
					m := map[string]any{}
					for _, k := range []string{"osm_type", "osm_id", "lon", "lat", "distance_m"} {
						if v, ok := cd[k]; ok {
							m[k] = v
						}
					}
					out = append(out, m)
				}
				cands = out
			}
		}
		var pun, osm any
		if c.pref != nil && *c.pref != "" {
			m, err := summary(c.ptags, map[string]any{"ref": *c.pref, "lon": c.px, "lat": c.py})
			if err != nil {
				fail(w, r, err)
				return
			}
			pun = m
		}
		if c.ot != nil && *c.ot != "" {
			m, err := summary(c.otags, map[string]any{"type": *c.ot, "id": c.oid, "lon": c.ox, "lat": c.oy})
			if err != nil {
				fail(w, r, err)
				return
			}
			osm = m
		}
		feats = append(feats, map[string]any{
			"type": "Feature", "id": c.id,
			"geometry": map[string]any{"type": "Point", "coordinates": []float64{c.x, c.y}},
			"properties": map[string]any{
				"id": c.id, "match_type": c.mtype, "tag_status": c.tstatus, "ambiguous": c.amb,
				"distance_m": f32(c.dist), "score": f32(c.score), "diff_count": c.ndiff,
				"candidates": cands, "pun": pun, "osm": osm,
			},
		})
	}
	writeJSON(w, r, 200, map[string]any{"type": "FeatureCollection", "clustered": false, "generation": gen,
		"truncated": truncated, "total": len(feats), "features": feats})
}

var osmTypeName = map[string]string{"n": "node", "w": "way", "r": "relation"}

func isoPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return pyval.Iso(*t)
}

func (s *Server) station(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := ctxTimeout(r)
	defer cancel()
	gen, err := s.generation(ctx)
	if err != nil {
		fail(w, r, err)
		return
	}
	if cached(w, r, gen) {
		return
	}
	var (
		id, mtype                 string
		x, y                      float64
		pref, ot, atpRun, tstatus *string
		px, py, ox, oy            *float64
		ptags, otags, diff, cands []byte
		oid                       *int64
		over                      *int32
		dist, score               *float32
		firstSeen, lastSeen       *time.Time
		amb                       bool
	)
	err = s.pool.QueryRow(ctx, `
		SELECT r.id, r.match_type, ST_X(r.geom), ST_Y(r.geom), r.pun_ref, ST_X(r.pun_geom), ST_Y(r.pun_geom),
		       r.pun_tags, r.osm_type::text, r.osm_id, r.osm_version, ST_X(r.osm_geom), ST_Y(r.osm_geom), r.osm_tags,
		       r.distance_m, r.score, r.diff, r.candidates, p.first_seen, p.last_seen, p.atp_run,
		       r.tag_status, r.ambiguous
		FROM result r LEFT JOIN pun_station p ON p.ref = r.pun_ref WHERE r.id = $1`, r.PathValue("id")).
		Scan(&id, &mtype, &x, &y, &pref, &px, &py, &ptags, &ot, &oid, &over, &ox, &oy, &otags, &dist, &score, &diff,
			&cands, &firstSeen, &lastSeen, &atpRun, &tstatus, &amb)
	if errors.Is(err, pgx.ErrNoRows) {
		w.Header().Del("ETag")
		w.Header().Del("Cache-Control")
		detail(w, r, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	var pun, osm any
	if pref != nil && *pref != "" {
		pun = map[string]any{"ref": *pref, "lon": px, "lat": py, "tags": rawJSON(ptags),
			"first_seen": isoPtr(firstSeen), "last_seen": isoPtr(lastSeen), "atp_run": atpRun}
	}
	if ot != nil && *ot != "" {
		osm = map[string]any{"type": *ot, "id": oid, "version": over, "lon": ox, "lat": oy, "tags": rawJSON(otags),
			"url": fmt.Sprintf("https://www.openstreetmap.org/%s/%d", osmTypeName[*ot], *oid)}
	}
	writeJSON(w, r, 200, map[string]any{
		"type": "Feature", "id": id, "geometry": map[string]any{"type": "Point", "coordinates": []float64{x, y}},
		"properties": map[string]any{
			"id": id, "match_type": mtype, "tag_status": tstatus, "ambiguous": amb, "distance_m": f32(dist),
			"score": f32(score), "diff": rawJSON(diff), "candidates": rawJSON(cands), "pun": pun, "osm": osm,
		},
	})
}

var byPattern = regexp.MustCompile(`^(match_type|region|operator)$`)

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	by := "match_type"
	if v, ok := r.URL.Query()["by"]; ok {
		by = v[0]
	}
	if !byPattern.MatchString(by) {
		detail(w, r, 422, "by must be match_type, region or operator")
		return
	}
	ctx, cancel := ctxTimeout(r)
	defer cancel()
	gen, err := s.generation(ctx)
	if err != nil {
		fail(w, r, err)
		return
	}
	if cached(w, r, gen) {
		return
	}
	countMap := func(sql string) (map[string]int64, error) {
		rows, err := s.pool.Query(ctx, sql)
		if err != nil {
			return nil, err
		}
		out := map[string]int64{}
		for rows.Next() {
			var k string
			var n int64
			if err := rows.Scan(&k, &n); err != nil {
				rows.Close()
				return nil, err
			}
			out[k] = n
		}
		return out, rows.Err()
	}
	if by == "match_type" {
		counts, err := countMap("SELECT match_type, count(*) FROM result GROUP BY 1 ORDER BY 2 DESC")
		if err != nil {
			fail(w, r, err)
			return
		}
		tagCounts, err := countMap("SELECT tag_status, count(*) FROM result WHERE tag_status IS NOT NULL GROUP BY 1")
		if err != nil {
			fail(w, r, err)
			return
		}
		var amb int64
		if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM result WHERE ambiguous").Scan(&amb); err != nil {
			fail(w, r, err)
			return
		}
		writeJSON(w, r, 200, map[string]any{"generation": gen, "by": by, "counts": counts, "tag_counts": tagCounts,
			"ambiguous": amb})
		return
	}
	key := "pun_tags->>'operator'"
	if by == "region" {
		key = "pun_tags->>'addr:state'"
	}
	rows, err := s.pool.Query(ctx, `SELECT k, jsonb_object_agg(match_type, n), sum(n)::int FROM
		(SELECT `+key+` AS k, match_type, count(*) n FROM result WHERE pun_ref IS NOT NULL
		 GROUP BY 1, 2) s GROUP BY 1 ORDER BY 3 DESC LIMIT 200`)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := []any{}
	for rows.Next() {
		var k *string
		var counts []byte
		var total int
		if err := rows.Scan(&k, &counts, &total); err != nil {
			rows.Close()
			fail(w, r, err)
			return
		}
		out = append(out, map[string]any{"key": k, "total": total, "counts": rawJSON(counts)})
	}
	if err := rows.Err(); err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, r, 200, map[string]any{"generation": gen, "by": by, "rows": out})
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := ctxTimeout(r)
	defer cancel()
	rows, err := s.pool.Query(ctx, "SELECT key, value FROM kv_state")
	if err != nil {
		fail(w, r, err)
		return
	}
	kv := map[string]json.RawMessage{}
	var keys []string
	for rows.Next() {
		var k string
		var v []byte
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			fail(w, r, err)
			return
		}
		kv[k] = rawJSON(v)
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		fail(w, r, err)
		return
	}
	val := func(k string) any {
		if v, ok := kv[k]; ok {
			return v
		}
		return nil
	}
	obj := func(k string) map[string]any {
		m := map[string]any{}
		if v, ok := kv[k]; ok {
			_ = pyval.Decode(v, &m)
		}
		if m == nil {
			m = map[string]any{}
		}
		return m
	}
	present := func(k string) bool { v, ok := kv[k]; return ok && string(v) != "null" }
	osm := obj("osm")
	errs := map[string]json.RawMessage{}
	warnings := []json.RawMessage{}
	for _, k := range keys {
		if strings.HasPrefix(k, "error.") {
			errs[k[6:]] = kv[k]
		}
		if strings.HasSuffix(k, ".warning") {
			warnings = append(warnings, kv[k])
		}
	}
	// OSM data the comparison reflects: everything replicated so far, unless
	// a relevant change is still waiting for the next rebuild.
	var current any
	if present("conflation.dirty") {
		current = obj("conflation")["osm_timestamp"]
	} else {
		current = osm["timestamp"]
	}
	writeJSON(w, r, 200, map[string]any{
		"version": Version,
		"ok":      len(errs) == 0 && present("conflation") && osm["feed_status"] == "ready",
		"pun":     val("atp"),
		"osm": map[string]any{"data_timestamp": osm["timestamp"], "granularity": osm["granularity"],
			"sequence": osm["sequence"], "bootstrap_at": osm["bootstrap_at"],
			"feed": osm["feed"], "feed_status": osm["feed_status"]},
		"conflation":        val("conflation"),
		"pending_rebuild":   present("conflation.dirty"),
		"current_as_of":     current,
		"updater_heartbeat": val("updater.heartbeat"),
		"errors":            errs,
		"warnings":          warnings,
	})
}

func (s *Server) latestDump(w http.ResponseWriter, r *http.Request) {
	path := filepath.Join(s.cfg.DataDir, "exports", "latest.osm.pbf")
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		detail(w, r, http.StatusNotFound, "no export yet")
		return
	}
	f, err := os.Open(real)
	if err != nil {
		detail(w, r, http.StatusNotFound, "no export yet")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.openstreetmap.data+pbf")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(real)+`"`)
	http.ServeContent(w, r, filepath.Base(real), st.ModTime(), f)
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if _, err := s.pool.Exec(ctx, "SELECT 1"); err != nil {
		fail(w, r, err)
		return
	}
	writeJSON(w, r, 200, map[string]bool{"ok": true})
}

const docsHTML = `<!DOCTYPE html>
<html><head><title>PUN Viewer API - Swagger UI</title>
<link type="text/css" rel="stylesheet" href="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5/swagger-ui.css">
</head><body><div id="swagger-ui"></div>
<script src="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
<script>SwaggerUIBundle({url: "openapi.json", dom_id: "#swagger-ui", deepLinking: true});</script>
</body></html>`

func docs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(docsHTML))
}
