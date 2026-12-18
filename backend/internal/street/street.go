// Package street normalizes the street names of PUN addresses.
//
// The PUN gives one free-text address per location ("Via Roma, 12", "VIA
// ROMA 12", "Giuseppe Garibaldi", "TASSULLO - Via dei Glavasi 12"). It is split
// into addr:street and addr:housenumber, and the street name is completed
// with its DUG (denominazione urbanistica generica: Via, Piazza, Corso...)
// when the PUN left it out, using the names of the OpenStreetMap streets
// around the station: "Giuseppe Garibaldi" next to OSM's "Via Giuseppe
// Garibaldi" becomes "Via Giuseppe Garibaldi". When a nearby OSM street has
// the same name, its spelling is used ("VIA ROMA" → "Via Roma").
//
// The OSM names come from the OSM updater (POST /v1/nearby), cached in the
// table street_lookup; see lookup.go.
package street

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// dugs are the generic names that can start an Italian street name (from the
// ANNCSU list of DUG, the common ones), plus French and Slovene ones used in
// Valle d'Aosta and Friuli Venezia Giulia. Multi-word ones come first.
var dugs = []string{
	"strada statale", "strada provinciale", "strada regionale", "strada comunale", "strada vicinale",
	"strada privata", "strada consortile", "strada vecchia", "strada nuova", "via privata", "via vecchia",
	"via nuova", "via provinciale", "via comunale", "via vicinale", "viale privato", "salita privata",
	"calata", "calle", "campiello", "campo", "cavalcavia", "circonvallazione", "circumvallazione",
	"contrada", "corso", "corte", "cortile", "crocevia", "discesa", "frazione", "fondamenta",
	"galleria", "giardino", "largo", "larghetto", "litoranea", "località", "localita", "loc",
	"lungadige", "lungarno", "lungolago", "lungomare", "lungoparco", "lungofiume", "lungotevere",
	"lungo", "molo", "mura", "parco", "passaggio", "passeggiata", "piazza", "piazzale", "piazzetta",
	"ponte", "portico", "rampa", "regione", "rione", "riva", "rotonda", "rua", "ruga", "rio terà",
	"salita", "salizada", "scalinata", "scesa", "sentiero", "sottopassaggio", "spalto", "stradone",
	"stradella", "stretto", "strada", "superstrada", "tangenziale", "tondo", "traversa", "tratturo",
	"vallone", "via", "viale", "vialetto", "vico", "vicolo", "vicoletto", "villaggio", "borgo",
	"borgata", "baglio", "zona", "autostrada", "raccordo", "svincolo", "quartiere", "lottizzazione",
	"provinciale", "statale", "regionale", "riviera", "cascina", "masseria", "podere", "nucleo industriale",
	"rue", "route", "chemin", "place", "avenue", "ulica", "trg", "cesta", "pot",
}

// germanSuffixes end German street names (Alto Adige): the DUG is inside the word.
var germanSuffixes = []string{"straße", "strasse", "gasse", "weg", "platz", "allee", "ring", "steig", "promenade", "gässchen"}

// abbreviations of DUG as the PUN writes them, by their key (see key).
var abbreviations = map[string]string{
	"v": "Via", "vl": "Viale", "v le": "Viale", "vle": "Viale", "p za": "Piazza", "p zza": "Piazza", "pza": "Piazza",
	"pzza": "Piazza", "p le": "Piazzale", "p zale": "Piazzale", "pzle": "Piazzale", "c so": "Corso",
	"cso": "Corso", "l go": "Largo", "lgo": "Largo", "str": "Strada", "loc": "Località",
	"fraz": "Frazione", "vic": "Vicolo", "c da": "Contrada",
	"ctr": "Contrada", "s s": "Strada Statale", "ss": "Strada Statale", "s p": "Strada Provinciale",
	"sp": "Strada Provinciale", "s r": "Strada Regionale", "sr": "Strada Regionale",
	"circonv": "Circonvallazione",
}

