package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
)

func TestVipMatcherAndRateLimiterGo(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.VIP.Enabled = true
	cfg.VIP.Tokens = []string{"sk-vip-1", "Bearer sk-vip-2"}
	g := &Gateway{cfg: cfg}
	vm := NewVipMatcher(g)
	vm.Configure(cfg)
	mk := func(k, v string) http.Header { h := http.Header{}; h.Set(k, v); return h }
	if !vm.Match(mk("Authorization", "Bearer sk-vip-1")) || !vm.Match(mk("Authorization", "  bearer   sk-vip-1 ")) {
		t.Fatalf("Authorization Bearer VIP token should match")
	}
	if !vm.Match(mk("X-Api-Key", "sk-vip-2")) || !vm.Match(mk("X-User-Id", "sk-vip-1")) {
		t.Fatalf("x-api-key / x-user-id VIP token should match")
	}
	if vm.Match(mk("Authorization", "Bearer sk-normal")) || vm.Match(http.Header{}) {
		t.Fatalf("normal/empty should not match")
	}
	snap := vm.Snapshot()
	if snap["matched"] != int64(4) || snap["tokenCount"] != 2 || snap["enabled"] != true {
		t.Fatalf("vip snapshot wrong: %+v", snap)
	}
	js, _ := json.Marshal(snap)
	if strings.Contains(string(js), "sk-vip-1") {
		t.Fatalf("snapshot must not contain raw token")
	}
	if len(vm.hashes) != 2 {
		t.Fatalf("matcher should store hashed tokens")
	}
	cfg.VIP.Enabled = false
	vm.Configure(cfg)
	if vm.Match(mk("Authorization", "Bearer sk-vip-1")) {
		t.Fatalf("disabled VIP matcher should not match")
	}

	now := int64(1700000000000)
	// RateLimiter：VIP 跳过 RPM/日限额/单请求 Token 上限，且不计入普通额度
	{
		c := config.DefaultConfig()
		c.VIP = config.VipConfig{Enabled: true, Tokens: []string{"sk-vip-1"}, BypassRateLimit: true, BypassTokenCaps: true, PoolPriority: true, PoolReserve: 2}
		c.RateLimit.RpmPerKey = 1
		c.RateLimit.DailyRequestsPerKey = 1
		c.RateLimit.MaxPromptTokens = 5
		gw := &Gateway{cfg: c}
		rl := NewRateLimiter(gw)
		ha := mk("Authorization", "Bearer user-a")
		if lease, err := rl.Admit(ha, "1.1.1.1", AnalyzeResult{PromptTokens: 4}, now); err != nil || lease == nil {
			t.Fatalf("normal first should pass: %v", err)
		}
		if _, err := rl.Admit(ha, "1.1.1.1", AnalyzeResult{PromptTokens: 4}, now); err == nil || err.Code != "rate_limit_rpm_exceeded" {
			t.Fatalf("normal second should rpm reject: %+v", err)
		}
		hv := mk("Authorization", "Bearer sk-vip-1")
		for i := 0; i < 3; i++ {
			lease, err := rl.AdmitWithVip(hv, "1.1.1.1", AnalyzeResult{PromptTokens: 100}, now, true)
			if err != nil || lease != nil {
				t.Fatalf("VIP admit %d should bypass: lease=%v err=%v", i, lease, err)
			}
		}
		s := rl.Snapshot(now)
		totals := s["totals"].(map[string]any)
		if totals["vipBypassed"] != int64(3) || totals["allowed"] != int64(1) || totals["rejected"] != int64(1) {
			t.Fatalf("totals wrong: %+v", totals)
		}
		q := s["quotas"].(map[string]any)
		if q["dayRequests"] != int64(1) || q["dayTokens"] != int64(4) {
			t.Fatalf("VIP must not consume normal quota: %+v", q)
		}
	}
	// bypassTokenCaps=false：VIP 仍被单请求输入 Token 上限拦截
	{
		c := config.DefaultConfig()
		c.VIP = config.VipConfig{Enabled: true, Tokens: []string{"sk-vip-1"}, BypassRateLimit: true, BypassTokenCaps: false, PoolPriority: true, PoolReserve: 2}
		c.RateLimit.MaxPromptTokens = 5
		rl := NewRateLimiter(&Gateway{cfg: c})
		_, err := rl.AdmitWithVip(mk("Authorization", "Bearer sk-vip-1"), "1.1.1.1", AnalyzeResult{PromptTokens: 100}, now, true)
		if err == nil || err.Status != 400 || err.Code != "prompt_tokens_exceeded" {
			t.Fatalf("bypassTokenCaps=false should still reject: %+v", err)
		}
	}
	// bypassRateLimit=false：VIP 仍按普通限流处理
	{
		c := config.DefaultConfig()
		c.VIP = config.VipConfig{Enabled: true, Tokens: []string{"sk-vip-1"}, BypassRateLimit: false, BypassTokenCaps: true, PoolPriority: true, PoolReserve: 2}
		c.RateLimit.RpmPerKey = 1
		c.RateLimit.MaxPromptTokens = 5
		rl := NewRateLimiter(&Gateway{cfg: c})
		hv := mk("Authorization", "Bearer sk-vip-1")
		lease, err := rl.AdmitWithVip(hv, "1.1.1.1", AnalyzeResult{PromptTokens: 100}, now, true)
		if err != nil || lease == nil {
			t.Fatalf("VIP first should pass: %v", err)
		}
		_, err = rl.AdmitWithVip(hv, "1.1.1.1", AnalyzeResult{PromptTokens: 100}, now, true)
		if err == nil || err.Code != "rate_limit_rpm_exceeded" {
			t.Fatalf("bypassRateLimit=false should enforce rpm: %+v", err)
		}
	}
}

