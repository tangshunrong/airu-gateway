package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestModelTokenScheduleE2E(t *testing.T) {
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
			map[string]any{"name": "m-sched", "upstreams": []any{"u1"}},
			map[string]any{"name": "m-free", "upstreams": []any{"u1"}},
		},
		"apiKeys":   map[string]any{"requireForInference": false},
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

	busyAt := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	offAt := time.Date(2026, 1, 5, 20, 0, 0, 0, time.UTC)
	now := busyAt
	gw.nowFn = func() time.Time { return now }

	createKey := func(name string) (string, string) {
		t.Helper()
		st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys", authH, map[string]any{"name": name})
		if st != 200 {
			t.Fatalf("create key %s failed: %d %s", name, st, b)
		}
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		rec, _ := out["record"].(map[string]any)
		secret, _ := out["key"].(string)
		id, _ := rec["id"].(string)
		if secret == "" || id == "" {
			t.Fatalf("create key %s response incomplete: %s", name, b)
		}
		return secret, id
	}
	keyA, idA := createKey("all-day-key")
	keyB, _ := createKey("offpeak-key")
	keyC, _ := createKey("other-key")

	// Configure model-side tokenSchedule by API key ID (all-day) and API key name (off-peak).
	st, _, b := doHTTP(t, http.MethodGet, base+"/api/config", authH, nil)
	if st != 200 {
		t.Fatalf("get config: %d %s", st, b)
	}
	var cfgResp struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(b, &cfgResp); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	models, _ := cfgResp.Config["models"].([]any)
	for _, mv := range models {
		m, _ := mv.(map[string]any)
		if m["name"] == "m-sched" {
			m["tokenSchedule"] = map[string]any{
				"allDayTokens":  []any{idA},
				"offPeakTokens": []any{"offpeak-key"},
			}
		}
	}
	st, _, b = doHTTP(t, http.MethodPut, base+"/api/config", authH, map[string]any{"config": cfgResp.Config})
	if st != 200 {
		t.Fatalf("save config: %d %s", st, b)
	}

	chat := func(model, secret string) (int, string) {
		t.Helper()
		h := map[string]string{"Content-Type": "application/json"}
		if secret != "" {
			h["Authorization"] = "Bearer " + secret
		}
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", h, map[string]any{
			"model": model, "messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		return st, string(b)
	}
	modelIDs := func(secret string) []string {
		t.Helper()
		h := map[string]string{}
		if secret != "" {
			h["Authorization"] = "Bearer " + secret
		}
		st, _, b := doHTTP(t, http.MethodGet, base+"/v1/models", h, nil)
		if st != 200 {
			t.Fatalf("list models: %d %s", st, b)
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

	// Busy: all-day token passes; off-peak-only token denied until off-peak; unlisted and anonymous denied.
	now = busyAt
	if st, body := chat("m-sched", keyA); st != 200 {
		t.Fatalf("all-day token while busy should pass: %d %s", st, body)
	}
	mu.Lock()
	callsBefore := upstreamCalls
	mu.Unlock()
	if st, body := chat("m-sched", keyB); st != 403 || !strings.Contains(body, "model_offpeak_only") {
		t.Fatalf("off-peak token while busy: want 403/model_offpeak_only, got %d %s", st, body)
	}
	if st, body := chat("m-sched", keyC); st != 403 || !strings.Contains(body, "model_not_allowed") {
		t.Fatalf("unlisted token while busy: want 403/model_not_allowed, got %d %s", st, body)
	}
	if st, body := chat("m-sched", ""); st != 403 || !strings.Contains(body, "model_not_allowed") {
		t.Fatalf("anonymous request to token-restricted model: want 403/model_not_allowed, got %d %s", st, body)
	}
	mu.Lock()
	if upstreamCalls != callsBefore {
		t.Fatalf("denied model-token-schedule requests must not reach upstream (calls %d -> %d)", callsBefore, upstreamCalls)
	}
	mu.Unlock()
	// Unrestricted model still accepts anonymous/unlisted tokens.
	if st, body := chat("m-free", ""); st != 200 {
		t.Fatalf("unrestricted model anonymous should pass: %d %s", st, body)
	}
	if st, body := chat("m-free", keyC); st != 200 {
		t.Fatalf("unrestricted model unlisted key should pass: %d %s", st, body)
	}
	if ids := modelIDs(keyA); !hasID(ids, "m-sched") || !hasID(ids, "m-free") {
		t.Fatalf("all-day token /v1/models should include both models: %v", ids)
	}
	if ids := modelIDs(keyB); hasID(ids, "m-sched") || !hasID(ids, "m-free") {
		t.Fatalf("off-peak token busy /v1/models should hide m-sched: %v", ids)
	}
	if ids := modelIDs(keyC); hasID(ids, "m-sched") {
		t.Fatalf("unlisted token /v1/models should hide m-sched: %v", ids)
	}
	if ids := modelIDs(""); hasID(ids, "m-sched") {
		t.Fatalf("anonymous /v1/models should hide token-restricted m-sched: %v", ids)
	}
	if st, _, _ := doHTTP(t, http.MethodGet, base+"/v1/models/m-sched", map[string]string{"Authorization": "Bearer " + keyB}, nil); st != 404 {
		t.Fatalf("busy off-peak token single model should be 404, got %d", st)
	}

	// Anthropic /v1/messages uses the same model tokenSchedule enforcement.
	anthChat := func(secret string) (int, string) {
		t.Helper()
		h := map[string]string{"Content-Type": "application/json", "x-api-key": secret, "anthropic-version": "2023-06-01"}
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/messages", h, map[string]any{
			"model": "m-sched", "max_tokens": 16, "messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		return st, string(b)
	}
	if st, body := anthChat(keyA); st != 200 || !strings.Contains(body, `"type":"message"`) {
		t.Fatalf("all-day token /v1/messages busy should pass: %d %s", st, body)
	}
	if st, body := anthChat(keyB); st != 403 || !strings.Contains(body, `"type":"error"`) || !strings.Contains(body, `"permission_error"`) {
		t.Fatalf("off-peak token /v1/messages busy should return Anthropic 403 error: %d %s", st, body)
	}

	// Off-peak: off-peak token passes (also via x-api-key header); unlisted/anonymous still denied.
	now = offAt
	if st, body := anthChat(keyB); st != 200 || !strings.Contains(body, `"type":"message"`) {
		t.Fatalf("off-peak token /v1/messages off-peak should pass: %d %s", st, body)
	}
	if st, body := chat("m-sched", keyB); st != 200 {
		t.Fatalf("off-peak token off-peak should pass: %d %s", st, body)
	}
	st, _, b = doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{
		"Content-Type": "application/json", "x-api-key": keyB,
	}, map[string]any{
		"model": "m-sched", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if st != 200 {
		t.Fatalf("x-api-key off-peak request should pass: %d %s", st, b)
	}
	if st, body := chat("m-sched", keyA); st != 200 {
		t.Fatalf("all-day token off-peak should pass: %d %s", st, body)
	}
	if st, body := chat("m-sched", keyC); st != 403 || !strings.Contains(body, "model_not_allowed") {
		t.Fatalf("unlisted token off-peak: want 403/model_not_allowed, got %d %s", st, body)
	}
	if st, body := chat("m-sched", ""); st != 403 || !strings.Contains(body, "model_not_allowed") {
		t.Fatalf("anonymous off-peak should still be denied: %d %s", st, body)
	}
	if ids := modelIDs(keyB); !hasID(ids, "m-sched") {
		t.Fatalf("off-peak token off-peak /v1/models should include m-sched: %v", ids)
	}
	if ids := modelIDs(keyC); hasID(ids, "m-sched") {
		t.Fatalf("unlisted token off-peak /v1/models should still hide m-sched: %v", ids)
	}
	if st, _, _ := doHTTP(t, http.MethodGet, base+"/v1/models/m-sched", map[string]string{"Authorization": "Bearer " + keyB}, nil); st != 200 {
		t.Fatalf("off-peak token single model off-peak should be 200, got %d", st)
	}

	// Clearing both token lists restores unrestricted anonymous access hot.
	_, _, b = doHTTP(t, http.MethodGet, base+"/api/config", authH, nil)
	_ = json.Unmarshal(b, &cfgResp)
	models, _ = cfgResp.Config["models"].([]any)
	for _, mv := range models {
		m, _ := mv.(map[string]any)
		if m["name"] == "m-sched" {
			delete(m, "tokenSchedule")
		}
	}
	st, _, b = doHTTP(t, http.MethodPut, base+"/api/config", authH, map[string]any{"config": cfgResp.Config})
	if st != 200 {
		t.Fatalf("clear tokenSchedule config save: %d %s", st, b)
	}
	if st, body := chat("m-sched", ""); st != 200 {
		t.Fatalf("cleared tokenSchedule should allow anonymous: %d %s", st, body)
	}
}
