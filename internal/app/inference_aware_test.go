package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/scheduler"
)

func TestPrefixRoutingIntegrationGo(t *testing.T) {
	var c1, c2 int32
	mk := func(counter *int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(counter, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(chatJSON(200))
		}))
	}
	s1, s2 := mk(&c1), mk(&c2)
	defer s1.Close()
	defer s2.Close()
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{
			map[string]any{"id": "u1", "name": "U1", "baseUrl": s1.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u2", "name": "U2", "baseUrl": s2.URL, "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{map[string]any{"name": "m1", "upstreams": []any{"u1", "u2"}}},
		"scheduler": map[string]any{"prefixCache": map[string]any{
			"enabled": true, "weight": 1.0, "ttlMs": 60000, "maxEntries": 1000, "prefixChars": 64, "minChars": 32,
		}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	longPrompt := strings.Repeat("You are a careful assistant. Always answer with details. ", 3)
	for i := 0; i < 3; i++ {
		st, _, body := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, map[string]any{
			"model": "m1", "messages": []any{map[string]any{"role": "user", "content": longPrompt + fmt.Sprintf("question %d", i)}},
		})
		if st != 200 {
			t.Fatalf("request %d failed: %d %s", i, st, body)
		}
	}
	a, b := atomic.LoadInt32(&c1), atomic.LoadInt32(&c2)
	if a+b != 3 || (a > 0 && b > 0) {
		t.Fatalf("expected all identical-prefix requests pinned to one upstream, got u1=%d u2=%d", a, b)
	}
}

func TestDerivePrefixKeyGo(t *testing.T) {
	mkInfo := func(content string) AnalyzeResult {
		return AnalyzeResult{JSONMap: map[string]any{
			"model":    "m1",
			"messages": []any{map[string]any{"role": "user", "content": content}},
		}}
	}
	if k := DerivePrefixKey(mkInfo("short"), "m1", 256, 32); k != "" {
		t.Fatalf("short prompt should not produce prefix key: %q", k)
	}
	long := strings.Repeat("prefix-common-text-", 6)
	k1 := DerivePrefixKey(mkInfo(long+"suffix-A"), "m1", 80, 32)
	k2 := DerivePrefixKey(mkInfo(long+"suffix-B"), "m1", 80, 32)
	if k1 == "" || k1 != k2 {
		t.Fatalf("same truncated prefix should hash identically: %q %q", k1, k2)
	}
	k3 := DerivePrefixKey(mkInfo(strings.Repeat("different-prefix-", 6)+"x"), "m1", 80, 32)
	if k3 == k1 {
		t.Fatalf("different prefix should produce different key")
	}
	if k4 := DerivePrefixKey(mkInfo(long+"suffix-A"), "m2", 80, 32); k4 == k1 {
		t.Fatalf("model name must be part of prefix key")
	}
}

func TestModelConcurrencyAndTimeoutsGo(t *testing.T) {
	// ---- per-model maxConcurrency ----
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var slowCalls int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&slowCalls, 1) == 1 {
			entered <- struct{}{}
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "maxConcurrency": 1}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	body := map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	type resp struct {
		status int
		body   string
	}
	first := make(chan resp, 1)
	go func() {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, body)
		first <- resp{st, string(b)}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatalf("first request did not reach upstream")
	}
	st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, body)
	if st != 429 || !strings.Contains(string(b), "model_concurrency_exceeded") {
		t.Fatalf("second concurrent request should be rejected: %d %s", st, b)
	}
	close(release)
	r1 := <-first
	if r1.status != 200 {
		t.Fatalf("first request should succeed after release: %d %s", r1.status, r1.body)
	}
	// slot released → next request succeeds
	st, _, b = doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, body)
	if st != 200 {
		t.Fatalf("slot should be released after completion: %d %s", st, b)
	}

	// ---- per-model requestTimeoutMs ----
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(500 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer slow.Close()
	rawTimeout := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": slow.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "requestTimeoutMs": 120}},
	}
	_, base2, cleanup2 := startFeatureGateway(t, rawTimeout, Options{AuthDisabled: true})
	defer cleanup2()
	start := time.Now()
	st, _, b = doHTTP(t, http.MethodPost, base2+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, body)
	elapsed := time.Since(start)
	if st != 504 || !strings.Contains(string(b), "model_timeout") {
		t.Fatalf("request timeout should return 504 model_timeout: %d %s", st, b)
	}
	if elapsed > 450*time.Millisecond {
		t.Fatalf("request timeout not enforced promptly: %v", elapsed)
	}

	// ---- per-model idleTimeoutMs ----
	idleUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(1300 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer idleUp.Close()
	rawIdle := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": idleUp.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "idleTimeoutMs": 1000}},
	}
	_, base3, cleanup3 := startFeatureGateway(t, rawIdle, Options{AuthDisabled: true})
	defer cleanup3()
	st, _, b = doHTTP(t, http.MethodPost, base3+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, body)
	if st != 504 || !strings.Contains(string(b), "upstream_timeout") {
		t.Fatalf("idle timeout should return 504 upstream_timeout: %d %s", st, b)
	}
}

