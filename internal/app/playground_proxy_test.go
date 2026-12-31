package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPlaygroundPortProxyRoutingGo(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()

	mainPort := freePort(t)
	extraPort := freePort(t)
	for extraPort == mainPort {
		extraPort = freePort(t)
	}
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"upstreams": []any{map[string]any{
			"id": "u1", "name": "U1", "baseUrl": up.URL,
			"monitor": map[string]any{"vllmMode": "off"},
		}},
		"models": []any{
			map[string]any{"name": "model-a", "upstreams": []any{"u1"}},
			map[string]any{"name": "model-b", "upstreams": []any{"u1"}},
		},
		"listeners": []any{map[string]any{"port": extraPort, "models": []any{"model-a"}}},
		"rateLimit": map[string]any{"enabled": false},
		"apiKeys":   map[string]any{"requireForInference": false},
	}
	gw, base, cleanup := startFeatureGateway(t, raw, Options{Port: mainPort})
	defer cleanup()

	body := func(model string) map[string]any {
		return map[string]any{
			"model":    model,
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		}
	}
	h := map[string]string{"Content-Type": "application/json"}

	// The console/main port stays admin-only.
	st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", h, body("model-a"))
	if st != 404 || !strings.Contains(string(b), "port_not_configured") {
		t.Fatalf("main port should reject /v1, got %d %s", st, b)
	}

	proxy := fmt.Sprintf("%s/api/playground/port/%d", base, extraPort)
	// Same-origin console forward uses the target model listener context.
	st, _, b = doHTTP(t, http.MethodPost, proxy+"/v1/chat/completions", h, body("model-a"))
	if st != 200 || calls.Load() != 1 {
		t.Fatalf("playground forward should reach upstream, got %d %s calls=%d", st, b, calls.Load())
	}
	// Listener model isolation is still enforced.
	st, _, b = doHTTP(t, http.MethodPost, proxy+"/v1/chat/completions", h, body("model-b"))
	if st != 404 || !strings.Contains(string(b), "model_port_mismatch") {
		t.Fatalf("model-b must stay hidden on model-a listener, got %d %s", st, b)
	}
	// /v1/models is filtered by the target listener as well.
	st, _, b = doHTTP(t, http.MethodGet, proxy+"/v1/models", nil, nil)
	if st != 200 || !strings.Contains(string(b), "model-a") || strings.Contains(string(b), "model-b") {
		t.Fatalf("proxied /v1/models should only expose model-a: %d %s", st, b)
	}
	// Unknown port and the admin-only main port cannot be used as forward targets.
	for _, port := range []int{freePort(t), gw.ActualPort} {
		st, _, b = doHTTP(t, http.MethodPost, fmt.Sprintf("%s/api/playground/port/%d/v1/chat/completions", base, port), h, body("model-a"))
		if st != 404 || !strings.Contains(string(b), "port_not_configured") {
			t.Fatalf("port %d should be rejected with port_not_configured: %d %s", port, st, b)
		}
	}
	// Malformed forward paths are rejected.
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/playground/port/abc/v1/chat/completions", h, body("model-a"))
	if st != 404 {
		t.Fatalf("malformed forward path should 404, got %d %s", st, b)
	}
}
