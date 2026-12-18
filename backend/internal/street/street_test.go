package street

import "testing"

func TestParse(t *testing.T) {
	for _, c := range []struct {
		raw, street, number string
		dug                 bool
	}{
		{"Via Roma, 12", "Via Roma", "12", true},
		{"VIA ROMA 12/A", "VIA ROMA", "12/A", true},
		{"Via Tortona  37", "Via Tortona", "37", true},
		{"Giuseppe Garibaldi", "Giuseppe Garibaldi", "", false},
		{"TASSULLO - Via dei Glavasi 12", "Via dei Glavasi", "12", true},
		{"Via Acquedotto - Parcheggio Piramidi", "Via Acquedotto", "", true},
		{"VIA GIUSEPPE PASSALACQUA,7, 28100", "VIA GIUSEPPE PASSALACQUA", "7", true},
		{"Via Dante, 35010 Santa Giustina In Colle", "Via Dante", "", true},
		{"Via Volo Folaghe Snc SNC", "Via Volo Folaghe", "", true},
		{"San Nicolò, Rottofreno", "San Nicolò", "", false},
		{"Martiri 1944", "Martiri 1944", "", false},
		{"Strada Provinciale 4", "Strada Provinciale 4", "", true},
		{"SP 137 Km 0,070 SNC", "Strada Provinciale 137 Km 0,070", "", true},
		{"V.le Europa 3", "Viale Europa", "3", true},
		{"P.zza Garibaldi", "Piazza Garibaldi", "", true},
		{"Str. per Leno 2D", "Strada per Leno", "2D", true},
		{"Loc Prato 5", "Località Prato", "5", true},
		{"Isernia Via Roma", "Via Roma", "", true},
		{"Del Vespro (San Leone)", "Del Vespro", "", false},
		{"Romstraße 5", "Romstraße", "5", true},
		{"SP,30, 14050", "Strada Provinciale 30", "", true},
		{"Strada Statale 1, 11", "Strada Statale 1", "11", true},
		{"undefined", "", "", false},
		{"12", "", "", false},
	} {
		a := Parse(c.raw)
		if a.Street != c.street || a.HouseNumber != c.number || a.HasDUG != c.dug {
			t.Errorf("Parse(%q) = %+v, want %q %q %v", c.raw, a, c.street, c.number, c.dug)
		}
	}
}

func TestResolve(t *testing.T) {
	near := func(names ...string) []Candidate {
		var out []Candidate
		for i, n := range names {
			out = append(out, Candidate{Name: n, Distance: float64(10 * (i + 1))})
		}
		return out
	}
	for _, c := range []struct {
		raw  string
		near []Candidate
		want string
		how  string
	}{
		// DUG added
		{"Giuseppe Garibaldi", near("Via Roma", "Via Giuseppe Garibaldi"), "Via Giuseppe Garibaldi", "dug"},
		{"GIUSEPPE GARIBALDI 4", near("Via Giuseppe Garibaldi"), "Via Giuseppe Garibaldi", "dug"},
		{"Della Stazione", near("Piazza della Stazione"), "Piazza della Stazione", "dug"},
		{"S. Maria", near("Via Santa Maria"), "Via Santa Maria", "dug"},
		{"Marconi", near("Viale Guglielmo Marconi"), "Viale Guglielmo Marconi", "dug"},
		{"A. Volta", near("Via Alessandro Volta"), "Via Alessandro Volta", "dug"},
		{"Dante", near("Via Dante Alighieri"), "Via Dante Alighieri", "dug"},
		{"I Maggio", near("Via Primo Maggio"), "Via Primo Maggio", "dug"},
		{"XXV Aprile", near("Via Venticinque Aprile"), "Via Venticinque Aprile", "dug"},
		{"Papa Giovanni XXIII", near("Via Papa Giovanni Ventitreesimo"), "Via Papa Giovanni Ventitreesimo", "dug"},
		{"Caduti Di Nassiriyah", near("Via Caduti di Nassiriya"), "Via Caduti di Nassiriya", "dug"},
		{"Al Fossato - Am Graben", near("Am Graben - Al Fossato"), "Am Graben - Al Fossato", "osm"},
		{"I. Nievo", near("Via Ippolito Nievo"), "Via Ippolito Nievo", "dug"},
		// The nearest when clearly nearer, nothing when two are as close.
		{"Roma", []Candidate{{"Piazza Roma", 10}, {"Via Roma", 40}}, "Piazza Roma", "dug"},
		{"Roma", []Candidate{{"Piazza Roma", 10}, {"Via Roma", 15}}, "Roma", "pun"},
		// No match, or a match that must not be used.
		{"Pietro Bassi", near("Piazza Bassi"), "Pietro Bassi", "pun"},
		{"Vallo di Nera", near("Strada Provinciale di Vallo di Nera"), "Vallo di Nera", "pun"},
		{"Vittorio Emanuele III", near("Corso Vittorio Emanuele II"), "Vittorio Emanuele III", "pun"},
		{"Delle Industrie", near("via delle industrie"), "Delle Industrie", "pun"},
		// OSM spelling for the same name.
		{"VIA ROMA, 16", near("Via Roma"), "Via Roma", "osm"},
		{"Via S. Giorgio", near("Via San Giorgio"), "Via San Giorgio", "osm"},
		{"Via Vilpiano 27", near("Vilpianerstraße - Via Vilpiano"), "Vilpianerstraße - Via Vilpiano", "osm"},
		{"Via Roma", near("Via Milano"), "Via Roma", "pun"},
		{"", near("Via Roma"), "", ""},
	} {
		got, how := Resolve(Parse(c.raw), c.near)
		if got != c.want || how != c.how {
			t.Errorf("Resolve(%q) = %q %q, want %q %q", c.raw, got, how, c.want, c.how)
		}
	}
}

func TestApply(t *testing.T) {
	tags := map[string]any{"addr:street_address": "Garibaldi, 3", "addr:street": "old", "addr:housenumber": "9"}
	Apply(tags, []Candidate{{"Via Giuseppe Garibaldi", 20}})
	if tags["addr:street"] != "Via Giuseppe Garibaldi" || tags["addr:housenumber"] != "3" || tags["addr:street_address"] != "Garibaldi, 3" {
		t.Fatal(tags)
	}
	tags = map[string]any{"addr:street_address": "Garibaldi"}
	Apply(tags, nil)
	if tags["addr:street"] != "Garibaldi" || tags["addr:housenumber"] != nil {
		t.Fatal(tags)
	}
	// All The Places gives addr:street without addr:street_address.
	tags = map[string]any{"addr:street": "Garibaldi", "addr:housenumber": "3"}
	Apply(tags, []Candidate{{"Via Giuseppe Garibaldi", 20}})
	if tags["addr:street"] != "Via Giuseppe Garibaldi" || tags["addr:housenumber"] != "3" {
		t.Fatal(tags)
	}
}