var (
	spaces = regexp.MustCompile(`\s+`)
	// A house number: 12, 12A, 12/A, 12 bis, 12-14, or snc (senza numero civico).
	numberRe = regexp.MustCompile(`(?i)^(?:n\.?\s*|nr\.?\s*|civ\.?\s*)?(\d{1,4}(?:\s*[/-]\s*\d{1,4})?(?:\s*/?\s*[a-z]{1,1}\b|\s+bis\b|\s+ter\b)?)$`)
	sncRe    = regexp.MustCompile(`(?i)(?:^|[\s,])s\.?\s?n\.?\s?c\.?$`)
	// A trailing house number after the street name.
	trailingNumberRe = regexp.MustCompile(`(?i)^(.*?\D)[\s,]+(?:n\.?\s*|nr\.?\s*|civ\.?\s*)?(\d{1,4}(?:\s*[/-]\s*\d{1,4})?(?:\s*/?\s*[a-z]\b|\s+bis\b|\s+ter\b)?)$`)
	// Road refs and kilometre points are not street names to complete.
	refRe      = regexp.MustCompile(`(?i)^(?:s\.?\s?[spr]\.?|a|e|ss|sp|sr|sc)\s?\d+[a-z]?\b|\bkm\b`)
	innerDUGRe = regexp.MustCompile(`(?i)[\s,](via|viale|piazza|piazzale|corso|largo|strada|località)\s+\S`)
	refCommaRe = regexp.MustCompile(`(?i)^((?:s\.?\s?[spr]\.?|ss|sp|sr))\s*,\s*(\d+)`)
	parenRe    = regexp.MustCompile(`\([^)]*\)?`)
	kmRe       = regexp.MustCompile(`(?i)\bkm\b`)
	yearRe     = regexp.MustCompile(`^(1[89]|20)\d\d$`)
	empty      = map[string]bool{"": true, "undefined": true, "null": true, "none": true, "n/a": true, "nd": true, "-": true}
)

// Address is a PUN address split into parts.
type Address struct {
	Street      string // as written, cleaned (may lack its DUG)
	HouseNumber string
	HasDUG      bool
}

// Parse splits a PUN address into street and house number.
func Parse(raw string) Address {
	s := strings.TrimSpace(spaces.ReplaceAllString(strings.NewReplacer("’", "'", "‘", "'", "`", "'", "´", "'").Replace(raw), " "))
	if empty[strings.ToLower(s)] {
		return Address{}
	}
	// "TASSULLO - Via dei Glavasi 12": a place before the street.
	// "Via Acquedotto - Parcheggio Piramidi", "Via Parrocchia - Pfarrgasse": the street first.
	if parts := strings.Split(s, " - "); len(parts) > 1 {
		pick := 0
		if !hasDUG(parts[0]) {
			for i, p := range parts[1:] {
				if hasDUG(p) {
					pick = i + 1
					break
				}
			}
		}
		s = strings.TrimSpace(parts[pick])
		// "Via Roma - 12"
		if pick == 0 && len(parts) == 2 && numberRe.MatchString(strings.TrimSpace(parts[1])) {
			s += " " + strings.TrimSpace(parts[1])
		}
	}
	s = strings.TrimSpace(strings.Split(s, "|")[0])
	// "Isernia Via Roma", "Parking Via Belgio", "7 Via Sacco e Vanzetti": the street after something else.
	if !hasDUG(s) {
		if m := innerDUGRe.FindStringIndex(s); m != nil && m[0] > 0 {
			s = s[m[0]+1:]
		}
	}
	s = strings.TrimSpace(spaces.ReplaceAllString(parenRe.ReplaceAllString(s, " "), " ")) // "Del Vespro (San Leone)"
	// "Via Roma, 12, 28100", "San Nicolò, Rottofreno": the street is the first
	// part, a number in the second part is the house number.
	a := Address{}
	s = refCommaRe.ReplaceAllString(s, "$1 $2") // "SP,30" is SP 30
	if parts := strings.Split(s, ","); len(parts) > 1 && !kmRe.MatchString(s) {
		s = strings.TrimSpace(parts[0])
		if _, _, ok := splitNumber(s); !ok {
			if p := strings.TrimSpace(parts[1]); numberRe.MatchString(p) {
				a.HouseNumber = numberRe.FindStringSubmatch(p)[1]
			}
		}
	}
	if m := sncRe.FindStringIndex(s); m != nil {
		s = strings.TrimSpace(s[:m[0]])
	}
	if m := sncRe.FindStringIndex(s); m != nil { // "Snc SNC"
		s = strings.TrimSpace(s[:m[0]])
	}
	if a.HouseNumber == "" {
		if street, n, ok := splitNumber(s); ok {
			s, a.HouseNumber = street, n
		}
	}
	s = strings.Trim(s, " ,;.-")
	a.HouseNumber = strings.ToUpper(strings.ReplaceAll(spaces.ReplaceAllString(a.HouseNumber, ""), "BIS", " bis"))
	if numberRe.MatchString(s) || s == "" { // only a number
		return Address{}
	}
	a.Street = expandDUG(s)
	a.HasDUG = hasDUG(a.Street)
	return a
}

