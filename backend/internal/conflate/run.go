package conflate

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/giopera/pun-viewer/backend/internal/config"
	"github.com/giopera/pun-viewer/backend/internal/db"
	"github.com/giopera/pun-viewer/backend/internal/pyval"
)

type punRow struct {
	lon, lat float64
	tags     Tags
}

type osmRow struct {
	version  *int32
	kind     string
	lon, lat float64
	tags     Tags
}

// pyFloat is written like Python's json.dumps writes a float (29.0, not 29),
// so the stored JSON stays identical to what the Python version wrote.
type pyFloat float64

func (f pyFloat) MarshalJSON() ([]byte, error) { return []byte(pyval.FormatFloat(float64(f))), nil }

// candJSON is one alternative OSM object, as stored in result.candidates.
type candJSON struct {
	OSMType   string  `json:"osm_type"`
	OSMID     int64   `json:"osm_id"`
	Lon       pyFloat `json:"lon"`
	Lat       pyFloat `json:"lat"`
	Kind      string  `json:"kind"`
	Operator  any     `json:"operator"`
	DistanceM pyFloat `json:"distance_m"`
	Score     pyFloat `json:"score"`
	Taken     *bool   `json:"taken,omitempty"`
}

type outRow struct {
	id, mtype   string
	tagStatus   *string
	ambiguous   bool
	lon, lat    float64
	punRef      *string
	plon, plat  *float64
	ptags       Tags
	okey        *OSMKey
	version     *int32
	olon, olat  *float64
	otags       Tags
	dist, score *float64
	diff        Diff
	cands       []candJSON
}

// Stats is the summary stored in kv_state["conflation"].
type Stats map[string]any