type poolAcquireRes struct {
	rel func()
	err error
}

func poolAcquireAsync(pool *DynamicPool, ctx context.Context, rt *scheduler.Runtime, cfg *config.Config, vip bool) chan poolAcquireRes {
	ch := make(chan poolAcquireRes, 1)
	go func() {
		rel, err := pool.AcquirePriority(ctx, rt, cfg, vip)
		ch <- poolAcquireRes{rel, err}
	}()
	return ch
}

func expectPoolGranted(t *testing.T, ch chan poolAcquireRes, label string) func() {
	t.Helper()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("%s unexpected error: %v", label, r.err)
		}
		return r.rel
	case <-time.After(1500 * time.Millisecond):
		t.Fatalf("%s should have been granted", label)
		return nil
	}
}

func expectPoolWaiting(t *testing.T, ch chan poolAcquireRes, label string) {
	t.Helper()
	select {
	case r := <-ch:
		t.Fatalf("%s should still wait, got rel=%v err=%v", label, r.rel != nil, r.err)
	case <-time.After(40 * time.Millisecond):
	}
}

func TestDynamicPoolVipPriorityGo(t *testing.T) {
	bg := context.Background()
	cfg := config.DefaultConfig()
	cfg.Proxy.MaxSocketsPerHost = 20
	cfg.DynamicPool = config.DynamicPoolConfig{
		Enabled: true, MinConcurrency: 1, MaxConcurrency: 1, InitialConcurrency: 1, OverloadConcurrency: 1,
		DecreaseFactor: 0.5, RecoveryIntervalMs: 10000, RecoveryStep: 0, QueueTimeoutMs: 2000, MaxQueue: 5,
		MetricPressure: false, PressureStart: 0.6,
	}
	cfg.VIP = config.VipConfig{Enabled: true, Tokens: []string{"vip"}, BypassRateLimit: true, BypassTokenCaps: true, PoolPriority: true, PoolReserve: 2}
	rt := scheduler.CreateRuntime(&config.Upstream{ID: "u1", Name: "U1", BaseURL: "http://127.0.0.1:1", Enabled: true})
	g := &Gateway{cfg: cfg, runtimes: map[string]*scheduler.Runtime{"u1": rt}}
	pool := NewDynamicPool(g)
	r1, err := pool.Acquire(bg, rt, cfg)
	if err != nil {
		t.Fatal(err)
	}
	qn1 := poolAcquireAsync(pool, bg, rt, cfg, false)
	waitUntil(t, func() bool {
		return pool.StatsWithHealth(rt, cfg, time.Now().UnixMilli(), ComputePoolHealthCap(rt, cfg, time.Now().UnixMilli()))["queued"] == 1
	}, time.Second, "normal queued")
	// VIP 使用预留槽位立即放行（active=2 / vipCap=3）
	qv1 := poolAcquireAsync(pool, bg, rt, cfg, true)
	rv1 := expectPoolGranted(t, qv1, "VIP reserve slot #1")
	rv2, err := pool.AcquirePriority(bg, rt, cfg, true)
	if err != nil {
		t.Fatalf("VIP reserve slot #2: %v", err)
	}
	qv3 := poolAcquireAsync(pool, bg, rt, cfg, true)
	qn2 := poolAcquireAsync(pool, bg, rt, cfg, false)
	waitUntil(t, func() bool {
		st := pool.StatsWithHealth(rt, cfg, time.Now().UnixMilli(), ComputePoolHealthCap(rt, cfg, time.Now().UnixMilli()))
		return st["active"] == 3 && st["normalActive"] == 1 && st["vipActive"] == 2 && st["vipCap"] == 3 && st["limit"] == 1 && st["queued"] == 3 && st["vipQueued"] == 1
	}, time.Second, "pool stats with VIP reserve")
	expectPoolWaiting(t, qv3, "VIP queued when reserve full")
	expectPoolWaiting(t, qn1, "normal queued")
	r1() // 释放普通槽位：普通请求优先补位，VIP 不可占用普通保底容量
	rn1 := expectPoolGranted(t, qn1, "normal #1 takes freed normal capacity before VIP")
	expectPoolWaiting(t, qv3, "VIP waits while normal queue non-empty")
	expectPoolWaiting(t, qn2, "normal #2 still waits")
	rn1() // 第二个普通请求继续补位
	rn2 := expectPoolGranted(t, qn2, "normal #2 takes freed normal capacity")
	expectPoolWaiting(t, qv3, "VIP still waits while normal capacity in use")
	rn2() // 普通队列清空后 VIP 才使用剩余总容量
	rv3 := expectPoolGranted(t, qv3, "VIP granted after normal queue drains")
	rv1()
	rv2()
	rv3()
	st := pool.StatsWithHealth(rt, cfg, time.Now().UnixMilli(), ComputePoolHealthCap(rt, cfg, time.Now().UnixMilli()))
	if st["active"] != 0 || st["vipActive"] != 0 || st["queued"] != 0 {
		t.Fatalf("pool should drain to zero: %+v", st)
	}
	pool.Close()

	// reserve=0：VIP 不超额，且普通排队时不抢普通容量；普通队列清空后才放行 VIP
	cfg.VIP.PoolReserve = 0
	rt2 := scheduler.CreateRuntime(&config.Upstream{ID: "u1", Name: "U1", BaseURL: "http://127.0.0.1:1", Enabled: true})
	cfg2 := *cfg
	g2 := &Gateway{cfg: &cfg2, runtimes: map[string]*scheduler.Runtime{"u1": rt2}}
	pool2 := NewDynamicPool(g2)
	r1, err = pool2.Acquire(bg, rt2, &cfg2)
	if err != nil {
		t.Fatal(err)
	}
	qn := poolAcquireAsync(pool2, bg, rt2, &cfg2, false)
	waitUntil(t, func() bool { return poolStatsQuick(pool2, rt2, &cfg2)["queued"] == 1 }, time.Second, "normal queued (reserve0)")
	qv := poolAcquireAsync(pool2, bg, rt2, &cfg2, true)
	waitUntil(t, func() bool {
		st := poolStatsQuick(pool2, rt2, &cfg2)
		return st["queued"] == 2 && st["vipQueued"] == 1
	}, time.Second, "VIP queued (reserve0)")
	st2 := poolStatsQuick(pool2, rt2, &cfg2)
	if st2["vipCap"] != 1 || st2["vipQueued"] != 1 || st2["queued"] != 2 {
		t.Fatalf("reserve0 stats wrong: %+v", st2)
	}
	r1()
	rn := expectPoolGranted(t, qn, "normal priority with reserve=0")
	expectPoolWaiting(t, qv, "VIP does not preempt normal capacity when reserve=0")
	rn()
	rv := expectPoolGranted(t, qv, "VIP after normal queue drains (reserve=0)")
	rv()
	pool2.Close()

	// VIP 过多：普通请求仍能获得普通容量；VIP 队列同样受 maxQueue 限制
	cfg3 := *cfg
	cfg3.VIP.PoolReserve = 1
	cfg3.DynamicPool.MaxQueue = 1
	rt3 := scheduler.CreateRuntime(&config.Upstream{ID: "u1", Name: "U1", BaseURL: "http://127.0.0.1:1", Enabled: true})
	g3 := &Gateway{cfg: &cfg3, runtimes: map[string]*scheduler.Runtime{"u1": rt3}}
	pool3 := NewDynamicPool(g3)
	rv1b, err := pool3.AcquirePriority(bg, rt3, &cfg3, true) // active=1
	if err != nil {
		t.Fatal(err)
	}
	rv2b, err := pool3.AcquirePriority(bg, rt3, &cfg3, true) // 无普通排队，VIP 可使用总容量 active=2
	if err != nil {
		t.Fatal(err)
	}
	qv3b := poolAcquireAsync(pool3, bg, rt3, &cfg3, true)
	waitUntil(t, func() bool { return poolStatsQuick(pool3, rt3, &cfg3)["vipQueued"] == 1 }, time.Second, "VIP queued")
	_, err = pool3.AcquirePriority(bg, rt3, &cfg3, true)
	pe, ok := err.(*PoolError)
	if !ok || pe.Code != "queue_full" || pe.HTTPStatus != 503 || !strings.Contains(pe.Message, "VIP 连接池排队已满") {
		t.Fatalf("VIP maxQueue should reject with queue_full 503, got %v", err)
	}
	qn3 := poolAcquireAsync(pool3, bg, rt3, &cfg3, false)
	waitUntil(t, func() bool { return poolStatsQuick(pool3, rt3, &cfg3)["queued"] == 2 }, time.Second, "normal queued while VIP full")
	rv1b() // VIP 释放槽位：普通请求优先补位
	rn3 := expectPoolGranted(t, qn3, "normal takes freed capacity before queued VIP")
	expectPoolWaiting(t, qv3b, "queued VIP does not preempt normal capacity")
	rn3()
	rv3b := expectPoolGranted(t, qv3b, "VIP after normal queue drains")
	rv3b()
	rv2b()
	st3 := poolStatsQuick(pool3, rt3, &cfg3)
	if st3["active"] != 0 || st3["vipActive"] != 0 || st3["queued"] != 0 {
		t.Fatalf("pool3 should drain to zero: %+v", st3)
	}
	pool3.Close()
}

