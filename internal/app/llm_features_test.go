package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestModelAliasesPricingBudgetGo(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	lastModel := ""
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		calls++
		lastModel, _ = body["model"].(string)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-x","object":"chat.completion","model":"canonical","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models": []any{map[string]any{
			"name": "canonical", "aliases": []any{"alias-1", "alias-1", "canonical"}, "upstreams": []any{"u1"},
			"inputPricePer1M": 1000, "outputPricePer1M": 2000,
		}},
		"apiKeys": map[string]any{"requireForInference": true},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	admin := loginDefaultAdmin(t, base)
	authH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + admin}
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys", authH, map[string]any{
		"name": "budget-key", "rateLimit": map[string]any{"budgetUsd": 0.001},
	})
	if st != 200 {
		t.Fatalf("create key: %d %s", st, b)
	}
	var created map[string]any
	_ = json.Unmarshal(b, &created)
	key := created["key"].(string)
	keyID := created["record"].(map[string]any)["id"].(string)
	inferH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + key}
	chat := func(model string) (int, string) {
		st, _, body := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", inferH, map[string]any{
			"model": model, "messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		return st, string(body)
	}
	if st, body := chat("alias-1"); st != 200 {
		t.Fatalf("alias request failed: %d %s", st, body)
	}
	mu.Lock()
	if calls != 1 || lastModel != "canonical" {
		t.Fatalf("alias not rewritten to canonical: calls=%d model=%q", calls, lastModel)
	}
	mu.Unlock()
	// /v1/models lists canonical + alias; single-model endpoint resolves alias
	st, _, b = doHTTP(t, http.MethodGet, base+"/v1/models", inferH, nil)
	if st != 200 || !strings.Contains(string(b), `"id":"canonical"`) || !strings.Contains(string(b), `"id":"alias-1"`) {
		t.Fatalf("models list missing alias: %s", b)
	}
	st, _, b = doHTTP(t, http.MethodGet, base+"/v1/models/alias-1", inferH, nil)
	if st != 200 || !strings.Contains(string(b), `"root":"canonical"`) {
		t.Fatalf("single model alias resolution failed: %d %s", st, b)
	}
	st, _, _ = doHTTP(t, http.MethodGet, base+"/v1/models/nope", inferH, nil)
	if st != 404 {
		t.Fatalf("unknown model should 404, got %d", st)
	}
	// cost + split tokens recorded
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/keys", authH, nil)
	if st != 200 || !strings.Contains(string(b), `"costUsd"`) {
		t.Fatalf("keys list missing cost: %s", b)
	}
	var kr struct {
		Keys []APIKeyRecord `json:"keys"`
	}
	_ = json.Unmarshal(b, &kr)
	if len(kr.Keys) != 1 || kr.Keys[0].ID != keyID || kr.Keys[0].CostUsd <= 0 || kr.Keys[0].PromptTokens <= 0 || kr.Keys[0].CompletionTokens < 2 {
		t.Fatalf("usage/cost wrong: %+v", kr.Keys)
	}
	// budget exceeded blocks before upstream
	if st, body := chat("alias-1"); st != 429 || !strings.Contains(body, "budget_exceeded") {
		t.Fatalf("budget should be enforced: %d %s", st, body)
	}
	mu.Lock()
	if calls != 1 {
		t.Fatalf("budget-rejected request reached upstream: calls=%d", calls)
	}
	mu.Unlock()
	st, _, b = doHTTP(t, http.MethodGet, base+"/metrics", nil, nil)
	if st != 200 || !strings.Contains(string(b), "airu_api_key_cost_usd_total") {
		t.Fatalf("cost metric missing: %d", st)
	}
}

