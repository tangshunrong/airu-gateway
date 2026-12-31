package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func weightedTestGateway(t *testing.T, modelWeights map[string]any, upstreamIDs ...string) (*Gateway, string, map[string]*atomic.Int32, func()) {
	t.Helper()
	ups := make([]any, 0, len(upstreamIDs))
	counts := map[string]*atomic.Int32{}
	for _, id := range upstreamIDs {
		var c atomic.Int32
		counts[id] = &c
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(chatJSON(200))
		}))
		t.Cleanup(up.Close)
		ups = append(ups, map[string]any{
			"id": id, "name": id, "baseUrl": up.URL,
			"monitor": map[string]any{"vllmMode": "off"},
		})
	}
	modelUps := make([]any, len(upstreamIDs))
	for i, id := range upstreamIDs {
		modelUps[i] = id
	}
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"upstreams": ups,
		"models": []any{map[string]any{
			"name": "m1", "upstreams": modelUps,
			"weightedRouting": map[string]any{"enabled": true, "weights": modelWeights},
		}},
		"rateLimit": map[string]any{"enabled": false},
		"dynamicPool": map[string]any{
			"enabled": true, "perMachine": false, "minConcurrency": 4, "maxConcurrency": 32,
			"overloadConcurrency": 1, "queueTimeoutMs": 5000, "maxQueue": 100,
		},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{})
	return g, base, counts, cleanup
}

func postWeightedChat(t *testing.T, base, session string) {
	t.Helper()
	h := map[string]string{"Content-Type": "application/json"}
	if session != "" {
		h["X-Session-Id"] = session
	}
	st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", h, map[string]any{
		"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if st != 200 {
		t.Fatalf("weighted chat should succeed: %d %s", st, b)
	}
}

func TestWeightedRoutingStrictRatioGo(t *testing.T) {
	// Same X-Session-Id every time: strict weighted mode must ignore session affinity and split exactly 70/30.
	_, base, counts, cleanup := weightedTestGateway(t, map[string]any{"u1": 70, "u2": 30}, "u1", "u2")
	defer cleanup()
	for i := 0; i < 100; i++ {
		postWeightedChat(t, base, "same-session")
	}
	if got1, got2 := counts["u1"].Load(), counts["u2"].Load(); got1 != 70 || got2 != 30 {
		t.Fatalf("70/30 weights should produce exactly 70/30 over 100 requests, got u1=%d u2=%d", got1, got2)
	}
}

func TestWeightedRoutingThreeWayAndCooldownGo(t *testing.T) {
	g, base, counts, cleanup := weightedTestGateway(t, map[string]any{"u1": 5, "u2": 3, "u3": 2}, "u1", "u2", "u3")
	defer cleanup()
	for i := 0; i < 20; i++ {
		postWeightedChat(t, base, "")
	}
	if a, b, c := counts["u1"].Load(), counts["u2"].Load(), counts["u3"].Load(); a != 10 || b != 6 || c != 4 {
		t.Fatalf("5/3/2 weights should produce 10/6/4 over 20 requests, got %d/%d/%d", a, b, c)
	}
	// Let the last response's markHealthy finish before injecting cooldown state.
	time.Sleep(30 * time.Millisecond)
	// Cooling instances are skipped temporarily; remaining candidates are renormalized.
	now := int64(1) << 60
	g.mu.Lock()
	g.runtimes["u1"].CooldownUntil = now
	g.runtimes["u3"].CooldownUntil = now
	g.mu.Unlock()
	before := map[string]int32{"u1": counts["u1"].Load(), "u2": counts["u2"].Load(), "u3": counts["u3"].Load()}
	for i := 0; i < 5; i++ {
		postWeightedChat(t, base, "")
	}
	if d1, d2, d3 := counts["u1"].Load()-before["u1"], counts["u2"].Load()-before["u2"], counts["u3"].Load()-before["u3"]; d1 != 0 || d2 != 5 || d3 != 0 {
		t.Fatalf("cooling u1/u3 should route all requests to healthy u2, deltas %d/%d/%d", d1, d2, d3)
	}
}

func TestWeightedRoutingFallbackToNormalForUnweightedFallbackGo(t *testing.T) {
	// Primary weighted route u1 fails; fallback route plain-u2 (not weighted) should still serve the retry.
	var badCalls atomic.Int32
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		badCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"unavailable"}}`))
	}))
	defer bad.Close()
	var goodCalls atomic.Int32
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer good.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"upstreams": []any{
			map[string]any{"id": "u1", "name": "u1", "baseUrl": bad.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "f1", "name": "f1", "baseUrl": good.URL, "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{
			map[string]any{
				"name": "m1", "upstreams": []any{"u1"}, "fallbackModels": []any{"fb"},
				"weightedRouting": map[string]any{"enabled": true, "weights": map[string]any{"u1": 1}},
			},
			map[string]any{"name": "fb", "upstreams": []any{"f1"}},
		},
		"rateLimit": map[string]any{"enabled": false},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	h := map[string]string{"Content-Type": "application/json"}
	st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", h, map[string]any{
		"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if st != 200 || badCalls.Load() == 0 || goodCalls.Load() == 0 {
		t.Fatalf("primary weighted failure should fall back to fb: status=%d bad=%d good=%d body=%s", st, badCalls.Load(), goodCalls.Load(), fmt.Sprint(string(b)))
	}
}
