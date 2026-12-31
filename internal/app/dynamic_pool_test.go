package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
)

func waitUntil(t *testing.T, fn func() bool, timeout time.Duration, label string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", label)
}

func poolMetricRt(values map[string]float64, at int64) *scheduler.Runtime {
	rt := scheduler.CreateRuntime(&config.Upstream{ID: "u", Name: "U", Enabled: true})
	for k, v := range values {
		vv := v
		rt.Metrics[k] = &scheduler.Metric{Value: &vv, At: at, Source: "direct"}
	}
	return rt
}

func TestComputePoolHealthCap(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Proxy.MaxSocketsPerHost = 100
	cfg.DynamicPool.MaxConcurrency = 0
	cfg.DynamicPool.MinConcurrency = 4
	cfg.DynamicPool.OverloadConcurrency = 1
	cfg.DynamicPool.PressureStart = 0.6
	lim := poolLimits(cfg)
	if lim.max != 100 || lim.min != 4 || lim.overloadCap != 1 {
		t.Fatalf("pool limits wrong: %+v", lim)
	}
	now := time.Now().UnixMilli()
	at := now - 100
	// 无指标 → 最大上限
	h := ComputePoolHealthCap(poolMetricRt(nil, at), cfg, now)
	if h.cap != 100 || h.pressure != 0 {
		t.Fatalf("no metrics should cap max: %+v", h)
	}
	// 低于压力起始比例（kv 54% / 阈值 90% = 0.6）不收缩
	h = ComputePoolHealthCap(poolMetricRt(map[string]float64{"kvCache": 54}, at), cfg, now)
	if h.cap != 100 {
		t.Fatalf("below pressure start should be 100, got %d", h.cap)
	}
	// 压力 0.5（kv 72/90=0.8）→ 线性收缩到 52
	h = ComputePoolHealthCap(poolMetricRt(map[string]float64{"kvCache": 72}, at), cfg, now)
	if math.Abs(h.pressure-0.5) > 1e-9 || h.cap != 52 {
		t.Fatalf("kv 72 expected cap 52 pressure 0.5, got cap=%d pressure=%v", h.cap, h.pressure)
	}
	// 排队 waiting 1.8/阈值 2=0.9 → 压力 0.75 → 28
	h = ComputePoolHealthCap(poolMetricRt(map[string]float64{"waiting": 1.8}, at), cfg, now)
	if math.Abs(h.pressure-0.75) > 1e-9 || h.cap != 28 {
		t.Fatalf("waiting 1.8 expected cap 28 pressure 0.75, got cap=%d pressure=%v", h.cap, h.pressure)
	}
	// 运行中 running 26/满值 32 → 压力约 0.53125 → cap 约 49
	h = ComputePoolHealthCap(poolMetricRt(map[string]float64{"running": 26}, at), cfg, now)
	if !(h.cap < 100 && h.cap >= 4) {
		t.Fatalf("running 26 should shrink: %+v", h)
	}
	// 在途 Token 达到容量 → 压力 1 → 最小上限
	rtTok := poolMetricRt(nil, at)
	rtTok.InflightTokens = int(cfg.Scheduler.InflightTokenCapacity)
	h = ComputePoolHealthCap(rtTok, cfg, now)
	if h.cap != 4 {
		t.Fatalf("inflight tokens full should cap min 4, got %d", h.cap)
	}
	// 越过过载阈值（KV 90）→ 重载上限 1
	h = ComputePoolHealthCap(poolMetricRt(map[string]float64{"kvCache": 90}, at), cfg, now)
	if !h.overloaded || h.cap != 1 {
		t.Fatalf("kv 90 should overload cap 1: %+v", h)
	}
	// 冷却 → 重载上限 1
	rtCool := poolMetricRt(nil, at)
	rtCool.CooldownUntil = now + 3000
	h = ComputePoolHealthCap(rtCool, cfg, now)
	if !h.cooling || h.cap != 1 {
		t.Fatalf("cooling should cap 1: %+v", h)
	}
	// 关闭 metricPressure → 只看过载/冷却，其余为最大上限
	cfgNoPressure := *cfg
	cfgNoPressure.DynamicPool.MetricPressure = false
	h = ComputePoolHealthCap(poolMetricRt(map[string]float64{"kvCache": 72}, at), &cfgNoPressure, now)
	if h.cap != 100 {
		t.Fatalf("metricPressure off should cap max, got %d", h.cap)
	}
}

func poolUnitConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Proxy.MaxSocketsPerHost = 20
	cfg.DynamicPool.Enabled = true
	cfg.DynamicPool.MinConcurrency = 1
	cfg.DynamicPool.MaxConcurrency = 3
	cfg.DynamicPool.InitialConcurrency = 3
	cfg.DynamicPool.OverloadConcurrency = 1
	cfg.DynamicPool.DecreaseFactor = 0.5
	cfg.DynamicPool.RecoveryIntervalMs = 1000
	cfg.DynamicPool.RecoveryStep = 1
	cfg.DynamicPool.QueueTimeoutMs = 100
	cfg.DynamicPool.MaxQueue = 2
	cfg.DynamicPool.MetricPressure = false
	return cfg
}

type acquireResult struct {
	rel func()
	err error
}

func TestDynamicPoolSlotsQueueFailureRecovery(t *testing.T) {
	cfg := poolUnitConfig()
	rt := scheduler.CreateRuntime(&config.Upstream{ID: "u1", Name: "U1", Enabled: true})
	g := &Gateway{cfg: cfg, runtimes: map[string]*scheduler.Runtime{"u1": rt}}
	pool := NewDynamicPool(g)
	bg := context.Background()
	now := time.Now().UnixMilli()

	r1, err := pool.Acquire(bg, rt, cfg)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	r2, err := pool.Acquire(bg, rt, cfg)
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}
	r3, err := pool.Acquire(bg, rt, cfg)
	if err != nil {
		t.Fatalf("acquire 3: %v", err)
	}
	st := pool.Stats(rt, cfg, now)
	if st["active"] != 3 || st["limit"] != 3 {
		t.Fatalf("3 acquires stats wrong: %+v", st)
	}

	// 队列最多 2 个：第 4、5 个排队，第 6 个立即 queue_full
	// 先等 q1 确实入队再启动 q2，确保 q1 是队首（避免两个 goroutine 调度顺序导致断言不稳定）
	ch1 := make(chan acquireResult, 1)
	ch2 := make(chan acquireResult, 1)
	go func() { rel, err := pool.Acquire(bg, rt, cfg); ch1 <- acquireResult{rel, err} }()
	waitUntil(t, func() bool {
		s := pool.Stats(rt, cfg, time.Now().UnixMilli())
		return s["queued"] == 1
	}, 500*time.Millisecond, "first queued")
	go func() { rel, err := pool.Acquire(bg, rt, cfg); ch2 <- acquireResult{rel, err} }()
	waitUntil(t, func() bool {
		s := pool.Stats(rt, cfg, time.Now().UnixMilli())
		return s["queued"] == 2
	}, 500*time.Millisecond, "two queued")
	_, err = pool.Acquire(bg, rt, cfg)
	pe, ok := err.(*PoolError)
	if !ok || pe.Code != "queue_full" || pe.HTTPStatus != 503 {
		t.Fatalf("6th acquire should queue_full 503, got %v", err)
	}
	st = pool.Stats(rt, cfg, time.Now().UnixMilli())
	if st["queued"] != 2 {
		t.Fatalf("queued should be 2: %+v", st)
	}

	// 释放一个槽位 → 队首 q1 按 FIFO 获得
	r1()
	var q1 acquireResult
	select {
	case q1 = <-ch1:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("queue head not granted after release")
	}
	if q1.err != nil {
		t.Fatalf("q1 acquire error: %v", q1.err)
	}
	st = pool.Stats(rt, cfg, time.Now().UnixMilli())
	if st["active"] != 3 || st["queued"] != 1 {
		t.Fatalf("after release stats wrong: %+v", st)
	}
	r2()
	r3()
	var q2 acquireResult
	select {
	case q2 = <-ch2:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("queue second not granted after releases")
	}
	if q2.err != nil {
		t.Fatalf("q2 acquire error: %v", q2.err)
	}
	q1.rel()
	q2.rel()
	st = pool.Stats(rt, cfg, time.Now().UnixMilli())
	if st["active"] != 0 {
		t.Fatalf("active should be 0 after releases: %+v", st)
	}

	// 队列超时
	hold1, _ := pool.Acquire(bg, rt, cfg)
	hold2, _ := pool.Acquire(bg, rt, cfg)
	hold3, _ := pool.Acquire(bg, rt, cfg)
	_, err = pool.Acquire(bg, rt, cfg)
	pe, ok = err.(*PoolError)
	if !ok || pe.Code != "queue_timeout" || pe.HTTPStatus != 504 {
		t.Fatalf("expected queue_timeout 504, got %v", err)
	}

	// context 取消排队
	ctx, cancel := context.WithCancel(bg)
	chAbort := make(chan acquireResult, 1)
	go func() { rel, err := pool.Acquire(ctx, rt, cfg); chAbort <- acquireResult{rel, err} }()
	waitUntil(t, func() bool {
		s := pool.Stats(rt, cfg, time.Now().UnixMilli())
		return s["queued"] == 1
	}, 500*time.Millisecond, "queued for abort")
	cancel()
	var ab acquireResult
	select {
	case ab = <-chAbort:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("aborted waiter did not return")
	}
	pe, ok = ab.err.(*PoolError)
	if !ok || pe.Code != "aborted" || pe.HTTPStatus != 499 {
		t.Fatalf("expected aborted 499, got %v", ab.err)
	}
	hold1()
	hold2()
	hold3()

	// 热更新关闭：放行所有排队者（空释放）
	holdA, _ := pool.Acquire(bg, rt, cfg)
	holdB, _ := pool.Acquire(bg, rt, cfg)
	holdC, _ := pool.Acquire(bg, rt, cfg)
	chDisable := make(chan acquireResult, 1)
	go func() { rel, err := pool.Acquire(bg, rt, cfg); chDisable <- acquireResult{rel, err} }()
	waitUntil(t, func() bool {
		s := pool.Stats(rt, cfg, time.Now().UnixMilli())
		return s["queued"] == 1
	}, 500*time.Millisecond, "queued for disable")
	cfgOff := *cfg
	cfgOff.DynamicPool.Enabled = false
	g.cfg = &cfgOff
	pool.Configure(&cfgOff)
	var dis acquireResult
	select {
	case dis = <-chDisable:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("disable should release queued waiter")
	}
	if dis.err != nil {
		t.Fatalf("disabled waiter should succeed with noop release: %v", dis.err)
	}
	dis.rel()
	holdA()
	holdB()
	holdC()
	g.cfg = cfg
	pool.Configure(cfg)

	// 失败下调：3 → 1（floor(3*0.5)=1）；随后按时间恢复 1 → 2
	before, after, changed := pool.OnFailure(rt)
	if before != 3 || after != 1 || !changed {
		t.Fatalf("onFailure expected 3->1 changed, got before=%d after=%d changed=%v", before, after, changed)
	}
	st2 := pool.Stats(rt, cfg, time.Now().UnixMilli()+1000)
	if st2["adaptiveLimit"] != 2 || st2["limit"] != 2 {
		t.Fatalf("recovery expected adaptive=2 limit=2, got %+v", st2)
	}
	pool.Close()
}

