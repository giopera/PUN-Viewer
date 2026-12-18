package conflate

import "testing"

func fp(f float64) *float64 { return &f }

func eqf(p *float64, want float64) bool { return p != nil && *p == want }

func TestOperatorAliases(t *testing.T) {
	cases := map[string]string{
		"ENEL X WAY ITALIA SRL":      "enelx",
		"Enel X Way":                 "enelx",
		"BEC":                        "becharge",
		"Be Charge":                  "becharge",
		"A2A E.MOBILITY S.R.L.":      "a2a",
		"Repower Vendita Italia SpA": "repower",
		"Neogy":                      "alperia", // listed twice: the later entry wins, as in Python
	}
	for in, want := range cases {
		if got := CanonOperator(in); got != want {
			t.Errorf("CanonOperator(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOperatorSimilarity(t *testing.T) {
	if !eqf(OperatorSimilarity(Tags{"operator": "ENEL X WAY ITALIA SRL"}, Tags{"operator": "Enel X"}), 1) {
		t.Error("enel")
	}
	if !eqf(OperatorSimilarity(Tags{"operator": "EWIVA SRL"}, Tags{"network": "Ewiva"}), 1) {
		t.Error("ewiva network")
	}
	if !eqf(OperatorSimilarity(Tags{"operator": "EWIVA SRL"}, Tags{"operator": "Tesla"}), 0) {
		t.Error("tesla")
	}
	if OperatorSimilarity(Tags{"operator": "EWIVA SRL"}, Tags{}) != nil {
		t.Error("empty")
	}
}

func TestSockets(t *testing.T) {
	pun := Tags{"socket:type2": "2", "socket:type2:output": "22 kW"}
	if !eqf(SocketOverlap(pun, Tags{"socket:type2": "2"}), 1) || !eqf(SocketOverlap(pun, Tags{"socket:chademo": "1"}), 0) ||
		!eqf(SocketOverlap(pun, Tags{"socket:type2_cable": "1"}), 1) || SocketOverlap(pun, Tags{}) != nil {
		t.Error("socket overlap")
	}
}

func TestTagCheckStates(t *testing.T) {
	st, diff := TagCheck(Tags{"operator": "ENEL X WAY ITALIA SRL", "charging_station:output": "22 kW", "capacity": "2"},
		Tags{"operator": "Enel X", "charging_station:output": "22kW", "capacity": "4"})
	if st != "ok" || diff["capacity"][2] != "fewer" {
		t.Errorf("got %s %v", st, diff)
	}
	if st, _ := TagCheck(Tags{"capacity": "4"}, Tags{"capacity": "2"}); st != "conflict" {
		t.Error("capacity conflict")
	}
	st, diff = TagCheck(Tags{"operator": "EWIVA SRL", "socket:type2": "2"}, Tags{"operator": "Tesla"})
	if st != "conflict" || diff["operator"][2] != "conflict" {
		t.Error("operator conflict")
	}
	if st, _ := TagCheck(Tags{"socket:type2": "2"}, Tags{}); st != "missing" {
		t.Error("missing")
	}
	if v := CompareValue("opening_hours", "24/7", "Mo-Su 00:00-24:00"); v != "equiv" {
		t.Error("hours", v)
	}
	if v := CompareValue("socket:type2:output", "22144", "22 kW"); v != "equiv" {
		t.Error("watts", v)
	}
}

func c(dist float64, op, sock *float64, ref bool) Cand {
	return Cand{PUN: "p", OSM: OSMKey{"n", 1}, Dist: dist, Op: op, Sock: sock, Ref: ref}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		c    Cand
		want string
	}{
		{c(10, nil, nil, true), "ref"},
		{c(10, fp(1), nil, false), "near"},
		{c(10, fp(0), nil, false), "near"},
		{c(120, fp(1), fp(1), false), "probable"},
		{c(120, nil, nil, false), ""},
		{c(120, fp(0), nil, false), ""},
		{c(120, nil, fp(0.5), false), "probable"},
	}
	for i, tc := range cases {
		if got := Classify(tc.c, 50); got != tc.want {
			t.Errorf("case %d: %q, want %q", i, got, tc.want)
		}
	}
}

func TestEVSE(t *testing.T) {
	pun := "IT*PLN*EE005658*1;IT*PLN*EE005658*2"
	a, b := EVSECores(pun), EVSECores("IT-BEC-EE005658")
	if !setEqual(a, b) || !a["E005658"] || len(a) != 1 {
		t.Errorf("cores %v %v", a, b)
	}
	if !setEqual(EVSECores("IT*ENX*E18XP22T5HK1AG00066*1"), EVSECores("18XP22T5HK1AG00066")) {
		t.Error("enx core")
	}
	if CompareValue(EVSEKey, pun, "IT*PLN*EE005658*2;IT*PLN*EE005658*1") != "equiv" ||
		CompareValue(EVSEKey, pun, "IT-BEC-EE005658") != "equiv" ||
		CompareValue(EVSEKey, pun, "IT*PLN*EE000470*1") != "conflict" {
		t.Error("evse compare")
	}
}

func TestCombineTags(t *testing.T) {
	out := CombineTags([]Tags{
		{"capacity": "2", "socket:type2": "2", "charging_station:output": "22 kW", EVSEKey: "B;A", "operator": "X"},
		{"capacity": "1", "socket:type2": "1", "charging_station:output": "50000 W", EVSEKey: "C", "name": "n"},
	})
	if out["capacity"] != "3" || out["socket:type2"] != "3" || out["charging_station:output"] != "50 kW" ||
		out[EVSEKey] != "A;B;C" || out["operator"] != "X" || out["name"] != "n" {
		t.Errorf("%v", out)
	}
}

func TestScore(t *testing.T) {
	if s := ScorePair(25, fp(1), nil, false, "station", 150); s != 0.825 {
		t.Error(s)
	}
	if s := ScorePair(25, nil, nil, false, "charge_point", 150); s != 0.6 {
		t.Error(s)
	}
}

func TestNormalizeEVSE(t *testing.T) {
	cases := map[string]string{
		"IT*PLN*EE000470*1;IT*PLN*EE000470*2":   "IT*PLN*EE000470",
		"IT*PLN*EE000470*2; IT*PLN*EE000471*1;": "IT*PLN*EE000470;IT*PLN*EE000471",
		"IT-BEC-EE005658":                       "IT-BEC-EE005658",
		"IT*ELE*EIT*ZEI*EITETPE3000483*12":      "IT*ELE*EIT*ZEI*EITETPE3000483",
	}
	for in, want := range cases {
		if got := NormalizeEVSE(in); got != want {
			t.Errorf("NormalizeEVSE(%q) = %q, want %q", in, got, want)
		}
	}
	got := NormalizePUNTags(Tags{"ref": "L1", EVSEKey: "IT*PLN*EE000470*2;IT*PLN*EE000470*1", "capacity": "2"})
	if _, ok := got["ref"]; ok || got[EVSEKey] != "IT*PLN*EE000470" || got["capacity"] != "2" {
		t.Error(got)
	}
}

// Ids without a separate operator code used to reduce to their *N suffix,
// so any two of them matched on a bare "1".
func TestEVSECoresNoOperatorCode(t *testing.T) {
	a, b := EVSECores("IT*REVETACR2243621S1147*1"), EVSECores("IT*REVETACR2243621S1138*1")
	if intersects(a, b) || !a["REVETACR2243621S1147"] {
		t.Errorf("%v %v", a, b)
	}
	if len(EVSECores("RS202125S018*1")) != 1 || intersects(EVSECores("RS202125S018*1"), EVSECores("RS202125S019*1")) {
		t.Error("RS ids")
	}
	if !EVSECores("IT*ATE*E000709*1")["000709"] {
		t.Error("numeric station ids still match")
	}
	if len(EVSECores("1;*2")) != 0 {
		t.Error("bare numbers must not match")
	}
	if CompareValue(EVSEKey, "IT*REVETACR2243621S1147", "IT*REVETACR2243621S1138*1") != "conflict" {
		t.Error("different stations")
	}
	if CompareValue(EVSEKey, "IT*PLN*EE000470", "IT*PLN*EE000470*1;IT*PLN*EE000470*2") != "equiv" {
		t.Error("station id vs EVSE ids")
	}
	if v := CompareValue(EVSEKey, "IT*PLN*EE001559;IT*PLN*EE001587", "IT-BEC-EE001559"); v != "partial" {
		t.Error("OSM lists only one of two stations:", v)
	}
	if v := CompareValue(EVSEKey, "IT*PLN*EE001559", "IT-BEC-EE001559"); v != "equiv" {
		t.Error("old operator code, same station:", v)
	}
	if st, _ := TagCheck(Tags{EVSEKey: "IT*PLN*EE001559;IT*PLN*EE001587"}, Tags{EVSEKey: "IT-BEC-EE001559"}); st != "missing" {
		t.Error("partial counts as missing", st)
	}
}

func TestCountedCapacity(t *testing.T) {
	pun, osm := Tags{"capacity": "2"}, Tags{"capacity": "4"}
	if st, d := TagCheckCounted(pun, osm, false); st != "ok" || d["capacity"][2] != "fewer" {
		t.Error("uncounted PUN capacity lower than OSM is only fewer", st, d)
	}
	if st, d := TagCheckCounted(pun, osm, true); st != "conflict" || d["capacity"][2] != "conflict" {
		t.Error("counted PUN capacity must match OSM", st, d)
	}
	if st, _ := TagCheckCounted(pun, Tags{"capacity": "2"}, true); st != "ok" {
		t.Error("same capacity")
	}
}
