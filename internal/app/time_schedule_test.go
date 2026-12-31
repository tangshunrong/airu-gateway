package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTimeScheduleAPIKeyModelAccessE2E(t *testing.T) {
	var mu sync.Mutex
	upstreamCalls := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		upstreamCalls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()

	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"upstreams": []any{map[string]any{
			"id": "u1", "name": "U1", "baseUrl": up.URL,
			"monitor": map[string]any{"vllmMode": "off"},
		}},
		"models": []any{
			map[string]any{"name": "m-day", "upstreams": []any{"u1"}},
			map[string]any{"name": "m-off", "upstreams": []any{"u1"}},
			map[string]any{"name": "m-other", "upstreams": []any{"u1"}},
		},
		"apiKeys":   map[string]any{"requireForInference": true},
		"rateLimit": map[string]any{"enabled": false},
		"timeSchedule": map[string]any{
			"enabled": true, "timezone": "UTC", "mode": "busy",
			"windows": []any{map[string]any{"days": []any{"mon"}, "start": "09:00", "end": "18:00"}},
		},
	}
	gw, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	admin := loginDefaultAdmin(t, base)
	authH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + admin}

	busyAt := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC) // Monday 10:00 UTC
	offAt := time.Date(2026, 1, 5, 20, 0, 0, 0, time.UTC)  // Monday 20:00 UTC
	now := busyAt
	gw.nowFn = func() time.Time { return now }

	createKey := func(payload map[string]any) (string, string) {
		t.Helper()
		st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys", authH, payload)
		if st != 200 {
			t.Fatalf("create key failed: %d %s", st, b)
		}
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		secret, _ := out["key"].(string)
		rec, _ := out["record"].(map[string]any)
		id, _ := rec["id"].(string)
		if secret == "" || id == "" {
			t.Fatalf("create key response incomplete: %s", b)
		}
		return secret, id
	}
	chat := func(model, secret string) (int, string) {
		t.Helper()
		h := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + secret}
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", h, map[string]any{
			"model": model, "messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		return st, string(b)
	}
	modelIDs := func(secret string) []string {
		t.Helper()
		h := map[string]string{"Authorization": "Bearer " + secret}
		st, _, b := doHTTP(t, http.MethodGet, base+"/v1/models", h, nil)
		if st != 200 {
			t.Fatalf("list models failed: %d %s", st, b)
		}
		var out struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		_ = json.Unmarshal(b, &out)
		ids := make([]string, 0, len(out.Data))
		for _, m := range out.Data {
			ids = append(ids, m.ID)
		}
		return ids
	}
	hasID := func(ids []string, want string) bool {
		for _, id := range ids {
			if id == want {
				return true
			}
		}
		return false
	}

	// Mixed key: m-day all-day, m-off off-peak only.
	secret, keyID := createKey(map[string]any{
		"name": "mixed", "models": []any{"m-day"}, "offPeakModels": []any{"m-off"},
	})
	// overlap rejected
	if st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys", authH, map[string]any{
		"name": "overlap", "models": []any{"m-off"}, "offPeakModels": []any{"m-off"},
	}); st != 400 || !strings.Contains(string(b), "不能同时出现") {
		t.Fatalf("overlap should be rejected: %d %s", st, b)
	}
	// list response exposes both lists and schedule state
	st, _, b := doHTTP(t, http.MethodGet, base+"/api/keys", authH, nil)
	if st != 200 {
		t.Fatalf("list keys: %d %s", st, b)
	}
	var listOut struct {
		Keys []APIKeyRecord `json:"keys"`
		TS   struct {
			Enabled bool   `json:"enabled"`
			Busy    bool   `json:"busy"`
			State   string `json:"state"`
		} `json:"timeSchedule"`
	}
	_ = json.Unmarshal(b, &listOut)
	if len(listOut.Keys) != 1 || len(listOut.Keys[0].OffPeakModels) != 1 || listOut.Keys[0].OffPeakModels[0] != "m-off" {
		t.Fatalf("offPeakModels not persisted/listed: %s", b)
	}
	if !listOut.TS.Enabled || !listOut.TS.Busy || listOut.TS.State != "busy" {
		t.Fatalf("keys response schedule state wrong: %s", b)
	}

	// Busy: all-day passes, off-peak-only denied with dedicated code, others model_not_allowed.
	now = busyAt
	if st, body := chat("m-day", secret); st != 200 {
		t.Fatalf("all-day model should pass while busy: %d %s", st, body)
	}
	mu.Lock()
	callsBefore := upstreamCalls
	mu.Unlock()
	if st, body := chat("m-off", secret); st != 403 || !strings.Contains(body, "model_offpeak_only") {
		t.Fatalf("off-peak model while busy: want 403/model_offpeak_only, got %d %s", st, body)
	}
	mu.Lock()
	if upstreamCalls != callsBefore {
		t.Fatalf("off-peak denial must not reach upstream")
	}
	mu.Unlock()
	if st, body := chat("m-other", secret); st != 403 || !strings.Contains(body, "model_not_allowed") {
		t.Fatalf("unlisted model: want 403/model_not_allowed, got %d %s", st, body)
	}
	ids := modelIDs(secret)
	if !hasID(ids, "m-day") || hasID(ids, "m-off") || hasID(ids, "m-other") {
		t.Fatalf("busy /v1/models should expose only m-day: %v", ids)
	}
	if st, _, _ := doHTTP(t, http.MethodGet, base+"/v1/models/m-off", map[string]string{"Authorization": "Bearer " + secret}, nil); st != 404 {
		t.Fatalf("busy single off-peak model should be 404, got %d", st)
	}
	if st, _, _ := doHTTP(t, http.MethodGet, base+"/v1/models/m-day", map[string]string{"Authorization": "Bearer " + secret}, nil); st != 200 {
		t.Fatalf("busy single all-day model should be 200, got %d", st)
	}

	// Off-peak: both lists allowed; unlisted still rejected.
	now = offAt
	if st, body := chat("m-off", secret); st != 200 {
		t.Fatalf("off-peak model should pass off-peak: %d %s", st, body)
	}
	if st, body := chat("m-day", secret); st != 200 {
		t.Fatalf("all-day model should pass off-peak: %d %s", st, body)
	}
	if st, body := chat("m-other", secret); st != 403 || !strings.Contains(body, "model_not_allowed") {
		t.Fatalf("unlisted model off-peak: want 403/model_not_allowed, got %d %s", st, body)
	}
	ids = modelIDs(secret)
	if !hasID(ids, "m-day") || !hasID(ids, "m-off") || hasID(ids, "m-other") {
		t.Fatalf("off-peak /v1/models should expose m-day and m-off: %v", ids)
	}
	if st, _, _ := doHTTP(t, http.MethodGet, base+"/v1/models/m-off", map[string]string{"Authorization": "Bearer " + secret}, nil); st != 200 {
		t.Fatalf("off-peak single model should be 200, got %d", st)
	}
	_, _, b = doHTTP(t, http.MethodGet, base+"/api/keys", authH, nil)
	_ = json.Unmarshal(b, &listOut)
	if listOut.TS.Busy || listOut.TS.State != "offPeak" {
		t.Fatalf("keys response off-peak state wrong: %s", b)
	}

	// Update existing key: only off-peak model, no all-day models.
	exp := time.Now().Add(24 * time.Hour).UnixMilli()
	updBody := map[string]any{
		"name": "mixed-renamed", "note": "updated", "team": "team-x", "expiresAt": exp,
		"models": []any{}, "offPeakModels": []any{"m-off"},
	}
	st, _, b = doHTTP(t, http.MethodPut, base+"/api/keys/"+keyID, authH, updBody)
	if st != 200 || !strings.Contains(string(b), `"offPeakModels":["m-off"]`) {
		t.Fatalf("update key: %d %s", st, b)
	}
	// Overlapping update rejected and keeps previous values.
	if st, _, _ := doHTTP(t, http.MethodPut, base+"/api/keys/"+keyID, authH, map[string]any{
		"name": "bad", "models": []any{"m-off"}, "offPeakModels": []any{"m-off"},
	}); st != 400 {
		t.Fatalf("overlapping update should be 400, got %d", st)
	}
	now = busyAt
	ids = modelIDs(secret)
	if len(ids) != 0 {
		t.Fatalf("key with only off-peak models should see no models while busy: %v", ids)
	}
	if st, body := chat("m-off", secret); st != 403 || !strings.Contains(body, "model_offpeak_only") {
		t.Fatalf("updated key busy denial: %d %s", st, body)
	}
	now = offAt
	if st, body := chat("m-off", secret); st != 200 {
		t.Fatalf("updated key off-peak allow: %d %s", st, body)
	}

	// Backward compatibility: models-only allowlist stays all-day; unrestricted key sees all.
	dayOnly, _ := createKey(map[string]any{"name": "day-only", "models": []any{"m-day"}})
	now = busyAt
	if st, body := chat("m-day", dayOnly); st != 200 {
		t.Fatalf("models-only key should pass during busy: %d %s", st, body)
	}
	if st, body := chat("m-off", dayOnly); st != 403 || !strings.Contains(body, "model_not_allowed") {
		t.Fatalf("models-only key must not access off-peak-only model: %d %s", st, body)
	}
	unrestricted, _ := createKey(map[string]any{"name": "unrestricted"})
	if st, body := chat("m-other", unrestricted); st != 200 {
		t.Fatalf("unrestricted key should pass: %d %s", st, body)
	}

	// Hot config update: disable schedule -> off-peak-only restrictions lifted.
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/config", authH, nil)
	if st != 200 {
		t.Fatalf("get config: %d %s", st, b)
	}
	var cfgResp struct {
		Config map[string]any `json:"config"`
	}
	_ = json.Unmarshal(b, &cfgResp)
	tsCfg, _ := cfgResp.Config["timeSchedule"].(map[string]any)
	if tsCfg == nil {
		t.Fatalf("config missing timeSchedule: %s", b)
	}
	tsCfg["enabled"] = false
	st, _, b = doHTTP(t, http.MethodPut, base+"/api/config", authH, map[string]any{"config": cfgResp.Config})
	if st != 200 {
		t.Fatalf("disable schedule config failed: %d %s", st, b)
	}
	now = busyAt
	if st, body := chat("m-off", secret); st != 200 {
		t.Fatalf("disabled schedule should lift off-peak restriction: %d %s", st, body)
	}
	ss := gw.timeScheduleStatus()
	if ss.Enabled || ss.Busy || ss.State != "disabled" {
		t.Fatalf("status after disable wrong: %+v", ss)
	}
	if ss.Now == "" || !strings.Contains(ss.Now, "UTC") {
		t.Fatalf("status now missing timezone: %+v", ss)
	}
}

