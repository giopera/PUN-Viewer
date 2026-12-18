// Package conflate matches PUN stations to OSM charging stations.
//
// Every result has two independent classifications plus a flag.
//
// Match type (how the PUN station was found on OSM):
//
//	ref        the OSM object carries the PUN reference (ref:PUN / ref:pun / pun:ref).
//	near       an OSM object within NEAR_RADIUS_M (50 m).
//	probable   between NEAR_RADIUS_M and MATCH_RADIUS_M, and operator or sockets agree.
//	shared     close to an OSM object already matched to another PUN station of a
//	           compatible operator: OSM maps several PUN locations as one feature.
//	pun_only   no suitable OSM object: missing from OSM.
//	osm_only   OSM object with no PUN station assigned.
//
// Tag status (matched stations only):
//
//	ok         every PUN tag is on OSM with the same (or an equivalent) value.
//	missing    no conflicts, but some PUN tags are absent on OSM.
//	conflict   at least one tag is present on both sides with different values.
//
// ambiguous is a flag: another OSM object is an almost equally good candidate.
package conflate

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/giopera/pun-viewer/backend/internal/pyval"
)

// Tags is a tag dictionary (values are usually strings).
type Tags = pyval.Tags

var RefKeys = []string{"ref:PUN", "ref:pun", "pun:ref", "ref:IT:PUN"}

// EVSEKey holds EU EVSE ids (IT*PLN*EE000470*1;...), one per charging point.
const EVSEKey = "ref:EU:EVSE"

// NormalizePUNTags drops the internal PUN location ref (kept as the row key,
// not a tag for OSM) and writes ref:EU:EVSE as station ids (no *N suffix).
func NormalizePUNTags(t Tags) Tags {
	delete(t, "ref")
	if v, ok := t[EVSEKey]; ok && !pyval.Empty(v) {
		if n := NormalizeEVSE(pyval.Str(v)); n != "" {
			t[EVSEKey] = n
		} else {
			delete(t, EVSEKey)
		}
	}
	return t
}

// ModelVersion: bump when the meaning of the result table changes; the worker
// then rebuilds the comparison on start-up instead of waiting for new data.
const ModelVersion = 4