// splitNumber splits a trailing house number from a street name. Not the
// number of a road ("Strada Provinciale 4", "SP 4"), nor a year in a name
// without DUG ("Martiri 1944").
func splitNumber(s string) (string, string, bool) {
	m := trailingNumberRe.FindStringSubmatch(s)
	if m == nil || refRe.MatchString(s) {
		return "", "", false
	}
	dug, core := splitDUG(key(expandDUG(strings.Trim(m[1], " ,"))))
	if core == "" || (dug == "" && yearRe.MatchString(m[2])) {
		return "", "", false
	}
	return strings.TrimSpace(m[1]), m[2], true
}

// expandDUG writes an abbreviated DUG in full: "V. Roma" → "Via Roma",
// "P.zza Garibaldi" → "Piazza Garibaldi".
func expandDUG(s string) string {
	words := strings.Fields(s)
	for n := min(2, len(words)-1); n >= 1; n-- {
		head := strings.Join(words[:n], " ")
		// An abbreviation has a dot or is short: "Str. Roma", "V.le Europa", "Loc Prato".
		if !strings.ContainsAny(head, ".'") && len([]rune(head)) > 4 {
			continue
		}
		k := rawKey(head)
		if full, ok := abbreviations[k]; ok && (strings.Contains(head, ".") || len(k) >= 2) {
			rest := strings.Join(words[n:], " ")
			if strings.EqualFold(full, head) {
				return s
			}
			return full + " " + rest
		}
	}
	// "V.Roma", "P.zza Garibaldi" without space after the dot
	if i := strings.LastIndex(words[0], "."); i > 0 && i < len(words[0])-1 {
		if full, ok := abbreviations[rawKey(words[0][:i+1])]; ok {
			return full + " " + strings.Join(append([]string{words[0][i+1:]}, words[1:]...), " ")
		}
	}
	return s
}

// hasDUG reports whether a street name starts with a DUG (or is a German name ending with one).
func hasDUG(s string) bool {
	k := " " + key(s) + " "
	for _, d := range dugs {
		if strings.HasPrefix(k, " "+key(d)+" ") {
			return true
		}
	}
	if refRe.MatchString(strings.TrimSpace(s)) {
		return true // road refs: SP4, SS7, A1
	}
	words := strings.Fields(strings.ToLower(s))
	if len(words) > 0 {
		first := words[0]
		for _, suf := range germanSuffixes {
			if strings.HasSuffix(first, suf) && len(first) > len(suf)+2 {
				return true
			}
		}
	}
	return false
}

// HasDUG reports whether a street name starts with a DUG.
func HasDUG(s string) bool { return hasDUG(s) }

var stripMarks = transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)

// key folds a name for comparison: lower case, no accents or punctuation,
// "S."/"San"/"Santo"/"Santa"/"Sant'" as "s", numbers as digits.
func key(s string) string { return fold(s, true) }

// rawKey is key without numbers: "V." stays "v", not 5.
func rawKey(s string) string { return fold(s, false) }

func fold(s string, nums bool) string {
	s, _, _ = transform.String(stripMarks, strings.ToLower(s))
	s = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return ' '
	}, s)
	words := strings.Fields(s)
	for i, w := range words {
		switch w {
		case "san", "santo", "santa", "sant", "santi":
			words[i] = "s"
		default:
			if n, ok := numbers[w]; ok && nums {
				words[i] = n
			}
		}
	}
	return strings.Join(words, " ")
}