func TestCORSGo(t *testing.T) {
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"cors": map[string]any{
			"enabled": true, "allowOrigins": []any{"https://app.example.com"},
			"allowCredentials": true, "maxAgeSec": 123,
		},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	// preflight must not require API key/auth
	req, _ := http.NewRequest(http.MethodOptions, base+"/v1/chat/completions", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("preflight request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "https://app.example.com" ||
		resp.Header.Get("Access-Control-Allow-Credentials") != "true" ||
		!strings.Contains(resp.Header.Get("Access-Control-Allow-Methods"), "POST") ||
		resp.Header.Get("Access-Control-Max-Age") != "123" {
		t.Fatalf("preflight headers wrong: %d %+v", resp.StatusCode, resp.Header)
	}
	// actual request gets CORS headers
	req2, _ := http.NewRequest(http.MethodGet, base+"/healthz", nil)
	req2.Header.Set("Origin", "https://app.example.com")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("actual request: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.Header.Get("Access-Control-Allow-Origin") != "https://app.example.com" || !strings.Contains(resp2.Header.Get("Access-Control-Expose-Headers"), "X-Gateway-Cache") {
		t.Fatalf("actual CORS headers wrong: %+v", resp2.Header)
	}
	// disallowed origin gets no CORS headers
	req3, _ := http.NewRequest(http.MethodGet, base+"/healthz", nil)
	req3.Header.Set("Origin", "https://evil.example.com")
	resp3, _ := http.DefaultClient.Do(req3)
	_ = resp3.Body.Close()
	if resp3.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("disallowed origin should not get CORS headers")
	}
}

func TestResponseCacheGo(t *testing.T) {
	var calls int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-cache","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"cached-` + string(rune('0'+n%10)) + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"cache":     map[string]any{"enabled": true, "ttlMs": 60000, "maxEntries": 10, "maxBodyBytes": 1048576},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	body := map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	h := map[string]string{"Content-Type": "application/json"}
	st, hdr, b1 := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", h, body)
	if st != 200 || hdr.Get("X-Gateway-Cache") != "MISS" {
		t.Fatalf("first request should MISS: %d %q %s", st, hdr.Get("X-Gateway-Cache"), b1)
	}
	st, hdr, b2 := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", h, body)
	if st != 200 || hdr.Get("X-Gateway-Cache") != "HIT" || string(b1) != string(b2) {
		t.Fatalf("second request should HIT same body: %d %q", st, hdr.Get("X-Gateway-Cache"))
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("cache hit called upstream, calls=%d", calls)
	}
	// Cache-Control: no-cache bypasses cache
	hNoCache := map[string]string{"Content-Type": "application/json", "Cache-Control": "no-cache"}
	_, hdr, _ = doHTTP(t, http.MethodPost, base+"/v1/chat/completions", hNoCache, body)
	if hdr.Get("X-Gateway-Cache") == "HIT" || atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("no-cache should bypass cache: header=%q calls=%d", hdr.Get("X-Gateway-Cache"), calls)
	}
	// tenant isolation by Authorization
	userA := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer user-a"}
	userB := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer user-b"}
	_, hdr, _ = doHTTP(t, http.MethodPost, base+"/v1/chat/completions", userA, body)
	if hdr.Get("X-Gateway-Cache") != "MISS" {
		t.Fatalf("user-a first should MISS")
	}
	_, hdr, _ = doHTTP(t, http.MethodPost, base+"/v1/chat/completions", userA, body)
	if hdr.Get("X-Gateway-Cache") != "HIT" {
		t.Fatalf("user-a second should HIT")
	}
	_, hdr, _ = doHTTP(t, http.MethodPost, base+"/v1/chat/completions", userB, body)
	if hdr.Get("X-Gateway-Cache") != "MISS" {
		t.Fatalf("user-b must not hit user-a cache")
	}
	st, _, mb := doHTTP(t, http.MethodGet, base+"/metrics", nil, nil)
	if st != 200 || !strings.Contains(string(mb), "airu_cache_hits_total") || !strings.Contains(string(mb), "airu_cache_misses_total") {
		t.Fatalf("cache metrics missing")
	}
}

func TestResponseCacheTTLAndEvictionUnit(t *testing.T) {
	c := NewResponseCache()
	c.Configure(cacheTestConfig(60, 2))
	now := time.Now().UnixMilli()
	c.Set("a", &cacheEntry{status: 200, body: []byte("a"), headers: http.Header{}, expiresAt: now + 60, lastAccess: now})
	c.Set("b", &cacheEntry{status: 200, body: []byte("b"), headers: http.Header{}, expiresAt: now + 60, lastAccess: now + 1})
	c.Set("c", &cacheEntry{status: 200, body: []byte("c"), headers: http.Header{}, expiresAt: now + 60, lastAccess: now + 2})
	if snap := c.Snapshot(); snap["entries"].(int) != 2 || snap["evictions"].(uint64) < 1 {
		t.Fatalf("eviction wrong: %+v", snap)
	}
	if c.Get("a", now+3) != nil {
		t.Fatalf("oldest entry should be evicted")
	}
	c.Set("d", &cacheEntry{status: 200, body: []byte("d"), headers: http.Header{}, expiresAt: now + 10, lastAccess: now})
	if e := c.Get("d", now+20); e != nil {
		t.Fatalf("expired entry should miss")
	}
}

func TestEmbeddingsAndResponsesPassthroughGo(t *testing.T) {
	var mu sync.Mutex
	paths := []string{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/embeddings":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","embedding":[0.1,0.2],"index":0}],"model":"embed-1","usage":{"prompt_tokens":2,"total_tokens":2}}`))
		default:
			_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","output":[]}`))
		}
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "embed-1", "upstreams": []any{"u1"}}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	st, _, b := doHTTP(t, http.MethodPost, base+"/v1/embeddings", map[string]string{"Content-Type": "application/json"}, map[string]any{"model": "embed-1", "input": "hello"})
	if st != 200 || !strings.Contains(string(b), "embedding") {
		t.Fatalf("embeddings passthrough failed: %d %s", st, b)
	}
	st, _, b = doHTTP(t, http.MethodPost, base+"/v1/responses", map[string]string{"Content-Type": "application/json"}, map[string]any{"model": "embed-1", "input": "hi"})
	if st != 200 || !strings.Contains(string(b), `"object":"response"`) {
		t.Fatalf("responses passthrough failed: %d %s", st, b)
	}
	mu.Lock()
	if len(paths) != 2 || paths[0] != "/v1/embeddings" || paths[1] != "/v1/responses" {
		t.Fatalf("paths wrong: %+v", paths)
	}
	mu.Unlock()
}