func TestDynamicPoolQueueSnapshotGo(t *testing.T) {
	g := NewGateway(Options{})
	g.Pool.mu.Lock()
	g.Pool.states["u1"] = &poolState{
		limit: 2, effectiveLimit: 3,
		waiters:    []*poolWaiter{{}, {}},
		vipWaiters: []*poolWaiter{{}},
		lowWaiters: []*poolWaiter{{}},
	}
	g.Pool.mu.Unlock()
	snap := g.Pool.QueueSnapshot()
	q := snap["u1"]
	if q.Queued != 4 || q.Limit != 3 || q.Active != 0 {
		t.Fatalf("queue snapshot wrong: %+v", q)
	}
	// keep compiler honest about json use
	_, _ = json.Marshal(snap)
	var _ sync.Mutex
}

func TestProxyQueueDepthAwareSelectionGo(t *testing.T) {
	var c1, c2 int32
	mk := func(counter *int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(counter, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(chatJSON(200))
		}))
	}
	s1, s2 := mk(&c1), mk(&c2)
	defer s1.Close()
	defer s2.Close()
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{
			map[string]any{"id": "u1", "name": "U1", "baseUrl": s1.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u2", "name": "U2", "baseUrl": s2.URL, "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{map[string]any{"name": "m1", "upstreams": []any{"u1", "u2"}}},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	// Without queue data u1 would win (kv 1% vs u2 70%). Inject a deep waiter queue on u1:
	// penalty = 0.8 * (9/(9+1)) = 0.72 → u1 score ≈ 0.73 > u2 0.70 → u2 must be chosen.
	now := time.Now().UnixMilli()
	g.mu.RLock()
	for _, rt := range g.runtimes {
		kv := 70.0
		if rt.ID == "u1" {
			kv = 1.0
		}
		val := kv
		rt.Metrics["kvCache"] = &scheduler.Metric{Value: &val, At: now, Source: "direct"}
	}
	g.mu.RUnlock()
	waiters := make([]*poolWaiter, 9)
	for i := range waiters {
		waiters[i] = &poolWaiter{ready: make(chan struct{})}
	}
	g.Pool.mu.Lock()
	g.Pool.states["u1"] = &poolState{initialized: true, limit: 1, effectiveLimit: 1, waiters: waiters}
	g.Pool.mu.Unlock()
	st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if st != 200 {
		t.Fatalf("request failed: %d %s", st, b)
	}
	if atomic.LoadInt32(&c1) != 0 || atomic.LoadInt32(&c2) != 1 {
		t.Fatalf("queue-aware routing should choose u2: u1=%d u2=%d", c1, c2)
	}
}
