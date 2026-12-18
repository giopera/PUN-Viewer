package pun

// Read the PUN (Piattaforma Unica Nazionale) public API directly.
//
// Same API and tag mapping as the All The Places spider
// piattaforma_unica_nazionale_it, with two corrections:
//
//   - charging points (EVSEs) are grouped into locations across the whole
//     dataset. The spider groups per request batch of 100 and All The Places
//     then drops repeated refs, so most locations lose charging points;
//   - capacity is the number of charging points (the OSM meaning), counted
//     from their EVSE ids, not the number of sockets; ref:EU:EVSE holds the
//     station ids (the EVSE ids without their *1, *2... suffix).
//
// The API is the one the public PUN map uses: anonymous AWS Cognito
// credentials, SigV4-signed requests.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/giopera/pun-viewer/backend/internal/config"
	"github.com/giopera/pun-viewer/backend/internal/conflate"
	"github.com/giopera/pun-viewer/backend/internal/netx"
	"github.com/giopera/pun-viewer/backend/internal/pyval"
)

const (
	cognitoURL     = "https://cognito-identity.eu-south-1.amazonaws.com/"
	identityPoolID = "eu-south-1:e3b2ab05-2046-43dd-8ed0-c0f14c69d507"
	region         = "eu-south-1"
	pageSize       = 1000
	batchSize      = 100
)

var socketMap = map[string]string{
	"IEC_62196_T2":       "type2",
	"IEC_62196_T2_COMBO": "type2_combo",
	"CHADEMO":            "chademo",
	"IEC_62196_T3A":      "type3a",
	"IEC_62196_T3C":      "type3c",
	"DOMESTIC_F":         "schuko",
	"SCHUKO":             "schuko",
	"IEC_60884":          "schuko",
	"DOMESTIC_L":         "type_l",
	"TESLA":              "type2_combo",
}

type credentials struct {
	AccessKeyID  string `json:"AccessKeyId"`
	SecretKey    string `json:"SecretKey"`
	SessionToken string `json:"SessionToken"`
}

func hmacSHA256(key []byte, msg string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(msg))
	return h.Sum(nil)
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// signedHeaders computes AWS SigV4 headers for a JSON POST to API Gateway.
func signedHeaders(rawURL string, body []byte, c *credentials, now time.Time) (map[string]string, error) {
	p, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	now = now.UTC()
	amz, day := now.Format("20060102T150405Z"), now.Format("20060102")
	path := p.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonicalHeaders := "content-type:application/json\nhost:" + p.Host + "\nx-amz-date:" + amz +
		"\nx-amz-security-token:" + c.SessionToken + "\n"
	signed := "content-type;host;x-amz-date;x-amz-security-token"
	request := "POST\n" + path + "\n" + p.RawQuery + "\n" + canonicalHeaders + "\n" + signed + "\n" + sha256Hex(body)
	scope := day + "/" + region + "/execute-api/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amz + "\n" + scope + "\n" + sha256Hex([]byte(request))
	key := hmacSHA256(hmacSHA256(hmacSHA256(hmacSHA256([]byte("AWS4"+c.SecretKey), day), region), "execute-api"), "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(key, toSign))
	return map[string]string{
		"content-type":         "application/json",
		"x-amz-date":           amz,
		"x-amz-security-token": c.SessionToken,
		"Authorization": "AWS4-HMAC-SHA256 Credential=" + c.AccessKeyID + "/" + scope +
			", SignedHeaders=" + signed + ", Signature=" + sig,
	}, nil
}

type apiClient struct {
	cfg     *config.Config
	http    *http.Client
	creds   *credentials
	credsAt time.Time
}

func (c *apiClient) cognito(ctx context.Context, target string, payload any, out any) error {
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, "POST", cognitoURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "AWSCognitoIdentityService."+target)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	if err := netx.Check(resp); err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *apiClient) credentials(ctx context.Context) (*credentials, error) {
	// Cognito credentials last an hour; refresh well before.
	if c.creds != nil && time.Since(c.credsAt) < 30*time.Minute {
		return c.creds, nil
	}
	var ident struct{ IdentityId string }
	if err := c.cognito(ctx, "GetId", map[string]string{"IdentityPoolId": identityPoolID}, &ident); err != nil {
		return nil, err
	}
	var resp struct{ Credentials credentials }
	if err := c.cognito(ctx, "GetCredentialsForIdentity", map[string]string{"IdentityId": ident.IdentityId}, &resp); err != nil {
		return nil, err
	}
	c.creds, c.credsAt = &resp.Credentials, time.Now()
	return c.creds, nil
}

