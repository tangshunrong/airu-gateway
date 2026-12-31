package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func TestRouteUpstreamModelNamePrecedence(t *testing.T) {
	route := &config.ModelRoute{
		Name:           "chat",
		UpstreamModel:  "shared-model",
		UpstreamModels: map[string]string{"u2": "alt-model"},
	}
	if got := routeUpstreamModelName(route, "u1"); got != "shared-model" {
		t.Fatalf("u1 should use UpstreamModel, got %q", got)
	}
	if got := routeUpstreamModelName(route, "u2"); got != "alt-model" {
		t.Fatalf("u2 should use per-upstream override, got %q", got)
	}
	if got := routeUpstreamModelName(route, ""); got != "shared-model" {
		t.Fatalf("empty upstream should use UpstreamModel, got %q", got)
	}
	route.UpstreamModel = ""
	if got := routeUpstreamModelName(route, "u1"); got != "chat" {
		t.Fatalf("u1 should fall back to route name, got %q", got)
	}
	if got := routeUpstreamModelName(route, "u2"); got != "alt-model" {
		t.Fatalf("u2 override must still win, got %q", got)
	}

	body := []byte(`{"model":"alias-chat","messages":[{"role":"user","content":"hi"}]}`)
	info := analyzeRequest(body)
	rewritten, _, changed := buildRouteBody(body, info, route, "u1")
	if !changed {
		t.Fatal("alias should be rewritten to the route name")
	}
	var out map[string]any
	if err := json.Unmarshal(rewritten, &out); err != nil {
		t.Fatal(err)
	}
	if out["model"] != "chat" {
		t.Fatalf("expected route name chat, got %v", out["model"])
	}
	rewritten, _, changed = buildRouteBody(body, info, route, "u2")
	if !changed {
		t.Fatal("u2 rewrite should change the body")
	}
	out = nil
	_ = json.Unmarshal(rewritten, &out)
	if out["model"] != "alt-model" {
		t.Fatalf("expected alt-model, got %v", out["model"])
	}
}

func TestPerUpstreamModelNameRewriteIntegration(t *testing.T) {
	var mu sync.Mutex
	received := map[string]string{}
	makeUpstream := func(id, expected string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			model, _ := body["model"].(string)
			mu.Lock()
			received[id] = model
			mu.Unlock()
			if model != expected {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"message":"model not found: ` + model + `","type":"NotFoundError"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"` + model + `","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
		}))
	}
	up1 := makeUpstream("u1", "qwen-7b")
	defer up1.Close()
	up2 := makeUpstream("u2", "qwen-14b")
	defer up2.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"upstreams": []any{
			map[string]any{"id": "u1", "name": "U1", "baseUrl": up1.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u2", "name": "U2", "baseUrl": up2.URL, "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{map[string]any{
			"name": "chat", "upstreams": []any{"u1", "u2"}, "aliases": []any{"alias-chat"},
			"upstreamModels": map[string]any{"u1": "qwen-7b", "u2": "qwen-14b"},
			"routeRules": []any{
				map[string]any{"header": "x-target", "value": "u1", "upstreams": []any{"u1"}},
				map[string]any{"header": "x-target", "value": "u2", "upstreams": []any{"u2"}},
			},
		}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()

	send := func(model, target string) {
		t.Helper()
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{
			"Content-Type": "application/json", "x-target": target,
		}, map[string]any{"model": model, "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		if st != http.StatusOK {
			t.Fatalf("%s -> %s: status %d body=%s", model, target, st, string(b))
		}
	}
	send("chat", "u1")
	send("chat", "u2")
	send("alias-chat", "u1")
	send("alias-chat", "u2")
	mu.Lock()
	defer mu.Unlock()
	if received["u1"] != "qwen-7b" || received["u2"] != "qwen-14b" {
		t.Fatalf("upstreams received wrong model names: %+v", received)
	}
}

func TestFallbackRouteUsesOwnPerUpstreamModelName(t *testing.T) {
	var mu sync.Mutex
	var backupModel string
	failUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"boom"}}`, http.StatusServiceUnavailable)
	}))
	defer failUp.Close()
	backupUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		backupModel, _ = body["model"].(string)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-b","object":"chat.completion","model":"backup-real","choices":[{"index":0,"message":{"role":"assistant","content":"fallback"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
	}))
	defer backupUp.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"upstreams": []any{
			map[string]any{"id": "u1", "name": "U1", "baseUrl": failUp.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u2", "name": "U2", "baseUrl": backupUp.URL, "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{
			map[string]any{"name": "primary", "upstreams": []any{"u1"}, "fallbackModels": []any{"backup"}},
			map[string]any{"name": "backup", "upstreams": []any{"u2"}, "upstreamModels": map[string]any{"u2": "backup-real"}},
		},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "primary", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if st != http.StatusOK {
		t.Fatalf("fallback request failed: %d %s", st, string(b))
	}
	mu.Lock()
	got := backupModel
	mu.Unlock()
	if got != "backup-real" {
		t.Fatalf("backup upstream should receive backup-real, got %q", got)
	}
}
