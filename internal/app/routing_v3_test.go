package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func TestCanaryStickyByUserAndTenant(t *testing.T) {
	route := configModelRouteForTest()
	route.Canary = config.CanaryConfig{Enabled: true, Percent: 20, Upstreams: []string{"u2"}, StickyBy: "api_key"}
	key := APIKeyRecord{ID: "key_sticky_1", Name: "k1"}
	v1 := canaryStickyValue(route, nil, key, true, "1.1.1.1", "trace-a")
	v2 := canaryStickyValue(route, nil, key, true, "2.2.2.2", "trace-b")
	if v1 != v2 || !strings.Contains(v1, "key_sticky_1") {
		t.Fatalf("api_key sticky value should be stable across traces/IPs: %q vs %q", v1, v2)
	}
	chosen := applyCanaryRouteKey(route, []string{"u1", "u2"}, v1)
	chosen2 := applyCanaryRouteKey(route, []string{"u1", "u2"}, v2)
	if len(chosen) != 1 || chosen[0] != chosen2[0] {
		t.Fatalf("sticky canary must pick same side for same key: %v vs %v", chosen, chosen2)
	}
	// Different users distribute across both sides.
	side := map[string]int{}
	for i := 0; i < 200; i++ {
		kr := APIKeyRecord{ID: fmt.Sprintf("key_%d", i)}
		v := canaryStickyValue(route, nil, kr, true, "", "trace")
		out := applyCanaryRouteKey(route, []string{"u1", "u2"}, v)
		side[out[0]]++
	}
	if side["u1"] == 0 || side["u2"] == 0 {
		t.Fatalf("expected distribution across users, got %+v", side)
	}
	// team sticky.
	route.Canary.StickyBy = "team"
	tv := canaryStickyValue(route, nil, APIKeyRecord{ID: "x", Team: "team-a"}, true, "", "trace")
	if tv != "team:team-a" {
		t.Fatalf("team sticky key wrong: %q", tv)
	}
	// request sticky varies with trace.
	route.Canary.StickyBy = "request"
	if canaryStickyValue(route, nil, key, true, "", "t1") != "t1" {
		t.Fatal("request sticky should use trace id")
	}
	// org sticky.
	route.Canary.StickyBy = "org"
	if got := canaryStickyValue(route, nil, APIKeyRecord{Org: "acme"}, true, "", "t"); got != "org:acme" {
		t.Fatalf("org sticky wrong: %q", got)
	}
}

func TestCanaryStickyIntegration(t *testing.T) {
	var c1, c2 int32
	h := func(counter *int32) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(counter, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(chatJSON(200))
		}
	}
	u1 := httptest.NewServer(h(&c1))
	defer u1.Close()
	u2 := httptest.NewServer(h(&c2))
	defer u2.Close()
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{
			map[string]any{"id": "u1", "name": "U1", "baseUrl": u1.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u2", "name": "U2", "baseUrl": u2.URL, "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{map[string]any{
			"name": "chat", "upstreams": []any{"u1", "u2"},
			"canary": map[string]any{"enabled": true, "percent": 50, "upstreams": []any{"u2"}, "stickyBy": "api_key"},
		}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	admin := loginDefaultAdmin(t, base)
	authH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + admin}
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys", authH, map[string]any{"name": "sticky-user"})
	if st != 200 {
		t.Fatalf("create key: %d %s", st, b)
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	secret := out["key"].(string)
	for i := 0; i < 12; i++ {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + secret},
			map[string]any{"model": "chat", "messages": []any{map[string]any{"role": "user", "content": fmt.Sprintf("hi %d", i)}}})
		if st != 200 {
			t.Fatalf("chat %d: %d %s", i, st, b)
		}
	}
	if !((atomic.LoadInt32(&c1) == 12 && atomic.LoadInt32(&c2) == 0) || (atomic.LoadInt32(&c1) == 0 && atomic.LoadInt32(&c2) == 12)) {
		t.Fatalf("sticky api_key canary should pin all requests to one side: c1=%d c2=%d", c1, c2)
	}
}