func (c *apiClient) post(ctx context.Context, path string, payload any) (any, error) {
	u := c.cfg.PUNAPIURL + path
	body, _ := json.Marshal(payload)
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			slog.Warn("PUN API request failed, retrying", "path", path, "err", lastErr)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(1<<(attempt-1)) * time.Second):
			}
		}
		lastErr = func() error {
			creds, err := c.credentials(ctx)
			if err != nil {
				return err
			}
			h, err := signedHeaders(u, body, creds, time.Now())
			if err != nil {
				return err
			}
			req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(body))
			if err != nil {
				return err
			}
			for k, v := range h {
				req.Header.Set(k, v)
			}
			resp, err := c.http.Do(req)
			if err != nil {
				return err
			}
			if resp.StatusCode == 401 || resp.StatusCode == 403 {
				c.creds = nil // expired or rejected: get new credentials
			}
			if err := netx.Check(resp); err != nil {
				return err
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			if err != nil {
				return err
			}
			var out any
			if err := pyval.Decode(data, &out); err != nil {
				return err
			}
			payload = out
			return nil
		}()
		if lastErr == nil {
			return payload, nil
		}
		if errors.Is(lastErr, context.Canceled) {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

// FetchEVSEs returns all published charging points with their details.
func FetchEVSEs(ctx context.Context, cfg *config.Config) ([]map[string]any, error) {
	c := &apiClient{cfg: cfg, http: netx.Client(cfg.UserAgent, 120*time.Second)}
	var ids []string
	seen := map[string]bool{}
	page, pages := 0, 1
	for page < pages {
		data, err := c.post(ctx, "/v1/chargepoints/public/map/search", map[string]int{"page": page, "size": pageSize})
		if err != nil {
			return nil, err
		}
		var content []any
		switch d := data.(type) {
		case []any:
			content, pages = d, 1
		case map[string]any:
			content, _ = d["content"].([]any)
			tp, _ := pyval.Float(d["totalPages"])
			pages = int(tp)
		}
		for _, it := range content {
			m, _ := it.(map[string]any)
			if id := m["evse_id"]; pyval.Truthy(id) && !seen[pyval.Str(id)] {
				seen[pyval.Str(id)] = true
				ids = append(ids, pyval.Str(id))
			}
		}
		page++
	}
	slog.Info("PUN API: charging points listed", "count", len(ids), "pages", pages)
	var evses []map[string]any
	for i := 0; i < len(ids); i += batchSize {
		batch, err := c.post(ctx, "/v1/chargepoints/group", ids[i:min(i+batchSize, len(ids))])
		if err != nil {
			return nil, err
		}
		if list, ok := batch.([]any); ok {
			for _, e := range list {
				if m, ok := e.(map[string]any); ok {
					evses = append(evses, m)
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(cfg.PUNAPIDelay * float64(time.Second))):
		}
	}
	return evses, nil
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func kw(v float64) string { return pyval.Num(v) + " kW" }

// LocationTags gives OSM-style tags for one location (all its charging points).
func LocationTags(evses []map[string]any) map[string]any {
	first := evses[0]
	loc := obj(first["location"])
	tags := map[string]any{"amenity": "charging_station", "addr:country": "IT"}
	state := loc["state"]
	if !pyval.Truthy(state) {
		state = loc["region"]
	}
	for _, kv := range []struct {
		key string
		src any
	}{{"addr:street_address", loc["address"]}, {"addr:city", loc["city"]}, {"addr:state", state},
		{"addr:postcode", loc["postal_code"]}, {"operator", first["businessName"]}} {
		if !pyval.Empty(kv.src) {
			tags[kv.key] = strings.TrimSpace(pyval.Str(kv.src))
		}
	}
	if b, ok := obj(loc["opening_times"])["twentyfourseven"].(bool); ok && b {
		tags["opening_hours"] = "24/7"
	}

	sockets := map[string][]float64{} // 0 = unknown power
	var socketOrder []string
	caps := map[string]bool{}
	maxKW := 0.0
	for _, e := range evses {
		if list, ok := e["capabilities"].([]any); ok {
			for _, c := range list {
				caps[pyval.Str(c)] = true
			}
		}
		conns, _ := e["connectors"].([]any)
		for _, ci := range conns {
			c := obj(ci)
			p, _ := pyval.Float(c["max_electric_power"])
			k := 0.0
			if p > 0 {
				k = pyval.Round(p/1000.0, 1)
				maxKW = math.Max(maxKW, k)
			}
			if key, ok := socketMap[pyval.Str(c["standard"])]; ok {
				if _, seen := sockets[key]; !seen {
					socketOrder = append(socketOrder, key)
				}
				sockets[key] = append(sockets[key], k)
			}
		}
	}
	for _, key := range socketOrder {
		powers := sockets[key]
		tags["socket:"+key] = strconv.Itoa(len(powers))
		best := 0.0
		for _, p := range powers {
			best = math.Max(best, p)
		}
		if best > 0 {
			tags["socket:"+key+":output"] = kw(best)
		}
	}
	if maxKW > 0 {
		tags["charging_station:output"] = kw(maxKW)
	}
	if caps["RFID_READER"] {
		tags["authentication:nfc"] = "yes"
	}
	if caps["REMOTE_START_STOP_CAPABLE"] {
		tags["authentication:app"] = "yes"
	}
	idset := map[string]bool{}
	for _, e := range evses {
		if id := e["evse_id"]; pyval.Truthy(id) {
			idset[pyval.Str(id)] = true
		}
	}
	// capacity is the number of charging points (one vehicle each), counted
	// from their EVSE ids when every charging point has one.
	capacity := len(evses)
	if len(idset) > 0 && len(idset) == len(evses) {
		capacity = len(idset)
	}
	tags["capacity"] = strconv.Itoa(capacity)
	if len(idset) > 0 {
		ids := make([]string, 0, len(idset))
		for id := range idset {
			ids = append(ids, id)
		}
		// OSM gets the station ids: IT*PLN*EE000470*1;IT*PLN*EE000470*2
		// becomes IT*PLN*EE000470 (the charging points are counted in capacity).
		if n := conflate.NormalizeEVSE(strings.Join(ids, ";")); n != "" {
			tags["ref:EU:EVSE"] = n
		}
	}
	return tags
}

// Group groups charging points by location.
func Group(evses []map[string]any) []Row {
	byLoc := map[string][]map[string]any{}
	var order []string
	for _, e := range evses {
		locID := e["locationId"]
		if !pyval.Truthy(locID) {
			locID = obj(e["location"])["_id"]
		}
		if !pyval.Truthy(locID) {
			locID = e["evse_id"]
		}
		if !pyval.Truthy(locID) {
			continue
		}
		id := pyval.Str(locID)
		if _, ok := byLoc[id]; !ok {
			order = append(order, id)
		}
		byLoc[id] = append(byLoc[id], e)
	}
	var rows []Row
	for _, id := range order {
		items := byLoc[id]
		loc := obj(items[0]["location"])
		coords := loc["coordinates"]
		if !pyval.Truthy(coords) {
			coords = items[0]["coordinates"]
		}
		cm := obj(coords)
		if !pyval.Truthy(cm["latitude"]) || !pyval.Truthy(cm["longitude"]) {
			continue
		}
		lat, ok1 := pyval.Float(cm["latitude"])
		lon, ok2 := pyval.Float(cm["longitude"])
		if !ok1 || !ok2 || lon < -180 || lon > 180 || lat < -90 || lat > 90 {
			continue
		}
		tags := LocationTags(items) // the location id is the row key, not a tag
		rows = append(rows, Row{Ref: id, Lon: lon, Lat: lat, Tags: tags})
	}
	return rows
}

// RunPUN fetches PUN and replaces the snapshot. It returns true if stored.
func RunPUN(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, force bool) (bool, error) {
	t0 := time.Now()
	evses, err := FetchEVSEs(ctx, cfg)
	if err != nil {
		return false, err
	}
	rows := Group(evses)
	now := pyval.IsoNow()
	meta := map[string]any{"source": "pun", "run_id": now, "run_start": pyval.Iso(t0), "run_end": now,
		"charging_points": len(evses)}
	slog.Info(fmt.Sprintf("PUN API: %d charging points in %d locations (%.0fs)", len(evses), len(rows), time.Since(t0).Seconds()))
	return Store(ctx, cfg, pool, rows, meta, force)
}