// ---------------- 集成测试 ----------------

func poolRawConfig(upURL string, dp map[string]any, extra map[string]any) map[string]any {
	raw := map[string]any{
		"collector":   map[string]any{"directIntervalMs": 250, "directTimeoutMs": 500, "promIntervalMs": 500, "promQueryTimeoutMs": 500, "staleAfterMs": 2600},
		"logging":     map[string]any{"ringSize": 1000, "stdout": false, "flushIntervalMs": 60, "maxStreamClients": 10},
		"affinity":    map[string]any{"enabled": false},
		"dynamicPool": dp,
		"upstreams":   []any{map[string]any{"id": "ua", "name": "A", "baseUrl": upURL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":      []any{map[string]any{"name": "llama-3-8b", "upstreams": []any{"ua"}}},
	}
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}

func startPoolGateway(t *testing.T, raw map[string]any) *Gateway {
	t.Helper()
	cfg, err := config.NormalizeConfig(raw)
	if err != nil {
		t.Fatalf("normalize config: %v", err)
	}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	g := NewGateway(Options{AuthDisabled: true, ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = g.Stop("test", 0, 200*time.Millisecond)
	})
	return g
}

var poolHTTPClient = &http.Client{Timeout: 10 * time.Second}

func poolPost(url string, body map[string]any) (int, []byte, error) {
	b, _ := json.Marshal(body)
	resp, err := poolHTTPClient.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, nil
}

func poolChatBody(stream bool) map[string]any {
	return map[string]any{
		"model": "llama-3-8b", "stream": stream,
		"messages": []any{map[string]any{"role": "user", "content": "你好"}},
	}
}

func trackActive(active, maxActive *atomic.Int32) func() {
	cur := active.Add(1)
	for {
		m := maxActive.Load()
		if cur <= m || maxActive.CompareAndSwap(m, cur) {
			break
		}
	}
	return func() { active.Add(-1) }
}

func sseUpstream(w http.ResponseWriter, delayed bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	fl, _ := w.(http.Flusher)
	chunks := []string{"1", "2", "3"}
	for _, chunk := range chunks {
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%s\"}}]}\n\n", chunk)
		if fl != nil {
			fl.Flush()
		}
		if delayed {
			time.Sleep(80 * time.Millisecond)
		}
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if fl != nil {
		fl.Flush()
	}
}

func upstreamPoolOf(t *testing.T, g *Gateway) map[string]any {
	t.Helper()
	ov := g.buildSnapshot()
	list, ok := ov["upstreams"].([]map[string]any)
	if !ok {
		t.Fatalf("snapshot upstreams shape wrong: %T", ov["upstreams"])
	}
	for _, u := range list {
		if u["id"] == "ua" {
			p, ok := u["pool"].(map[string]any)
			if !ok {
				t.Fatalf("pool snapshot missing or wrong type: %T", u["pool"])
			}
			return p
		}
	}
	t.Fatalf("upstream ua not found in snapshot")
	return nil
}

func TestDynamicPoolIntegrationMetricOverload(t *testing.T) {
	var active, maxActive atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/metrics") {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			_, _ = w.Write([]byte("# TYPE vllm:num_requests_running gauge\nvllm:num_requests_running{model_name=\"m\"} 1\n" +
				"# TYPE vllm:num_requests_waiting gauge\nvllm:num_requests_waiting{model_name=\"m\"} 0\n" +
				"# TYPE vllm:kv_cache_usage_perc gauge\nvllm:kv_cache_usage_perc{model_name=\"m\"} 0.95\n"))
			return
		}
		if r.Method == "POST" && strings.Contains(r.URL.Path, "/v1/chat/completions") {
			done := trackActive(&active, &maxActive)
			defer done()
			sseUpstream(w, true)
			return
		}
		w.WriteHeader(404)
	}))
	defer up.Close()
	raw := poolRawConfig(up.URL, map[string]any{
		"enabled": true, "minConcurrency": 1, "maxConcurrency": 3, "initialConcurrency": 3,
		"overloadConcurrency": 1, "decreaseFactor": 0.5, "recoveryIntervalMs": 10000, "recoveryStep": 0,
		"queueTimeoutMs": 2000, "maxQueue": 10, "metricPressure": true, "pressureStart": 0.6,
	}, nil)
	raw["upstreams"] = []any{map[string]any{"id": "ua", "name": "A", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "direct"}}}
	g := startPoolGateway(t, raw)
	waitUntil(t, func() bool {
		g.mu.RLock()
		defer g.mu.RUnlock()
		rt := g.runtimes["ua"]
		if rt == nil {
			return false
		}
		m := rt.Metrics["kvCache"]
		return m != nil && m.Value != nil && *m.Value == 95
	}, 5*time.Second, "kv overload metric")

	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	type res struct {
		status int
		body   []byte
		err    error
	}
	ch := make(chan res, 2)
	for i := 0; i < 2; i++ {
		go func() {
			status, body, err := poolPost(base+"/v1/chat/completions", poolChatBody(true))
			ch <- res{status, body, err}
		}()
	}
	for i := 0; i < 2; i++ {
		r := <-ch
		if r.err != nil || r.status != 200 || !strings.Contains(string(r.body), "[DONE]") {
			t.Fatalf("concurrent request failed: status=%d err=%v body=%s", r.status, r.err, r.body)
		}
	}
	if maxActive.Load() != 1 {
		t.Fatalf("KV 95%% overload should cap in-flight to 1, maxActive=%d", maxActive.Load())
	}
	if active.Load() != 0 {
		t.Fatalf("active upstream requests should return to 0, got %d", active.Load())
	}
	pool := upstreamPoolOf(t, g)
	if pool["enabled"] != true || pool["max"] != 3 || pool["limit"] != 1 || pool["healthCap"] != 1 ||
		pool["overloaded"] != true || pool["active"] != 0 || pool["queued"] != 0 {
		t.Fatalf("pool snapshot wrong after overload: %+v", pool)
	}
}

