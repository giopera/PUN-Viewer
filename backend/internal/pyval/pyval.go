// Package pyval handles loosely typed JSON values (tags read from PUN, All The
// Places and OSM) the way the original Python code did: numbers keep their
// literal text and are turned into strings like Python's str().
package pyval

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"time"
)

// Decode parses JSON keeping numbers as json.Number.
func Decode(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(v)
}

// Tags is a tag dictionary as stored in jsonb.
type Tags = map[string]any

// DecodeTags parses a jsonb tag object; NULL gives nil.
func DecodeTags(data []byte) (Tags, error) {
	if data == nil {
		return nil, nil
	}
	var t Tags
	if err := Decode(data, &t); err != nil {
		return nil, err
	}
	return t, nil
}

// Str converts a JSON value to text like Python's str().
func Str(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		return FormatFloat(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

// Empty reports whether a value is None or "" (Python: v in (None, "")).
func Empty(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && s == ""
}

// Truthy is Python's bool(v) for JSON values.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// Float converts a JSON number or numeric string to float64.
func Float(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// FormatFloat writes a float like Python's repr for ordinary values
// ("22.0" is written "22.0" by Python; callers that want "22" format
// integers themselves).
func FormatFloat(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e16 {
		return strconv.FormatFloat(f, 'f', 1, 64)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// Round rounds to n decimals like Python's round(x, n).
func Round(f float64, n int) float64 {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(f, 'f', n, 64), 64)
	return r
}

// Num formats a number as an integer when it is whole, as the Python code did
// with `int(x) if x.is_integer() else x`.
func Num(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// IsoNow is the current UTC time in the ISO 8601 form the Python version stored.
func IsoNow() string { return Iso(time.Now()) }

// Iso formats a time as Python's datetime.isoformat() in UTC.
func Iso(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond()/1000 == 0 {
		return t.Format("2006-01-02T15:04:05+00:00")
	}
	return t.Format("2006-01-02T15:04:05.000000+00:00")
}

// ParseIso parses timestamps written by Iso or by Python's isoformat().
func ParseIso(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, s)
}

// Epoch returns the current time as float seconds (Python's time.time()).
func Epoch() float64 { return float64(time.Now().UnixNano()) / 1e9 }
