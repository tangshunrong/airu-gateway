package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func TestApplyCanaryRouteSplit(t *testing.T) {
	route := configModelRouteForTest()
	route.Canary.Enabled = true
	route.Canary.Percent = 20
	route.Canary.Upstreams = []string{"u2"}
	all := []string{"u1", "u2"}
	canary, stable := 0, 0
	for i := 0; i < 2000; i++ {
		trace := "trace-" + string(rune('a'+i%26)) + "-" + strings.Repeat("x", i%7) + "-" + time.Now().Format("150405.000000") + "-" + string(rune(i))
		out := applyCanaryRoute(route, all, trace)
		if len(out) != 1 {
			t.Fatalf("expected one side, got %v", out)
		}
		if out[0] == "u2" {
			canary++
		} else {
			stable++
		}
	}
	if canary == 0 || stable == 0 {
		t.Fatalf("expected traffic split both sides, canary=%d stable=%d", canary, stable)
	}
	route.Canary.Percent = 0
	if out := applyCanaryRoute(route, all, "any-trace"); len(out) != 1 || out[0] != "u1" {
		t.Fatalf("0%% canary should route only stable: %v", out)
	}
	route.Canary.Percent = 100
	if out := applyCanaryRoute(route, all, "any-trace"); len(out) != 1 || out[0] != "u2" {
		t.Fatalf("100%% canary should route only canary: %v", out)
	}
	route.Canary.Enabled = false
	if out := applyCanaryRoute(route, all, "x"); len(out) != 2 {
		t.Fatalf("disabled canary must keep all upstreams: %v", out)
	}
}

func configModelRouteForTest() *config.ModelRoute {
	return &config.ModelRoute{Name: "m1", Enabled: true, Upstreams: []string{"u1", "u2"}}
}

func TestUpstreamLimiterPerUpstreamRPM(t *testing.T) {
	var calls int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "maxRpm": 1, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	post := func() (int, string) {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
			map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		return st, string(b)
	}
	if st, b := post(); st != 200 {
		t.Fatalf("first request: %d %s", st, b)
	}
	if st, b := post(); st != 429 || !strings.Contains(b, "upstream_rate_limited") {
		t.Fatalf("second request should hit per-upstream RPM limit: %d %s", st, b)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("upstream should be called once, got %d", calls)
	}
}

func TestUpstreamRequestTimeoutOverride(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "requestTimeoutMs": 150, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	start := time.Now()
	st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	elapsed := time.Since(start)
	if st == 200 {
		t.Fatalf("upstream request timeout should fail request: %s", b)
	}
	if elapsed > 900*time.Millisecond {
		t.Fatalf("per-upstream timeout not applied, elapsed=%v", elapsed)
	}
}

func TestOutlierEjectionByErrorRate(t *testing.T) {
	var calls int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"unavailable"}}`))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"scheduler": map[string]any{
			"maxAttempts": 1,
			"smartRouting": map[string]any{
				"outlierEnabled": true, "outlierWindow": 2, "outlierMinRequests": 2, "outlierErrorRate": 50, "outlierCooldownMs": 60000,
			},
		},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	post := func() int {
		st, _, _ := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
			map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		return st
	}
	_ = post()
	_ = post()
	if atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("expected 2 upstream calls, got %d", calls)
	}
	snap := g.buildSnapshot()
	list, _ := snap["upstreams"].([]map[string]any)
	if len(list) == 0 {
		t.Fatalf("snapshot upstreams missing")
	}
	cooling, _ := list[0]["cooling"].(bool)
	outlierUntil, _ := list[0]["outlierUntil"].(int64)
	if !cooling || outlierUntil == 0 {
		b, _ := json.Marshal(list[0])
		t.Fatalf("upstream should be ejected after error-rate threshold: %s", b)
	}
}