func TestDynamicPoolIntegrationQueueTimeout(t *testing.T) {
	var active, maxActive atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		done := trackActive(&active, &maxActive)
		defer done()
		if r.Method == "POST" && strings.Contains(r.URL.Path, "/v1/chat/completions") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			fl, _ := w.(http.Flusher)
			for _, chunk := range []string{"1", "2", "3", "4"} {
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%s\"}}]}\n\n", chunk)
				if fl != nil {
					fl.Flush()
				}
				time.Sleep(70 * time.Millisecond)
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if fl != nil {
				fl.Flush()
			}
			return
		}
		w.WriteHeader(404)
	}))
	defer up.Close()
	raw := poolRawConfig(up.URL, map[string]any{
		"enabled": true, "minConcurrency": 1, "maxConcurrency": 1, "initialConcurrency": 1,
		"overloadConcurrency": 1, "metricPressure": false, "queueTimeoutMs": 100, "maxQueue": 5,
		"recoveryIntervalMs": 10000, "recoveryStep": 0,
	}, map[string]any{"scheduler": map[string]any{"maxAttempts": 1}})
	g := startPoolGateway(t, raw)
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)

	firstCh := make(chan struct {
		status int
		body   []byte
		err    error
	}, 1)
	go func() {
		status, body, err := poolPost(base+"/v1/chat/completions", poolChatBody(true))
		firstCh <- struct {
			status int
			body   []byte
			err    error
		}{status, body, err}
	}()
	waitUntil(t, func() bool { return active.Load() == 1 }, 3*time.Second, "first request active")

	status, body, err := poolPost(base+"/v1/chat/completions", poolChatBody(true))
	if err != nil {
		t.Fatalf("second request error: %v", err)
	}
	if status != 504 {
		t.Fatalf("second request should 504 pool_queue_timeout, got %d %s", status, body)
	}
	var errBody struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &errBody)
	if errBody.Error.Code != "pool_queue_timeout" {
		t.Fatalf("expected error code pool_queue_timeout, got %s", body)
	}
	first := <-firstCh
	if first.err != nil || first.status != 200 || !strings.Contains(string(first.body), "[DONE]") {
		t.Fatalf("first request should succeed: status=%d err=%v body=%s", first.status, first.err, first.body)
	}
	if maxActive.Load() != 1 {
		t.Fatalf("max active upstream should be 1, got %d", maxActive.Load())
	}
	pool := upstreamPoolOf(t, g)
	if pool["limit"] != 1 || pool["active"] != 0 || pool["queued"] != 0 {
		t.Fatalf("pool snapshot wrong after timeout: %+v", pool)
	}
	logs := g.Logger.Query(loggerQueryOptions("", "", "", "", "连接池", "", 200)).Logs
	found := false
	for _, l := range logs {
		if strings.Contains(l.Text, "[连接池]") && strings.Contains(l.Text, "排队超时") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected [连接池] queue timeout log, got %d logs", len(logs))
	}
}