func poolStatsQuick(pool *DynamicPool, rt *scheduler.Runtime, cfg *config.Config) map[string]any {
	now := time.Now().UnixMilli()
	return pool.StatsWithHealth(rt, cfg, now, ComputePoolHealthCap(rt, cfg, now))
}

func TestGatewayVIPIntegrationGo(t *testing.T) {
	var active, maxActive atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/v1/chat/completions") {
			cur := active.Add(1)
			for {
				m := maxActive.Load()
				if cur <= m || maxActive.CompareAndSwap(m, cur) {
					break
				}
			}
			defer active.Add(-1)
			body, _ := io.ReadAll(r.Body)
			var m map[string]any
			_ = json.Unmarshal(body, &m)
			if m["stream"] == true {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(200)
				fl, _ := w.(http.Flusher)
				for i := 0; i < 5; i++ {
					_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%d\"}}]}\n\n", i)
					if fl != nil {
						fl.Flush()
					}
					if i < 4 {
						time.Sleep(70 * time.Millisecond)
					}
				}
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
				if fl != nil {
					fl.Flush()
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from:A"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer up.Close()
	raw := rateReportRaw(up.URL, map[string]any{
		"enabled": true, "keyHeaders": []any{"authorization", "x-api-key", "x-user-id"}, "keyFallbackToIp": true, "windowMs": 60000,
		"rpmPerKey": 1, "rpmGlobal": 0, "tpmPerKey": 0, "tpmGlobal": 0, "concurrencyPerKey": 0, "concurrencyGlobal": 0,
		"maxPromptTokens": 9, "maxOutputTokens": 0, "dailyRequestsPerKey": 1, "dailyRequestsGlobal": 0,
		"dailyTokensPerKey": 0, "dailyTokensGlobal": 0, "monthlyRequestsPerKey": 0, "monthlyRequestsGlobal": 0,
		"monthlyTokensPerKey": 0, "monthlyTokensGlobal": 0,
	}, map[string]any{"enabled": false})
	raw["vip"] = map[string]any{
		"enabled": true, "tokens": []any{"sk-vip-1"}, "bypassRateLimit": true, "bypassTokenCaps": true,
		"poolPriority": true, "poolReserve": 1,
	}
	raw["dynamicPool"] = map[string]any{
		"enabled": true, "minConcurrency": 1, "maxConcurrency": 1, "initialConcurrency": 1, "overloadConcurrency": 1,
		"decreaseFactor": 0.5, "recoveryIntervalMs": 10000, "recoveryStep": 0, "queueTimeoutMs": 3000, "maxQueue": 5,
		"metricPressure": false, "pressureStart": 0.6,
	}
	g := startRateReportGateway(t, raw)
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	post := func(headers map[string]string, body map[string]any) (int, http.Header, []byte) {
		h := map[string]string{"Content-Type": "application/json"}
		for k, v := range headers {
			h[k] = v
		}
		return doHTTP(t, "POST", base+"/v1/chat/completions", h, body)
	}
	normalBody := map[string]any{"model": "llama-3-8b", "messages": []any{map[string]any{"role": "user", "content": strings.Repeat("a", 20)}}}
	vipLongBody := map[string]any{"model": "llama-3-8b", "messages": []any{map[string]any{"role": "user", "content": strings.Repeat("a", 200)}}}
	if st, _, body := post(map[string]string{"Authorization": "Bearer user-a"}, normalBody); st != 200 {
		t.Fatalf("normal first failed: %d %s", st, body)
	}
	st, _, body := post(map[string]string{"Authorization": "Bearer user-a"}, normalBody)
	if st != 429 || decodeErrCode(t, body) != "rate_limit_rpm_exceeded" {
		t.Fatalf("normal second should rpm reject: %d %s", st, body)
	}
	for i, hdr := range []map[string]string{
		{"Authorization": "Bearer sk-vip-1"}, {"X-Api-Key": "sk-vip-1"}, {"Authorization": "Bearer sk-vip-1"},
	} {
		if st, _, body := post(hdr, vipLongBody); st != 200 {
			t.Fatalf("VIP request %d should pass (bypass rate/token caps/quota): %d %s", i, st, body)
		}
	}
	ov := g.buildSnapshot()
	vipSnap := ov["vip"].(map[string]any)
	if vipSnap["enabled"] != true || numAny(vipSnap["tokenCount"]) != 1 || numAny(vipSnap["matched"]) < 3 ||
		vipSnap["bypassRateLimit"] != true || vipSnap["bypassTokenCaps"] != true || vipSnap["poolPriority"] != true || numAny(vipSnap["poolReserve"]) != 1 {
		t.Fatalf("overview vip wrong: %+v", vipSnap)
	}
	rl := ov["rateLimit"].(map[string]any)
	totals := rl["totals"].(map[string]any)
	if numAny(totals["vipBypassed"]) < 3 || numAny(totals["allowed"]) != 1 || numAny(totals["rejected"]) != 1 {
		t.Fatalf("rateLimit totals wrong: %+v", totals)
	}
	quotas := rl["quotas"].(map[string]any)
	if numAny(quotas["dayRequests"]) != 1 || numAny(quotas["dayTokens"]) != 14 {
		t.Fatalf("VIP must not consume normal quota: %+v", quotas)
	}
	routeLogs := g.Logger.Query(loggerQueryOptions("", "route", "llama-3-8b", "", "", "", 50)).Logs
	vipLogs := 0
	vipLogText := false
	for _, l := range routeLogs {
		if v, _ := l.Extra["vip"].(bool); v {
			vipLogs++
			if strings.Contains(l.Text, "VIP=是") {
				vipLogText = true
			}
		}
	}
	if vipLogs < 3 || !vipLogText {
		t.Fatalf("VIP route logs wrong: count=%d textFlag=%v", vipLogs, vipLogText)
	}
	logJSON, _ := json.Marshal(routeLogs)
	if strings.Contains(string(logJSON), "sk-vip-1") {
		t.Fatalf("logs must not contain VIP token")
	}

	// 动态连接池：普通请求占满唯一普通槽位时，VIP 用预留槽位（vipCap=2）立即放行
	type res struct {
		st   int
		body []byte
	}
	runStream := func(headers map[string]string, body map[string]any) chan res {
		ch := make(chan res, 1)
		go func() {
			s, _, b := post(headers, body)
			ch <- res{s, b}
		}()
		return ch
	}
	normalStream := map[string]any{"model": "llama-3-8b", "stream": true, "messages": []any{map[string]any{"role": "user", "content": strings.Repeat("a", 20)}}}
	vipStream := map[string]any{"model": "llama-3-8b", "stream": true, "messages": []any{map[string]any{"role": "user", "content": strings.Repeat("a", 200)}}}
	normCh := runStream(map[string]string{"Authorization": "Bearer user-b"}, normalStream)
	waitUntil(t, func() bool { return active.Load() == 1 }, 2*time.Second, "normal stream occupies slot")
	vipCh := runStream(map[string]string{"Authorization": "Bearer sk-vip-1"}, vipStream)
	waitUntil(t, func() bool { return active.Load() == 2 }, 1500*time.Millisecond, "VIP admitted via reserved pool slot")
	nr := <-normCh
	vr := <-vipCh
	if nr.st != 200 || !strings.Contains(string(nr.body), "[DONE]") {
		t.Fatalf("normal stream failed: %d %s", nr.st, nr.body)
	}
	if vr.st != 200 || !strings.Contains(string(vr.body), "[DONE]") {
		t.Fatalf("VIP stream failed: %d %s", vr.st, vr.body)
	}
	if maxActive.Load() < 2 {
		t.Fatalf("VIP should bypass normal pool limit concurrently, maxActive=%d", maxActive.Load())
	}
	ups := g.buildSnapshot()["upstreams"].([]map[string]any)
	var pool map[string]any
	for _, u := range ups {
		if u["id"] == "ua" {
			pool = u["pool"].(map[string]any)
		}
	}
	if pool == nil || numAny(pool["limit"]) != 1 || numAny(pool["vipCap"]) != 2 || numAny(pool["active"]) != 0 || numAny(pool["vipActive"]) != 0 || numAny(pool["queued"]) != 0 {
		t.Fatalf("pool snapshot wrong: %+v", pool)
	}
}