func TestTimeScheduleModeOffPeakAndLogNoLeak(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, string(chatJSON(200)))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"apiKeys":   map[string]any{"requireForInference": true},
		"timeSchedule": map[string]any{
			"enabled": true, "timezone": "UTC", "mode": "offPeak",
			"windows": []any{map[string]any{"days": []any{"mon"}, "start": "09:00", "end": "18:00"}},
		},
	}
	gw, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	now := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC) // inside off-peak window
	gw.nowFn = func() time.Time { return now }
	admin := loginDefaultAdmin(t, base)
	authH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + admin}
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys", authH, map[string]any{"name": "k", "offPeakModels": []any{"m1"}})
	if st != 200 {
		t.Fatalf("create key: %d %s", st, b)
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	secret := out["key"].(string)
	inferH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + secret}
	call := func() (int, string) {
		st, _, body := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", inferH, map[string]any{
			"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		return st, string(body)
	}
	if st, body := call(); st != 200 {
		t.Fatalf("offPeak mode window should allow: %d %s", st, body)
	}
	now = time.Date(2026, 1, 5, 20, 0, 0, 0, time.UTC) // busy under offPeak definition
	if st, body := call(); st != 403 || !strings.Contains(body, "model_offpeak_only") {
		t.Fatalf("offPeak mode outside window should deny: %d %s", st, body)
	}
}