// numbers maps the numbers of street names written in words or Roman
// numerals to digits: "XXV Aprile", "25 Aprile" and "Venticinque Aprile" are
// one name, so are "I Maggio" and "Primo Maggio", "Giovanni XXIII" and
// "Giovanni Ventitreesimo".
var numbers = func() map[string]string {
	m := map[string]string{}
	units := []string{"", "uno", "due", "tre", "quattro", "cinque", "sei", "sette", "otto", "nove", "dieci",
		"undici", "dodici", "tredici", "quattordici", "quindici", "sedici", "diciassette", "diciotto", "diciannove"}
	ordinals := []string{"", "primo", "secondo", "terzo", "quarto", "quinto", "sesto", "settimo", "ottavo", "nono", "decimo"}
	roman := func(n int) string {
		var b strings.Builder
		for _, r := range []struct {
			v int
			s string
		}{{40, "xl"}, {10, "x"}, {9, "ix"}, {5, "v"}, {4, "iv"}, {1, "i"}} {
			for n >= r.v {
				b.WriteString(r.s)
				n -= r.v
			}
		}
		return b.String()
	}
	for n := 1; n <= 39; n++ {
		var word string
		switch {
		case n < 20:
			word = units[n]
		default:
			tens := map[int]string{2: "venti", 3: "trenta"}[n/10]
			u := units[n%10]
			if u == "uno" || u == "otto" { // ventuno, ventotto
				tens = tens[:len(tens)-1]
			}
			word = tens + u
		}
		d := strconv.Itoa(n)
		m[word] = d
		m[roman(n)] = d
		if n <= 10 {
			m[ordinals[n]] = d
		} else if strings.HasSuffix(word, "tre") || strings.HasSuffix(word, "sei") {
			m[word+"esimo"] = d // ventitreesimo
		} else {
			m[word[:len(word)-1]+"esimo"] = d // undicesimo
		}
	}
	m["primo"] = "1"
	m["d"] = "d" // not 500: "Piazza d'Armi"
	return m
}()

// splitDUG returns the DUG words of a key and the rest ("via roma" → "via", "roma").
func splitDUG(k string) (string, string) {
	pad := " " + k + " "
	for _, d := range dugs {
		dk := key(d)
		if strings.HasPrefix(pad, " "+dk+" ") {
			return dk, strings.TrimSpace(k[len(dk):])
		}
	}
	return "", k
}

// Candidate is the name of an OSM street near the station.
type Candidate struct {
	Name     string  `json:"name"`
	Distance float64 `json:"d"`
}

// Resolve gives the street name to use for an address, given the names of
// the OSM streets nearby, and how it was found: "osm" (same name as an OSM
// street, OSM spelling), "dug" (DUG added from an OSM street), "pun" (the PUN
// name unchanged).
func Resolve(a Address, near []Candidate) (string, string) {
	if a.Street == "" {
		return "", ""
	}
	pk := key(a.Street)
	// 1. The same name: use OSM's spelling (nearest first), unless OSM's is
	// in lower case.
	for _, c := range near {
		if sameName(c.Name, func(p string) bool { return key(p) == pk }) {
			if !properCase(c.Name) {
				break
			}
			return c.Name, "osm"
		}
	}
	if a.HasDUG {
		return a.Street, "pun"
	}
	// 2. The PUN name without DUG equals an OSM name without its DUG.
	if c, ok := pick(near, false, func(core, _ string) bool { return core == pk }); ok {
		return c.Name, "dug"
	}
	// 3. The PUN name is the end of the OSM name ("Garibaldi" for "Via Giuseppe
	// Garibaldi"), or the OSM name uses initials ("A. Volta" for "Alessandro Volta").
	rk := rawKey(a.Street)
	if c, ok := pick(near, true, func(core, raw string) bool {
		return suffixMatch(pk, core) || suffixMatch(rk, raw)
	}); ok {
		return c.Name, "dug"
	}
	// 4. The PUN name is the start of the OSM name ("Dante" for "Via Dante Alighieri").
	if c, ok := pick(near, true, func(core, _ string) bool { return strings.HasPrefix(core+" ", pk+" ") && len(pk) > 3 }); ok {
		return c.Name, "dug"
	}
	// 5. A typo on either side ("Caduti di Nassiriyah", "Via Caduti di Nassiriya").
	if c, ok := pick(near, true, func(core, _ string) bool { return similar(pk, core) }); ok {
		return c.Name, "dug"
	}
	return a.Street, "pun"
}