func TestSemanticCostRoutingComplexity(t *testing.T) {
	var cheap, prem int32
	mk := func(counter *int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(counter, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(chatJSON(200))
		}))
	}
	uCheap := mk(&cheap)
	defer uCheap.Close()
	uPrem := mk(&prem)
	defer uPrem.Close()
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{
			map[string]any{"id": "cheap", "name": "Cheap", "baseUrl": uCheap.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "premium", "name": "Premium", "baseUrl": uPrem.URL, "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{map[string]any{
			"name": "chat", "upstreams": []any{"cheap", "premium"},
			"costRouting": map[string]any{
				"enabled": true, "simpleMaxPromptTokens": 25, "complexKeywords": []any{"refactor", "prove"},
				"simpleUpstreams": []any{"cheap"}, "complexUpstreams": []any{"premium"},
			},
		}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	ask := func(content string) {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
			map[string]any{"model": "chat", "messages": []any{map[string]any{"role": "user", "content": content}}})
		if st != 200 {
			t.Fatalf("chat failed: %d %s", st, b)
		}
	}
	ask("hi")
	if cheap != 1 || prem != 0 {
		t.Fatalf("simple prompt should use cheap upstream: cheap=%d premium=%d", cheap, prem)
	}
	ask("please refactor this function")
	if prem != 1 || cheap != 1 {
		t.Fatalf("keyword prompt should use premium upstream: cheap=%d premium=%d", cheap, prem)
	}
	ask(strings.Repeat("long context token ", 12))
	if prem != 2 {
		t.Fatalf("long prompt should use premium upstream: cheap=%d premium=%d", cheap, prem)
	}
}

func TestCrossRegionFailover(t *testing.T) {
	var eastFail int32 = 1
	var eastCalls, westCalls int32
	east := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&eastCalls, 1)
		if atomic.LoadInt32(&eastFail) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"east down"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer east.Close()
	west := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&westCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer west.Close()
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{
			map[string]any{"id": "u-east", "name": "East", "baseUrl": east.URL, "region": "east", "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u-west", "name": "West", "baseUrl": west.URL, "region": "west", "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{map[string]any{
			"name": "chat", "upstreams": []any{"u-east", "u-west"}, "regions": []any{"east", "west"},
		}},
		"scheduler": map[string]any{"maxAttempts": 2},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	ask := func() (int, string) {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
			map[string]any{"model": "chat", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		return st, string(b)
	}
	if st, b := ask(); st != 200 {
		t.Fatalf("failover to west region failed: %d %s", st, b)
	}
	if atomic.LoadInt32(&eastCalls) != 1 || atomic.LoadInt32(&westCalls) != 1 {
		t.Fatalf("expected east attempt then west failover: east=%d west=%d", eastCalls, westCalls)
	}
	// East recovered -> traffic returns to primary region (west not called again for normal selection).
	atomic.StoreInt32(&eastFail, 0)
	if st, b := ask(); st != 200 {
		t.Fatalf("primary region request failed: %d %s", st, b)
	}
	if atomic.LoadInt32(&westCalls) != 1 {
		t.Fatalf("primary region healthy should not call west: west=%d", westCalls)
	}
}

func TestRequestHedgingWinsFastHedgeAndSkipsWhenPrimaryFast(t *testing.T) {
	var slowCalls, fastCalls int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&slowCalls, 1)
		select {
		case <-time.After(700 * time.Millisecond):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(chatJSON(200))
		case <-r.Context().Done():
			return
		}
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fastCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer fast.Close()
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{
			map[string]any{"id": "u-slow", "name": "Slow", "baseUrl": slow.URL, "weight": 5, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u-fast", "name": "Fast", "baseUrl": fast.URL, "weight": 1, "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models":    []any{map[string]any{"name": "chat", "upstreams": []any{"u-slow", "u-fast"}}},
		"scheduler": map[string]any{"hedging": map[string]any{"enabled": true, "delayMs": 60, "maxParallel": 2}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	start := time.Now()
	st, hdr, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "chat", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	elapsed := time.Since(start)
	if st != 200 {
		t.Fatalf("hedged request failed: %d %s", st, b)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("hedge should return fast response before slow timeout, elapsed=%v", elapsed)
	}
	if hdr.Get("X-Gateway-Hedge") != "true" || hdr.Get("X-Gateway-Upstream-Id") != "u-fast" {
		t.Fatalf("hedge response headers wrong: hedge=%q upstream=%q", hdr.Get("X-Gateway-Hedge"), hdr.Get("X-Gateway-Upstream-Id"))
	}
	if atomic.LoadInt32(&slowCalls) != 1 || atomic.LoadInt32(&fastCalls) != 1 {
		t.Fatalf("expected both primary and hedge calls: slow=%d fast=%d", slowCalls, fastCalls)
	}
}