func TestDynamicPoolIntegrationFailureDecreaseRecovery(t *testing.T) {
	var failOnce atomic.Bool
	failOnce.Store(true)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.Contains(r.URL.Path, "/v1/chat/completions") {
			if failOnce.CompareAndSwap(true, false) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(503)
				_, _ = w.Write([]byte(`{"error":{"message":"A overloaded"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer up.Close()
	raw := poolRawConfig(up.URL, map[string]any{
		"enabled": true, "minConcurrency": 1, "maxConcurrency": 10, "initialConcurrency": 10,
		"overloadConcurrency": 1, "decreaseFactor": 0.5, "recoveryIntervalMs": 1000, "recoveryStep": 1,
		"queueTimeoutMs": 500, "maxQueue": 5, "metricPressure": false,
	}, map[string]any{"scheduler": map[string]any{"maxAttempts": 1, "failureCooldownMs": 20}})
	g := startPoolGateway(t, raw)
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)

	status, body, err := poolPost(base+"/v1/chat/completions", poolChatBody(false))
	if err != nil || status != 503 {
		t.Fatalf("first request expected 503, got status=%d err=%v body=%s", status, err, body)
	}
	waitUntil(t, func() bool {
		g.mu.RLock()
		defer g.mu.RUnlock()
		rt := g.runtimes["ua"]
		return rt != nil && time.Now().UnixMilli() >= rt.CooldownUntil+5
	}, 2*time.Second, "cooldown expired")
	pool := upstreamPoolOf(t, g)
	if pool["max"] != 10 || pool["adaptiveLimit"] != 5 || pool["limit"] != 5 || pool["lastDecreaseReason"] != "upstream_failure" {
		t.Fatalf("pool snapshot after failure wrong: %+v", pool)
	}

	// 模拟时间推进：每 recoveryIntervalMs 恢复 recoveryStep 个并发槽位
	g.Pool.mu.Lock()
	st := g.Pool.states["ua"]
	if st == nil {
		g.Pool.mu.Unlock()
		t.Fatalf("pool state for ua missing")
	}
	st.lastAdjustAt = time.Now().UnixMilli() - 1200
	g.Pool.mu.Unlock()
	pool = upstreamPoolOf(t, g)
	adaptive, _ := pool["adaptiveLimit"].(int)
	if adaptive < 6 || adaptive > 10 {
		t.Fatalf("adaptiveLimit after recovery should be 6..10, got %+v", pool)
	}
	if pool["limit"] != pool["adaptiveLimit"] {
		t.Fatalf("limit should equal adaptive after recovery: %+v", pool)
	}

	// 恢复后请求正常放行且不再下调
	status, body, err = poolPost(base+"/v1/chat/completions", poolChatBody(false))
	if err != nil || status != 200 {
		t.Fatalf("recovered request expected 200, got status=%d err=%v body=%s", status, err, body)
	}
	waitUntil(t, func() bool {
		p := upstreamPoolOf(t, g)
		a, _ := p["active"].(int)
		return a == 0
	}, time.Second, "pool active slot released")
	pool = upstreamPoolOf(t, g)
	adaptive, _ = pool["adaptiveLimit"].(int)
	if adaptive < 6 || pool["active"] != 0 {
		t.Fatalf("pool snapshot after recovered request wrong: %+v", pool)
	}
}
