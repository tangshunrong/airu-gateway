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

func TestModelDiscoveryExposeAndAutoRoute(t *testing.T) {
	var mu sync.Mutex
	var lastModel string
	var probeAuth string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			mu.Lock()
			probeAuth = r.Header.Get("Authorization")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"qwen-auto"},{"id":"llama-auto"}]}`))
		case "/v1/chat/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			lastModel, _ = body["model"].(string)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(chatJSON(200))
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "apiKey": "probe-key", "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{},
		"modelDiscovery": map[string]any{
			"enabled": true, "intervalMs": 60000, "timeoutMs": 1000, "autoRoute": true, "exposeUnconfigured": true,
		},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	waitUntil(t, func() bool {
		_, _, b := doHTTP(t, http.MethodGet, base+"/v1/models", nil, nil)
		return strings.Contains(string(b), "qwen-auto") && strings.Contains(string(b), "llama-auto")
	}, 3*time.Second, "discovered models listed in /v1/models")
	mu.Lock()
	auth := probeAuth
	mu.Unlock()
	if auth != "Bearer probe-key" {
		t.Fatalf("discovery probe should use upstream API key, got %q", auth)
	}
	if _, _, b := doHTTP(t, http.MethodGet, base+"/v1/models/qwen-auto", nil, nil); !strings.Contains(string(b), `"owned_by":"airu-discovered"`) {
		t.Fatalf("single discovered model response wrong: %s", b)
	}
	st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "qwen-auto", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if st != 200 {
		t.Fatalf("auto-route to discovered model failed: %d %s", st, b)
	}
	mu.Lock()
	got := lastModel
	mu.Unlock()
	if got != "qwen-auto" {
		t.Fatalf("discovered route should forward model name as-is, got %q", got)
	}
	snap := g.buildSnapshot()
	md, _ := snap["modelDiscovery"].(map[string]any)
	if md == nil || md["enabled"] != true || md["models"].(int) != 2 {
		t.Fatalf("modelDiscovery snapshot wrong: %+v", md)
	}
	// Manual refresh endpoint (auth disabled => superuser).
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/models/discover", map[string]string{"Content-Type": "application/json"}, map[string]any{})
	if st != 200 || !strings.Contains(string(b), `"models":2`) {
		t.Fatalf("manual discover endpoint failed: %d %s", st, b)
	}
	metrics := g.Metrics.Render(g.buildSnapshot(), g.Config())
	if !strings.Contains(metrics, `airu_discovered_models{upstream="u1"} 2`) {
		t.Fatalf("discovery metric missing:\n%s", metrics)
	}
}

func TestParseDiscoveredModelsFormats(t *testing.T) {
	ids := parseDiscoveredModels([]byte(`{"data":[{"id":"a"},{"id":"a"},{"id":" b "}],"models":[{"name":"c"}]}`))
	if len(ids) != 3 || ids[0] != "a" || ids[1] != "b" || ids[2] != "c" {
		t.Fatalf("unexpected parsed models: %+v", ids)
	}
}
