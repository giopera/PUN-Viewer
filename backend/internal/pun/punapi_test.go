package pun

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/giopera/pun-viewer/backend/internal/pyval"
)

func TestGroup(t *testing.T) {
	loc := `{"_id": "L1", "address": "Via Trento, 9", "city": "Solagna", "coordinates": {"latitude": 45.8, "longitude": 11.7},
		"opening_times": {"twentyfourseven": true}}`
	ev := func(n string) string {
		return `{"evse_id": "IT*PLN*EE000470*` + n + `", "locationId": "L1", "location": ` + loc + `, "businessName": "BEC",
			"capabilities": ["RFID_READER"], "connectors": [{"standard": "IEC_62196_T2", "max_electric_power": 22144}]}`
	}
	var evses []map[string]any
	if err := pyval.Decode([]byte(`[`+ev("2")+`, {"evse_id": "X", "locationId": "L2", "location": {"_id": "L2"}, "connectors": []}, `+ev("1")+`]`), &evses); err != nil {
		t.Fatal(err)
	}
	rows := Group(evses)
	if len(rows) != 1 {
		t.Fatalf("rows %d", len(rows))
	}
	tags := rows[0].Tags
	want := map[string]string{"capacity": "2", "socket:type2": "2", "socket:type2:output": "22.1 kW",
		"ref:EU:EVSE": "IT*PLN*EE000470", "opening_hours": "24/7", "authentication:nfc": "yes",
		"charging_station:output": "22.1 kW", "operator": "BEC", "addr:city": "Solagna"}
	for k, v := range want {
		if tags[k] != v {
			b, _ := json.Marshal(tags)
			t.Fatalf("%s = %v, want %s (%s)", k, tags[k], v, b)
		}
	}
	if _, ok := tags["ref"]; ok || rows[0].Ref != "L1" {
		t.Error("the location id is the row key, not a ref tag")
	}
	if rows[0].Lon != 11.7 || rows[0].Lat != 45.8 {
		t.Error("coords")
	}
}

// The expected signature was computed by the earlier Python implementation.
func TestSignedHeaders(t *testing.T) {
	h, err := signedHeaders("https://api.example.com/v1/x", []byte(`{"a":1}`),
		&credentials{AccessKeyID: "AKID", SecretKey: "SECRET", SessionToken: "TOKEN"},
		time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	want := "AWS4-HMAC-SHA256 Credential=AKID/20261218/eu-south-1/execute-api/aws4_request, " +
		"SignedHeaders=content-type;host;x-amz-date;x-amz-security-token, " +
		"Signature=2aa59335d98b250ee1a39e697883e9aea4917981ca2b5d724504de7d1c4447cf"
	if got := h["Authorization"]; got != want {
		t.Fatal(got)
	}
}