// mainRoads are the DUG (as keys) of roads named after the places they join.
var mainRoads = map[string]bool{
	"strada statale": true, "strada provinciale": true, "strada regionale": true, "statale": true,
	"provinciale": true, "regionale": true, "autostrada": true, "raccordo": true, "tangenziale": true,
	"superstrada": true, "svincolo": true, "circonvallazione": true, "circumvallazione": true,
}

// sameName applies match to an OSM name, and to each part of a bilingual
// one ("Am Graben - Al Fossato").
func sameName(name string, match func(part string) bool) bool {
	if match(name) {
		return true
	}
	if parts := strings.Split(name, " - "); len(parts) > 1 {
		for _, p := range parts {
			if match(p) {
				return true
			}
		}
	}
	return false
}

// properCase reports whether a name starts with a capital letter.
func properCase(s string) bool {
	for _, r := range s {
		return unicode.IsUpper(r) || unicode.IsDigit(r)
	}
	return false
}

// similar allows one typo in a name of 6 to 11 letters, two from 12, but no
// difference in numbers ("Vittorio Emanuele III" is not "Vittorio Emanuele II").
func similar(a, b string) bool {
	if digits(a) != digits(b) {
		return false
	}
	n := min(len([]rune(a)), len([]rune(b)))
	switch {
	case n < 6:
		return false
	case n < 12:
		return levenshtein(a, b) <= 1
	default:
		return levenshtein(a, b) <= 2
	}
}

func digits(s string) string {
	var out []string
	for _, w := range strings.Fields(s) {
		if w[0] >= '0' && w[0] <= '9' {
			out = append(out, w)
		}
	}
	return strings.Join(out, " ")
}

func levenshtein(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	cur := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(br)]
}

// pick returns the nearest candidate with a DUG whose rest matches, if it is
// the only name matching or clearly nearer than the others (half the distance).
// Loose matches (partial or with a typo) skip the main roads, whose names
// hold place names: "Strada Provinciale di Vallo di Nera" is not "Vallo di Nera".
// match gets the name without DUG as a key, and as a key without numbers.
func pick(near []Candidate, loose bool, match func(core, raw string) bool) (Candidate, bool) {
	var found []Candidate
	names := map[string]bool{}
	for _, c := range near {
		ok := sameName(c.Name, func(p string) bool {
			dug, core := splitDUG(key(p))
			if dug == "" || core == "" || (loose && mainRoads[dug]) {
				return false
			}
			_, raw := splitDUG(rawKey(p))
			return match(core, raw)
		})
		if !ok || names[c.Name] || !properCase(c.Name) {
			continue
		}
		names[c.Name] = true
		found = append(found, c)
	}
	switch {
	case len(found) == 0:
		return Candidate{}, false
	case len(found) == 1:
		return found[0], true
	}
	// near is sorted by distance, so found too.
	if found[0].Distance <= 0.5*found[1].Distance {
		return found[0], true
	}
	return Candidate{}, false
}

// suffixMatch reports whether the words of a are the last words of b, a
// one-letter word of either side matching a word with that initial. a must
// keep at least one word that is not an initial, and b may have more words
// in front (first names, titles).
func suffixMatch(a, b string) bool {
	aw, bw := strings.Fields(a), strings.Fields(b)
	if len(aw) == 0 || len(aw) > len(bw) {
		return false
	}
	full := false
	off := len(bw) - len(aw)
	for i, w := range aw {
		v := bw[off+i]
		switch {
		case w == v:
			if len([]rune(w)) > 2 {
				full = true
			}
		case len([]rune(w)) == 1 && strings.HasPrefix(v, w), len([]rune(v)) == 1 && strings.HasPrefix(w, v):
		default:
			return false
		}
	}
	return full
}

// Tags gives the address tags for a PUN address: addr:street and
// addr:housenumber (when there is one).
func Tags(raw string, near []Candidate) map[string]string {
	a := Parse(raw)
	name, _ := Resolve(a, near)
	out := map[string]string{}
	if name != "" {
		out["addr:street"] = name
		if a.HouseNumber != "" {
			out["addr:housenumber"] = a.HouseNumber
		}
	}
	return out
}