func set(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func intersects(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

func setEqual(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

var (
	shortNumber = regexp.MustCompile(`^\d{1,3}$`)
	// A charging point number written with an underscore: E24BZ8699D_1.
	underscoreSuffix = regexp.MustCompile(`_\d{1,3}$`)
)

// EVSEStation strips the charging point number from one EVSE id, so that it
// names the station: IT*PLN*EE000470*2 gives IT*PLN*EE000470. Some operators
// add two numbers (ITREPEGSP00935*1*1, IT*PWY*EP0101*01*2); all trailing
// short numbers go, but never the country, operator code and station part,
// so IT*ABC*12345*1 gives IT*ABC*12345.
func EVSEStation(id string) string {
	id = strings.TrimSpace(id)
	parts := strings.Split(id, "*")
	keep := 1 // the station part
	if len(parts) >= 2 && isAlpha2(parts[0]) {
		keep = 2 // country
		if len(parts) >= 3 && len(parts[1]) == 3 {
			keep = 3 // and operator code (PLN, ENX, ...)
		}
	}
	for len(parts) > keep && shortNumber.MatchString(parts[len(parts)-1]) {
		parts = parts[:len(parts)-1]
	}
	last := len(parts) - 1
	for last >= keep-1 && underscoreSuffix.MatchString(parts[last]) {
		stripped := underscoreSuffix.ReplaceAllString(parts[last], "")
		if len(stripped) < 3 {
			break
		}
		parts[last] = stripped
	}
	return strings.Join(parts, "*")
}

// NormalizeEVSE rewrites a ref:EU:EVSE value as its station ids: the *1, *2...
// suffixes are removed and repeated ids listed once, sorted.
// "IT*PLN*EE000470*1;IT*PLN*EE000470*2" becomes "IT*PLN*EE000470".
func NormalizeEVSE(value string) string {
	seen := map[string]bool{}
	var out []string
	for _, v := range strings.Split(value, ";") {
		if v = EVSEStation(v); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ";")
}

// EVSEIDs gives the station ids of a ref:EU:EVSE value, upper case and
// without separators ("IT*PLN*EE000470*1" and "ITPLNEE000470" are the same).
func EVSEIDs(value any) map[string]bool {
	out := map[string]bool{}
	if !pyval.Truthy(value) {
		return out
	}
	for _, v := range strings.Split(pyval.Str(value), ";") {
		v = strings.ToUpper(EVSEStation(v))
		v = evseSep.ReplaceAllString(v, "")
		if v != "" {
			out[v] = true
		}
	}
	return out
}

var evseSep = regexp.MustCompile(`[*\-\s]+`)

func isAlpha2(s string) bool {
	if len(s) != 2 {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) {
			return false
		}
	}
	return true
}

// EVSECores gives the station part of each id, without the charging point
// suffix, the country and the operator code. OSM often holds the station id
// written with other separators or an older operator code: IT-BEC-EE005658 and
// IT*PLN*EE005658*1 both give E005658 (the 'E' that marks an EVSE id is
// dropped). Ids with no operator code keep their whole station part
// (IT*REVETACR2243621S1147*1 gives REVETACR2243621S1147), and short numeric
// leftovers (under 4 characters) are ignored, so two unrelated ids never
// match on a bare "1".
func EVSECores(value any) map[string]bool {
	out := map[string]bool{}
	if !pyval.Truthy(value) {
		return out
	}
	for _, v := range strings.Split(pyval.Str(value), ";") {
		var parts []string
		for _, p := range evseSep.Split(strings.ToUpper(EVSEStation(v)), -1) {
			if p != "" {
				parts = append(parts, p)
			}
		}
		if len(parts) == 0 {
			continue
		}
		var core string
		switch {
		case len(parts) >= 3 && isAlpha2(parts[0]) && len(parts[1]) == 3:
			core = strings.Join(parts[2:], "")
		case len(parts) >= 2 && isAlpha2(parts[0]):
			core = strings.Join(parts[1:], "")
		default:
			core = strings.Join(parts, "")
		}
		if strings.HasPrefix(core, "E") && len(core) > 1 {
			core = core[1:]
		}
		if len(core) < 4 {
			continue
		}
		out[core] = true
	}
	return out
}

// Legal-form noise in operator names.
var legal = regexp.MustCompile(`\b(s\.?\s?p\.?\s?a|s\.?\s?r\.?\s?l\.?\s?s?|s\.?\s?a\.?\s?s|s\.?\s?n\.?\s?c|gmbh|ag|ltd|limited|` +
	`inc|spa|srl|srls|sa|bv|nv|societa|società|unipersonale|a socio unico|italia|italy|vendita|` +
	`group|holding|s\.?c\.?a\.?r\.?l)\b`)

var (
	nonAlnum = regexp.MustCompile(`[^a-z0-9 ]`)
	spaces   = regexp.MustCompile(`\s+`)
)

// Aliases between the legal names in PUN and the names mappers use in OSM,
// in the original order (a later entry wins for a name listed twice).
var aliases = []struct {
	canon string
	names []string
}{
	{"enelx", []string{"enel x", "enel x way", "enelxway", "enel", "enx", "enel x way italia", "enel x mobility"}},
	{"becharge", []string{"be charge", "bec", "becharge", "plenitude", "eni plenitude", "plenitude on the road", "eniplenitude", "eni"}},
	{"a2a", []string{"a2a", "a2a e mobility", "a2a energia", "a2a emobility"}},
	{"repower", []string{"repower"}},
	{"ewiva", []string{"ewiva", "evviva"}},
	{"neogy", []string{"neogy"}},
	{"duferco", []string{"duferco", "duferco mobility", "duferco energia", "d mobility"}},
	{"free to x", []string{"free to x", "freetox", "free to x autostrade"}},
	{"ionity", []string{"ionity"}},
	{"tesla", []string{"tesla", "tesla supercharger", "tesla motors"}},
	{"atlante", []string{"atlante"}},
	{"a22", []string{"a22", "autostrada del brennero"}},
	{"electra", []string{"electra"}},
	{"hera", []string{"hera", "hera comm", "heracomm"}},
	{"iren", []string{"iren", "iren mercato"}},
	{"edison", []string{"edison", "edison energia"}},
	{"go electric", []string{"go electric", "go electric stations"}},
	{"evway", []string{"evway", "ev way", "route220"}},
	{"alperia", []string{"alperia", "neogy"}},
	{"estra", []string{"estra", "estra energie"}},
	{"porsche", []string{"porsche", "porsche sales marketplace"}},
}

var (
	aliasIndex = map[string]string{}
	aliasByLen []string // aliases, longest first
)

func init() {
	for _, a := range aliases {
		for _, n := range a.names {
			if _, seen := aliasIndex[n]; !seen {
				aliasByLen = append(aliasByLen, n)
			}
			aliasIndex[n] = a.canon
		}
	}
	sort.SliceStable(aliasByLen, func(i, j int) bool { return len(aliasByLen[i]) > len(aliasByLen[j]) })
}

// NormName lower-cases an operator name and strips accents, punctuation and
// legal forms. "" means nothing left.
func NormName(value string) string {
	if value == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range norm.NFKD.String(value) {
		if r < 128 {
			b.WriteRune(r)
		}
	}
	s := strings.ToLower(b.String())
	s = strings.NewReplacer("&", " ", ".", " ", "-", " ", "_", " ").Replace(s)
	s = legal.ReplaceAllString(s, " ")
	s = nonAlnum.ReplaceAllString(s, " ")
	s = strings.TrimSpace(spaces.ReplaceAllString(s, " "))
	return s
}

// CanonOperator maps an operator name to its canonical alias.
func CanonOperator(value string) string {
	s := NormName(value)
	if s == "" {
		return ""
	}
	if c, ok := aliasIndex[s]; ok {
		return c
	}
	for _, a := range aliasByLen {
		if len(a) >= 4 && (strings.HasPrefix(s, a+" ") || s == a) {
			return aliasIndex[a]
		}
	}
	return s
}

func get(t Tags, k string) any {
	if t == nil {
		return nil
	}
	return t[k]
}

func words(s string) map[string]bool { return set(strings.Fields(s)...) }

// OperatorSimilarity is 1.0 for the same operator, 0.0 clearly different, and
// nil when there is nothing to compare.
func OperatorSimilarity(pun, osm Tags) *float64 {
	p := ""
	if v := get(pun, "operator"); pyval.Truthy(v) {
		p = CanonOperator(pyval.Str(v))
	}
	var names []string
	for _, k := range []string{"operator", "brand", "network", "name", "owner"} {
		if v := get(osm, k); pyval.Truthy(v) {
			names = append(names, strings.Split(pyval.Str(v), ";")...)
		}
	}
	if p == "" || len(names) == 0 {
		return nil
	}
	best := 0.0
	pt := words(p)
	for _, raw := range names {
		o := CanonOperator(raw)
		if o == "" {
			continue
		}
		if o == p {
			one := 1.0
			return &one
		}
		ot := words(o)
		if len(pt) > 0 && len(ot) > 0 {
			inter, union := 0, len(pt)
			for w := range ot {
				if pt[w] {
					inter++
				} else {
					union++
				}
			}
			best = math.Max(best, float64(inter)/float64(union))
		}
	}
	return &best
}

var socketAliases = map[string]string{"type2_cable": "type2", "tesla_supercharger": "type2_combo", "tesla_standard": "type2"}

// Sockets lists the socket types present in the tags.
func Sockets(t Tags) map[string]bool {
	out := map[string]bool{}
	for k, v := range t {
		if !strings.HasPrefix(k, "socket:") {
			continue
		}
		parts := strings.Split(k, ":")
		if len(parts) != 2 {
			continue
		}
		if s, ok := v.(string); ok && (s == "no" || s == "0") {
			continue
		}
		name := parts[1]
		if a, ok := socketAliases[name]; ok {
			name = a
		}
		out[name] = true
	}
	return out
}

// SocketOverlap is the Jaccard index of the socket types, nil if either side has none.
func SocketOverlap(pun, osm Tags) *float64 {
	a, b := Sockets(pun), Sockets(osm)
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	inter, union := 0, len(a)
	for k := range b {
		if a[k] {
			inter++
		} else {
			union++
		}
	}
	r := float64(inter) / float64(union)
	return &r
}

var numRe = regexp.MustCompile(`[\d.,]+`)

// parseNum reads the first number in a value; watts are turned into kW.
func parseNum(v string) (float64, bool) {
	if v == "" {
		return 0, false
	}
	m := numRe.FindString(v)
	if m == "" {
		return 0, false
	}
	x, err := strconv.ParseFloat(strings.ReplaceAll(m, ",", "."), 64)
	if err != nil {
		return 0, false
	}
	low := strings.ToLower(v)
	hasW := strings.Contains(low, "w")
	if (hasW && !strings.Contains(low, "kw")) || (!hasW && x > 1000) {
		x /= 1000 // plain watts ("22000 W" or a bare "22144")
	}
	return x, true
}

var meta = set("ref", "amenity", "name")

func normHours(v string) string {
	s := strings.ToLower(spaces.ReplaceAllString(strings.TrimSpace(v), " "))
	switch s {
	case "24/7", "mo-su 00:00-24:00", "mo-su 00:00-23:59", "00:00-24:00":
		return "24/7"
	}
	return s
}

func isCount(key string) bool {
	return key == "capacity" || (strings.HasPrefix(key, "socket:") && strings.Count(key, ":") == 1)
}

// CompareValue returns "same", "equiv" (same meaning, written differently),
// "fewer" (PUN count lower), "partial" (ref:EU:EVSE: only some stations in
// common) or "conflict".
func CompareValue(key, pv, ov string) string {
	if strings.TrimSpace(pv) == strings.TrimSpace(ov) {
		return "same"
	}
	if key == "operator" {
		sim := OperatorSimilarity(Tags{"operator": pv}, Tags{"operator": ov})
		if sim != nil && *sim < 0.3 {
			return "conflict"
		}
		return "equiv"
	}
	if strings.HasSuffix(key, "output") {
		a, aok := parseNum(pv)
		b, bok := parseNum(ov)
		if aok && bok {
			// Nominal vs measured power differ slightly (22 vs 22.1 / 20.4 kW).
			if math.Abs(a-b) <= math.Max(0.6, 0.1*math.Max(a, b)) {
				return "equiv"
			}
			return "conflict"
		}
	}
	if key == "opening_hours" {
		if normHours(pv) == normHours(ov) {
			return "equiv"
		}
		return "conflict"
	}
	if key == EVSEKey {
		a, b := EVSEIDs(pv), EVSEIDs(ov)
		if setEqual(a, b) {
			return "equiv"
		}
		// The same stations written with another separator or an older
		// operator code (IT-BEC-EE001559 for IT*PLN*EE001559) are equivalent;
		// sharing only some stations is "partial".
		ca, cb := EVSECores(pv), EVSECores(ov)
		if len(ca) > 0 && setEqual(ca, cb) {
			return "equiv"
		}
		if intersects(a, b) || intersects(ca, cb) {
			return "partial"
		}
		return "conflict"
	}
	if isCount(key) {
		a, aok := parseNum(pv)
		b, bok := parseNum(ov)
		if aok && bok {
			if a == b {
				return "equiv"
			}
			// PUN may not list every charging point of a site, so a lower PUN
			// count is not evidence against OSM; only a higher one is a conflict.
			if a < b {
				return "fewer"
			}
			return "conflict"
		}
	}
	if strings.ToLower(strings.TrimSpace(pv)) == strings.ToLower(strings.TrimSpace(ov)) {
		return "equiv"
	}
	return "conflict"
}

// Diff maps each key that is not identical to [pun_value, osm_value, state].
type Diff map[string][3]any

// TagCheck compares the PUN tags with the OSM tags and returns the status
// ("ok", "missing" or "conflict") and the differences.
func TagCheck(pun, osm Tags) (string, Diff) { return TagCheckCounted(pun, osm, false) }

// TagCheckCounted is TagCheck where exactCapacity says that the PUN capacity
// is the counted number of charging points of the whole site (one complete
// PUN location for this OSM object). OSM must then have the same capacity: a
// higher one is a conflict too, not just "fewer".
func TagCheckCounted(pun, osm Tags, exactCapacity bool) (string, Diff) {
	diff := Diff{}
	keys := make([]string, 0, len(pun))
	for k := range pun {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		pv := pun[k]
		if meta[k] || strings.HasPrefix(k, "addr:") || strings.HasPrefix(k, "@") || pyval.Empty(pv) {
			continue
		}
		ov, ok := osm[k]
		if !ok || ov == nil {
			diff[k] = [3]any{pv, nil, "missing"}
			continue
		}
		st := CompareValue(k, pyval.Str(pv), pyval.Str(ov))
		if st == "fewer" && k == "capacity" && exactCapacity {
			st = "conflict"
		}
		if st != "same" {
			diff[k] = [3]any{pv, ov, st}
		}
	}
	status := "ok"
	for _, d := range diff {
		if d[2] == "conflict" {
			return "conflict", diff
		}
		if d[2] == "missing" || d[2] == "partial" { // OSM lacks some PUN stations
			status = "missing"
		}
	}
	return status, diff
}

// CombineTags merges the tags of several PUN entries describing one site.
func CombineTags(sets []Tags) Tags {
	out := Tags{}
	for k, v := range sets[0] {
		out[k] = v
	}
	keys := map[string]bool{}
	for _, t := range sets {
		for k := range t {
			keys[k] = true
		}
	}
	for k := range keys {
		var vals []any
		for _, t := range sets {
			if v, ok := t[k]; ok {
				vals = append(vals, v)
			}
		}
		switch {
		case k == EVSEKey:
			ids := map[string]bool{}
			for _, v := range vals {
				for _, id := range strings.Split(pyval.Str(v), ";") {
					if id = strings.TrimSpace(id); id != "" {
						ids[id] = true
					}
				}
			}
			list := make([]string, 0, len(ids))
			for id := range ids {
				list = append(list, id)
			}
			sort.Strings(list)
			out[k] = strings.Join(list, ";")
		case isCount(k):
			sum, all := 0.0, true
			for _, v := range vals {
				n, ok := parseNum(pyval.Str(v))
				if !ok {
					all = false
					break
				}
				sum += n
			}
			if all {
				out[k] = strconv.FormatInt(int64(sum), 10)
			}
		case strings.HasSuffix(k, "output"):
			best, any := 0.0, false
			for _, v := range vals {
				if n, ok := parseNum(pyval.Str(v)); ok && (!any || n > best) {
					best, any = n, true
				}
			}
			if any {
				out[k] = pyval.Num(best) + " kW"
			}
		default:
			if _, ok := out[k]; !ok {
				out[k] = vals[0]
			}
		}
	}
	return out
}

// Cand is a possible PUN-OSM pair.
type Cand struct {
	PUN   string
	OSM   OSMKey
	Dist  float64
	Op    *float64
	Sock  *float64
	Ref   bool
	Score float64
}

// OSMKey identifies an OSM object.
type OSMKey struct {
	Type string
	ID   int64
}

// ScorePair combines distance, operator, sockets and reference into one score.
func ScorePair(dist float64, op, sock *float64, ref bool, kind string, radius float64) float64 {
	if ref {
		return 2.0
	}
	s := 0.6 * math.Max(0, 1-dist/radius)
	if op == nil {
		s += 0.25 * 0.5
	} else {
		s += 0.25 * *op
	}
	if sock == nil {
		s += 0.15 * 0.5
	} else {
		s += 0.15 * *sock
	}
	if kind == "charge_point" {
		s -= 0.1 // prefer the station feature over its individual charge points
	}
	return pyval.Round(s, 4)
}

// Classify returns the geometric / reference match type, or "" if the
// candidate is not a match.
func Classify(c Cand, near float64) string {
	if c.Ref {
		return "ref"
	}
	if c.Dist <= near {
		return "near"
	}
	// Further away: only accept when the attributes agree. The operator is the
	// strongest signal; sockets decide only when OSM has no operator.
	var agree, disagree bool
	if c.Op != nil {
		agree, disagree = *c.Op >= 0.5, *c.Op < 0.3
	} else {
		agree = c.Sock != nil && *c.Sock > 0
		disagree = c.Sock != nil && *c.Sock == 0
	}
	if agree && !disagree {
		return "probable"
	}
	return ""
}