func jsonOrNil(v any, isNil bool) any {
	if isNil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// Run rebuilds the result table in one transaction.
func Run(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool) (Stats, error) {
	t0 := time.Now()
	dirty, err := db.GetMap(ctx, pool, "conflation.dirty")
	if err != nil {
		return nil, err
	}
	osmState, err := db.GetMap(ctx, pool, "osm")
	if err != nil {
		return nil, err
	}
	osmTS := osmState["timestamp"] // OSM data this run reflects

	pun := map[string]punRow{}
	rows, err := pool.Query(ctx, "SELECT ref, ST_X(geom), ST_Y(geom), tags FROM pun_station")
	if err != nil {
		return nil, err
	}
	var punOrder []string
	for rows.Next() {
		var ref string
		var r punRow
		var raw []byte
		if err := rows.Scan(&ref, &r.lon, &r.lat, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		if r.tags, err = pyval.DecodeTags(raw); err != nil {
			rows.Close()
			return nil, err
		}
		if r.tags == nil {
			r.tags = Tags{}
		}
		// Snapshots imported before December 2026 still carry ref and suffixed EVSE ids.
		r.tags = NormalizePUNTags(r.tags)
		pun[ref] = r
		punOrder = append(punOrder, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	osm := map[OSMKey]osmRow{}
	var osmOrder []OSMKey
	rows, err = pool.Query(ctx, "SELECT osm_type::text, osm_id, version, kind, ST_X(geom), ST_Y(geom), tags FROM osm_station")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k OSMKey
		var r osmRow
		var raw []byte
		if err := rows.Scan(&k.Type, &k.ID, &r.version, &r.kind, &r.lon, &r.lat, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		if r.tags, err = pyval.DecodeTags(raw); err != nil {
			rows.Close()
			return nil, err
		}
		if r.tags == nil {
			r.tags = Tags{}
		}
		osm[k] = r
		osmOrder = append(osmOrder, k)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	deg := cfg.MatchRadiusM / 111_320 * 1.6 // bbox prefilter, generous for longitude at 47°N
	rows, err = pool.Query(ctx, `
		SELECT p.ref, o.osm_type::text, o.osm_id, ST_Distance(p.geom::geography, o.geom::geography) AS d
		FROM pun_station p JOIN osm_station o ON o.geom && ST_Expand(p.geom, $1::float8)
		WHERE ST_DWithin(p.geom::geography, o.geom::geography, $2::float8)
		ORDER BY p.ref, o.osm_type, o.osm_id`, deg, cfg.MatchRadiusM) // ties are broken the same way every run
	if err != nil {
		return nil, err
	}
	byPUN := map[string][]*Cand{}
	var byPUNOrder []string
	var all []*Cand
	for rows.Next() {
		var ref string
		var k OSMKey
		var d float64
		if err := rows.Scan(&ref, &k.Type, &k.ID, &d); err != nil {
			rows.Close()
			return nil, err
		}
		ptags := pun[ref].tags
		o := osm[k]
		isRef := false
		for _, rk := range RefKeys {
			if v, ok := o.tags[rk]; ok && v == any(ref) {
				isRef = true
			}
		}
		if !isRef {
			isRef = intersects(EVSECores(ptags[EVSEKey]), EVSECores(o.tags[EVSEKey]))
		}
		op := OperatorSimilarity(ptags, o.tags)
		so := SocketOverlap(ptags, o.tags)
		c := &Cand{PUN: ref, OSM: k, Dist: d, Op: op, Sock: so, Ref: isRef,
			Score: ScorePair(d, op, so, isRef, o.kind, cfg.MatchRadiusM)}
		if _, ok := byPUN[ref]; !ok {
			byPUNOrder = append(byPUNOrder, ref)
		}
		byPUN[ref] = append(byPUN[ref], c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, ref := range byPUNOrder {
		all = append(all, byPUN[ref]...)
	}

	// Greedy one-to-one assignment, best score first.
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Score != all[j].Score {
			return all[i].Score > all[j].Score
		}
		return all[i].Dist < all[j].Dist
	})
	usedPUN := map[string]bool{}
	usedOSM := map[OSMKey]bool{}
	type matched struct {
		mtype  string
		c      *Cand
		others []*Cand
	}
	var matches []matched
	for _, c := range all {
		if usedPUN[c.PUN] || usedOSM[c.OSM] {
			continue
		}
		var others []*Cand
		for _, o := range byPUN[c.PUN] {
			if o != c && !usedOSM[o.OSM] {
				others = append(others, o)
			}
		}
		amb := false
		if !c.Ref {
			for _, o := range others {
				if math.Abs(o.Score-c.Score) < 0.02 && o.Dist <= math.Max(cfg.NearRadiusM, c.Dist) &&
					osm[o.OSM].kind == osm[c.OSM].kind {
					amb = true
					break
				}
			}
		}
		mtype := Classify(*c, cfg.NearRadiusM)
		if mtype == "" {
			continue
		}
		usedPUN[c.PUN] = true
		usedOSM[c.OSM] = true
		var close []*Cand
		if amb {
			for _, o := range others {
				if math.Abs(o.Score-c.Score) < 0.02 {
					close = append(close, o)
				}
			}
		}
		matches = append(matches, matched{mtype, c, close})
	}

	cstate, err := db.GetMap(ctx, pool, "conflation")
	if err != nil {
		return nil, err
	}
	prevGen, _ := pyval.Float(cstate["generation"])
	gen := int(prevGen) + 1

	// PUN stations sharing an already matched OSM object.
	shared := map[string]*Cand{}
	var sharedOrder []string
	for _, ref := range byPUNOrder {
		if usedPUN[ref] {
			continue
		}
		cs := append([]*Cand(nil), byPUN[ref]...)
		sort.SliceStable(cs, func(i, j int) bool { return cs[i].Dist < cs[j].Dist })
		for _, c := range cs {
			if usedOSM[c.OSM] && c.Dist <= cfg.NearRadiusM && !(c.Op != nil && *c.Op < 0.3) {
				shared[ref] = c
				sharedOrder = append(sharedOrder, ref)
				break
			}
		}
	}
	// When several PUN entries share one OSM object, OSM describes the whole
	// site: compare it against the PUN entries combined (summed connectors).
	// Only for the All The Places export, which splits PUN locations into
	// partial entries; locations read directly from PUN are complete.
	atpState, err := db.GetMap(ctx, pool, "atp")
	if err != nil {
		return nil, err
	}
	source, ok := atpState["source"]
	splitSource := !ok || source == "atp"
	combined := map[OSMKey]Tags{}
	group := map[OSMKey][]string{}
	for _, m := range matches {
		group[m.c.OSM] = append(group[m.c.OSM], m.c.PUN)
	}
	for _, ref := range sharedOrder {
		c := shared[ref]
		group[c.OSM] = append(group[c.OSM], ref)
	}
	if splitSource {
		for k, refs := range group {
			if len(refs) > 1 {
				sets := make([]Tags, len(refs))
				for i, r := range refs {
					sets[i] = pun[r].tags
				}
				combined[k] = CombineTags(sets)
			}
		}
	}

	counts := map[string]int{}
	tagCounts := map[string]int{}
	nAmbiguous := 0
	var out []outRow

	candOf := func(o *Cand, taken *bool) candJSON {
		r := osm[o.OSM]
		var op any
		if v, ok := r.tags["operator"]; ok {
			op = v
		}
		return candJSON{OSMType: o.OSM.Type, OSMID: o.OSM.ID, Lon: pyFloat(r.lon), Lat: pyFloat(r.lat), Kind: r.kind,
			Operator: op, DistanceM: pyFloat(pyval.Round(o.Dist, 1)), Score: pyFloat(o.Score), Taken: taken}
	}
	add := func(r outRow) {
		if r.punRef != nil {
			p := pun[*r.punRef]
			r.plon, r.plat = &p.lon, &p.lat
		}
		if r.okey != nil {
			o := osm[*r.okey]
			r.version, r.olon, r.olat, r.otags = o.version, &o.lon, &o.lat, o.tags
			if r.ptags != nil {
				base := r.ptags
				if c, ok := combined[*r.okey]; ok {
					base = c
				}
				// Locations read directly from PUN have their charging points
				// counted (capacity = number of EVSE ids): when one location is
				// the whole OSM object, its capacity must match exactly.
				exact := !splitSource && len(group[*r.okey]) == 1
				st, diff := TagCheckCounted(base, o.tags, exact)
				r.tagStatus, r.diff = &st, diff
				tagCounts[st]++
			}
		}
		counts[r.mtype]++
		if r.ambiguous {
			nAmbiguous++
		}
		out = append(out, r)
	}
	ptr := func(f float64) *float64 { return &f }

	for _, m := range matches {
		c := m.c
		p := pun[c.PUN]
		others := append([]*Cand(nil), m.others...)
		sort.SliceStable(others, func(i, j int) bool { return others[i].Score > others[j].Score })
		if len(others) > 5 {
			others = others[:5]
		}
		var cands []candJSON
		for _, o := range others {
			cands = append(cands, candOf(o, nil))
		}
		ref, key := c.PUN, c.OSM
		add(outRow{id: "pun:" + ref, mtype: m.mtype, lon: p.lon, lat: p.lat, punRef: &ref, ptags: p.tags, okey: &key,
			dist: ptr(pyval.Round(c.Dist, 1)), score: ptr(c.Score), cands: cands, ambiguous: len(m.others) > 0})
	}
	for _, ref := range sharedOrder {
		c := shared[ref]
		p := pun[ref]
		ref, key := ref, c.OSM
		add(outRow{id: "pun:" + ref, mtype: "shared", lon: p.lon, lat: p.lat, punRef: &ref, ptags: p.tags, okey: &key,
			dist: ptr(pyval.Round(c.Dist, 1)), score: ptr(c.Score)})
		usedPUN[ref] = true
	}
	for _, ref := range punOrder {
		if usedPUN[ref] {
			continue
		}
		p := pun[ref]
		// Nearest (unassigned or not) OSM objects as a hint for mappers.
		near := append([]*Cand(nil), byPUN[ref]...)
		sort.SliceStable(near, func(i, j int) bool { return near[i].Dist < near[j].Dist })
		if len(near) > 3 {
			near = near[:3]
		}
		var cands []candJSON
		for _, o := range near {
			taken := usedOSM[o.OSM]
			cands = append(cands, candOf(o, &taken))
		}
		ref := ref
		add(outRow{id: "pun:" + ref, mtype: "pun_only", lon: p.lon, lat: p.lat, punRef: &ref, ptags: p.tags, cands: cands})
	}
	for _, k := range osmOrder {
		if usedOSM[k] {
			continue
		}
		o := osm[k]
		k := k
		add(outRow{id: fmt.Sprintf("osm:%s%d", k.Type, k.ID), mtype: "osm_only", lon: o.lon, lat: o.lat, okey: &k})
	}

	stats := Stats{
		"generation": gen, "model": ModelVersion, "osm_timestamp": osmTS, "built_at": pyval.IsoNow(),
		"counts": counts, "tag_counts": tagCounts, "ambiguous": nAmbiguous,
		"pun_total": len(pun), "osm_total": len(osm),
	}
	dirtyAt, _ := pyval.Float(dirty["at"])

	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `CREATE TEMP TABLE result_in (
			id text, match_type text, tag_status text, ambiguous boolean, lon float8, lat float8,
			pun_ref text, plon float8, plat float8, pun_tags jsonb, osm_type text, osm_id bigint, osm_version integer,
			olon float8, olat float8, osm_tags jsonb, distance_m real, score real, diff jsonb, candidates jsonb
		) ON COMMIT DROP`); err != nil {
			return err
		}
		src := make([][]any, len(out))
		for i, r := range out {
			var ot *string
			var oid *int64
			if r.okey != nil {
				ot, oid = &r.okey.Type, &r.okey.ID
			}
			var dist, score *float32
			if r.dist != nil {
				d, s := float32(*r.dist), float32(*r.score)
				dist, score = &d, &s
			}
			src[i] = []any{r.id, r.mtype, r.tagStatus, r.ambiguous, r.lon, r.lat, r.punRef, r.plon, r.plat,
				jsonOrNil(r.ptags, r.ptags == nil), ot, oid, r.version, r.olon, r.olat,
				jsonOrNil(r.otags, r.otags == nil), dist, score,
				jsonOrNil(r.diff, r.diff == nil), jsonOrNil(r.cands, r.cands == nil)}
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"result_in"}, []string{"id", "match_type", "tag_status", "ambiguous",
			"lon", "lat", "pun_ref", "plon", "plat", "pun_tags", "osm_type", "osm_id", "osm_version", "olon", "olat",
			"osm_tags", "distance_m", "score", "diff", "candidates"}, pgx.CopyFromRows(src)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM result"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO result (id, match_type, tag_status, ambiguous, geom, pun_ref, pun_geom,
				pun_tags, osm_type, osm_id, osm_version, osm_geom, osm_tags, distance_m, score, diff, candidates, generation)
			SELECT id, match_type, tag_status, ambiguous, ST_SetSRID(ST_MakePoint(lon, lat), 4326), pun_ref,
				CASE WHEN plon IS NOT NULL THEN ST_SetSRID(ST_MakePoint(plon, plat), 4326) END, pun_tags,
				osm_type, osm_id, osm_version,
				CASE WHEN olon IS NOT NULL THEN ST_SetSRID(ST_MakePoint(olon, olat), 4326) END, osm_tags,
				distance_m, score, diff, candidates, $1
			FROM result_in`, gen); err != nil {
			return err
		}
		stats["duration_s"] = pyval.Round(time.Since(t0).Seconds(), 1)
		if err := db.SetState(ctx, tx, "conflation", stats); err != nil {
			return err
		}
		// Only clear the flag if nothing changed since we read the inputs.
		_, err := tx.Exec(ctx, "DELETE FROM kv_state WHERE key = 'conflation.dirty' AND (value->>'at')::float8 <= $1", dirtyAt)
		return err
	})
	if err != nil {
		return nil, err
	}
	slog.Info("conflation done", "generation", gen, "counts", counts, "seconds", stats["duration_s"])
	return stats, nil
}
