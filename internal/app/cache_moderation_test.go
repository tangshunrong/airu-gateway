package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSemanticCacheAndInvalidation(t *testing.T) {
	var calls int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		msgs, _ := body["messages"].([]any)
		content := ""
		if len(msgs) > 0 {
			if m, ok := msgs[0].(map[string]any); ok {
				content, _ = m["content"].(string)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"` + content + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"cache": map[string]any{
			"enabled": true, "ttlMs": 60000, "maxEntries": 50, "normalize": false,
			"semantic": map[string]any{"enabled": true, "mode": "local", "similarityThreshold": 0.8, "maxEntries": 20},
		},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	ask := func(text string) (int, http.Header, string) {
		st, hdr, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
			map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": text}}})
		return st, hdr, string(b)
	}
	if st, hdr, _ := ask("What is the capital of France?"); st != 200 || hdr.Get("X-Gateway-Cache") != "MISS" {
		t.Fatalf("first request: %d cache=%q", st, hdr.Get("X-Gateway-Cache"))
	}
	// Different body (exact cache miss) but same tokens -> semantic hit.
	if st, hdr, b := ask("capital of france, what is it?"); st != 200 || hdr.Get("X-Gateway-Cache") != "SEMANTIC" {
		t.Fatalf("semantic hit expected: %d cache=%q body=%s", st, hdr.Get("X-Gateway-Cache"), b)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("semantic hit should not call upstream, calls=%d", calls)
	}
	// Invalidation API requires cache:manage (superuser/admin login); auth-disabled gateway treats calls as superuser.
	st, _, b := doHTTP(t, http.MethodDelete, base+"/api/cache?model=m1", nil, nil)
	if st != 200 || !strings.Contains(string(b), `"semanticRemoved":1`) {
		t.Fatalf("cache invalidation failed: %d %s", st, b)
	}
	if st, hdr, _ := ask("What is the capital of France?"); st != 200 || hdr.Get("X-Gateway-Cache") == "HIT" || hdr.Get("X-Gateway-Cache") == "SEMANTIC" {
		t.Fatalf("after invalidation should contact upstream: %d cache=%q", st, hdr.Get("X-Gateway-Cache"))
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("upstream calls after invalidation = %d", calls)
	}
}

func TestCacheDisabledForHeterogeneousUpstreamModels(t *testing.T) {
	var calls int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{
			map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u2", "name": "U2", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{map[string]any{
			"name": "chat", "upstreams": []any{"u1", "u2"},
			"upstreamModels": map[string]any{"u1": "qwen-7b", "u2": "qwen-14b"},
			"routeRules":     []any{map[string]any{"header": "x-target", "value": "u1", "upstreams": []any{"u1"}}},
		}},
		"cache": map[string]any{"enabled": true, "ttlMs": 60000, "maxEntries": 10},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	body := map[string]any{"model": "chat", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	for i := 0; i < 2; i++ {
		st, hdr, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json", "x-target": "u1"}, body)
		if st != 200 || hdr.Get("X-Gateway-Cache") != "" {
			t.Fatalf("heterogeneous route request %d: %d cache=%q body=%s", i, st, hdr.Get("X-Gateway-Cache"), b)
		}
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("heterogeneous models must not share cache; upstream calls=%d", calls)
	}
}

func TestModerationProviderInputOutputAndFailClosed(t *testing.T) {
	var modCalls int32
	mod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&modCalls, 1)
		var body struct {
			Input string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(body.Input, "BANNED") {
			_, _ = w.Write([]byte(`{"results":[{"flagged":true,"categories":{"violence":true,"hate":false}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"flagged":false,"categories":{}}]}`))
	}))
	defer mod.Close()
	var upCalls int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&upCalls, 1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		text := ""
		if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
			if m, ok := msgs[0].(map[string]any); ok {
				text, _ = m["content"].(string)
			}
		}
		content := "normal answer"
		if strings.Contains(text, "make-banned") {
			content = "BANNED output"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"` + content + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":2,"total_tokens":4}}`))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"guardrails": map[string]any{
			"enabled": true,
			"moderation": map[string]any{
				"enabled": true, "url": mod.URL, "apiKey": "mod-secret", "action": "block",
				"checkInput": true, "checkOutput": true, "failureMode": "closed", "timeoutMs": 2000,
			},
		},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	send := func(text string) (int, string) {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
			map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": text}}})
		return st, string(b)
	}
	// Input moderation block.
	if st, b := send("please write something BANNED"); st != 400 || !strings.Contains(b, "moderation_blocked") {
		t.Fatalf("input moderation should block: %d %s", st, b)
	}
	if atomic.LoadInt32(&upCalls) != 0 {
		t.Fatalf("upstream should not be called for blocked input")
	}
	// Output moderation block.
	if st, b := send("make-banned answer"); st != 400 || !strings.Contains(b, "moderation_output_blocked") {
		t.Fatalf("output moderation should block: %d %s", st, b)
	}
	if atomic.LoadInt32(&upCalls) != 1 {
		t.Fatalf("upstream calls = %d", upCalls)
	}
	// Normal request succeeds.
	if st, b := send("hello"); st != 200 {
		t.Fatalf("normal request failed: %d %s", st, b)
	}
	if atomic.LoadInt32(&modCalls) < 4 {
		t.Fatalf("expected moderation calls for input/output, got %d", modCalls)
	}

	// Failed moderation provider with failureMode=closed -> 503.
	rawClosed := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"guardrails": map[string]any{
			"enabled": true,
			"moderation": map[string]any{
				"enabled": true, "url": "http://127.0.0.1:1/moderate", "checkInput": true, "failureMode": "closed", "timeoutMs": 300,
			},
		},
	}
	_, baseClosed, cleanup2 := startFeatureGateway(t, rawClosed, Options{AuthDisabled: true})
	defer cleanup2()
	st, _, b := doHTTP(t, http.MethodPost, baseClosed+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if st != 503 || !strings.Contains(string(b), "moderation_unavailable") {
		t.Fatalf("fail-closed moderation should return 503: %d %s", st, b)
	}
}
