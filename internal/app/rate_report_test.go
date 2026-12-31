package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func floatPtr(v float64) *float64 { return &v }

func rateTestGateway(rl config.RateLimitConfig) (*Gateway, *RateLimiter) {
	cfg := config.DefaultConfig()
	cfg.RateLimit = rl
	g := &Gateway{cfg: cfg}
	return g, NewRateLimiter(g)
}

func TestRateLimiterScopes(t *testing.T) {
	now := int64(1700000000000)
	info := func(prompt int, maxTok *float64) AnalyzeResult {
		return AnalyzeResult{PromptTokens: prompt, MaxTokens: maxTok}
	}
	base := config.DefaultRateLimit()

	// Authorization Bearer 前缀去掉、优先级高于 x-user-id、RPM
	{
		rlCfg := base
		rlCfg.KeyHeaders = []string{"authorization", "x-user-id"}
		rlCfg.RpmPerKey = 1
		_, rl := rateTestGateway(rlCfg)
		h := http.Header{}
		h.Set("Authorization", "Bearer sk-1")
		h.Set("X-User-Id", "u1")
		lease, rerr := rl.Admit(h, "1.1.1.1", info(10, nil), now)
		if rerr != nil || lease == nil || len(lease.keyID) != 8 {
			t.Fatalf("first admit should pass: lease=%v err=%v", lease, rerr)
		}
		h2 := http.Header{}
		h2.Set("Authorization", "  bearer   sk-1  ")
		_, rerr = rl.Admit(h2, "2.2.2.2", info(10, nil), now)
		if rerr == nil || rerr.Code != "rate_limit_rpm_exceeded" || rerr.Scope != "rpmKey" || rerr.Status != 429 || rerr.Type != "rate_limit_error" || rerr.RetryAfter < 1 || !rerr.HasLimit || rerr.Limit != 1 || !rerr.HasReset {
			t.Fatalf("second same token should rpm reject: %+v", rerr)
		}
		snap := rl.Snapshot(now)
		totals := snap["totals"].(map[string]any)
		if totals["allowed"] != int64(1) || totals["rejected"] != int64(1) {
			t.Fatalf("snapshot totals wrong: %+v", totals)
		}
		scopes := totals["rejectedByScope"].(map[string]int64)
		if scopes["rpmKey"] != 1 {
			t.Fatalf("scope count wrong: %+v", scopes)
		}
		if snap["activeRequests"] != int64(1) || snap["activeKeys"] != int64(1) {
			t.Fatalf("snapshot active wrong: %+v", snap)
		}
		h3 := http.Header{}
		h3.Set("Authorization", "Bearer sk-2")
		lease2, rerr := rl.Admit(h3, "1.1.1.1", info(10, nil), now)
		if rerr != nil {
			t.Fatalf("other token should pass: %v", rerr)
		}
		rl.Release(lease, 3, now)
		_, rerr = rl.Admit(h, "1.1.1.1", info(10, nil), now+1000)
		if rerr == nil || rerr.Code != "rate_limit_rpm_exceeded" {
			t.Fatalf("same key in window should reject: %+v", rerr)
		}
		lease3, rerr := rl.Admit(h, "1.1.1.1", info(10, nil), now+60000)
		if rerr != nil {
			t.Fatalf("next window should pass: %v", rerr)
		}
		if snap2 := rl.Snapshot(now + 60000); snap2["windowTokens"] != int64(10) {
			t.Fatalf("new window tokens should reset and count current: %+v", snap2["windowTokens"])
		}
		rl.Release(lease2, 0, now)
		rl.Release(lease3, 0, now+60000)
	}

	// 全局 RPM
	{
		rlCfg := base
		rlCfg.RpmGlobal = 2
		_, rl := rateTestGateway(rlCfg)
		for _, u := range []string{"a", "b"} {
			h := http.Header{}
			h.Set("X-User-Id", u)
			if _, rerr := rl.Admit(h, "1.1.1.1", info(10, nil), now); rerr != nil {
				t.Fatalf("global rpm user %s should pass: %v", u, rerr)
			}
		}
		h := http.Header{}
		h.Set("X-User-Id", "c")
		_, rerr := rl.Admit(h, "1.1.1.1", info(10, nil), now)
		if rerr == nil || rerr.Code != "rate_limit_global_rpm_exceeded" || rerr.Scope != "rpmGlobal" {
			t.Fatalf("expected global rpm reject: %+v", rerr)
		}
	}

	// 并发：每 key 与全局
	{
		rlCfg := base
		rlCfg.ConcurrencyPerKey = 1
		rlCfg.ConcurrencyGlobal = 2
		_, rl := rateTestGateway(rlCfg)
		mkHeader := func(u string) http.Header { h := http.Header{}; h.Set("X-User-Id", u); return h }
		a1, rerr := rl.Admit(mkHeader("a"), "1.1.1.1", info(10, nil), now)
		if rerr != nil {
			t.Fatal(rerr)
		}
		_, rerr = rl.Admit(mkHeader("a"), "1.1.1.1", info(10, nil), now)
		if rerr == nil || rerr.Code != "rate_limit_concurrency_exceeded" || rerr.Scope != "concurrencyKey" || rerr.RetryAfter != 1 {
			t.Fatalf("expected key concurrency reject: %+v", rerr)
		}
		if _, rerr = rl.Admit(mkHeader("b"), "1.1.1.1", info(10, nil), now); rerr != nil {
			t.Fatal(rerr)
		}
		_, rerr = rl.Admit(mkHeader("c"), "1.1.1.1", info(10, nil), now)
		if rerr == nil || rerr.Code != "rate_limit_global_concurrency_exceeded" || rerr.Scope != "concurrencyGlobal" {
			t.Fatalf("expected global concurrency reject: %+v", rerr)
		}
		rl.Release(a1, 0, now)
		if _, rerr = rl.Admit(mkHeader("a"), "1.1.1.1", info(10, nil), now); rerr != nil {
			t.Fatalf("after release should pass: %v", rerr)
		}
		snap := rl.Snapshot(now)
		if snap["activeRequests"] != int64(2) || snap["activeKeys"] != int64(2) || snap["activeKeyRequests"] != int64(2) {
			t.Fatalf("active snapshot wrong: %+v", snap)
		}
	}

	// 每 key TPM：输入预扣，输出完成补记，跨窗口重置
	{
		rlCfg := base
		rlCfg.TpmPerKey = 25
		_, rl := rateTestGateway(rlCfg)
		h := http.Header{}
		h.Set("X-User-Id", "a")
		a, rerr := rl.Admit(h, "1.1.1.1", info(10, nil), now)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if _, rerr = rl.Admit(h, "1.1.1.1", info(10, nil), now); rerr != nil {
			t.Fatal(rerr)
		}
		if rl.Snapshot(now)["windowTokens"] != int64(20) {
			t.Fatalf("tokens should be 20")
		}
		rl.Release(a, 10, now)
		if rl.Snapshot(now)["windowTokens"] != int64(30) {
			t.Fatalf("tokens should be 30 after output settle")
		}
		_, rerr = rl.Admit(h, "1.1.1.1", info(1, nil), now)
		if rerr == nil || rerr.Code != "rate_limit_tpm_exceeded" || rerr.Scope != "tpmKey" || rerr.Limit != 25 {
			t.Fatalf("expected tpm reject: %+v", rerr)
		}
		if _, rerr = rl.Admit(h, "1.1.1.1", info(10, nil), now+60000); rerr != nil {
			t.Fatalf("next window tpm should pass: %v", rerr)
		}
		if rl.Snapshot(now + 60000)["windowTokens"] != int64(10) {
			t.Fatalf("next window tokens should be 10")
		}
	}

	// 全局 TPM
	{
		rlCfg := base
		rlCfg.TpmGlobal = 15
		_, rl := rateTestGateway(rlCfg)
		ha := http.Header{}
		ha.Set("X-User-Id", "a")
		if _, rerr := rl.Admit(ha, "1.1.1.1", info(10, nil), now); rerr != nil {
			t.Fatal(rerr)
		}
		hb := http.Header{}
		hb.Set("X-User-Id", "b")
		_, rerr := rl.Admit(hb, "1.1.1.1", info(6, nil), now)
		if rerr == nil || rerr.Code != "rate_limit_global_tpm_exceeded" || rerr.Scope != "tpmGlobal" {
			t.Fatalf("expected global tpm reject: %+v", rerr)
		}
	}

	// 单请求输入/输出 Token 上限
	{
		rlCfg := base
		rlCfg.MaxPromptTokens = 5
		rlCfg.MaxOutputTokens = 100
		_, rl := rateTestGateway(rlCfg)
		h := http.Header{}
		h.Set("X-User-Id", "a")
		_, rerr := rl.Admit(h, "1.1.1.1", info(6, nil), now)
		if rerr == nil || rerr.Status != 400 || rerr.Type != "invalid_request_error" || rerr.Code != "prompt_tokens_exceeded" || rerr.Scope != "promptTokens" {
			t.Fatalf("expected prompt token reject: %+v", rerr)
		}
		_, rerr = rl.Admit(h, "1.1.1.1", info(5, floatPtr(101)), now)
		if rerr == nil || rerr.Status != 400 || rerr.Code != "max_output_tokens_exceeded" || rerr.Scope != "outputTokens" {
			t.Fatalf("expected output token reject: %+v", rerr)
		}
		if _, rerr = rl.Admit(h, "1.1.1.1", info(5, floatPtr(100)), now); rerr != nil {
			t.Fatalf("boundary should pass: %v", rerr)
		}
	}

	// IP 兜底 / 匿名共享
	{
		rlCfg := base
		rlCfg.KeyHeaders = []string{}
		rlCfg.KeyFallbackToIP = true
		rlCfg.RpmPerKey = 1
		_, rl := rateTestGateway(rlCfg)
		if _, rerr := rl.Admit(http.Header{}, "9.9.9.9", info(10, nil), now); rerr != nil {
			t.Fatal(rerr)
		}
		if _, rerr := rl.Admit(http.Header{}, "9.9.9.9", info(10, nil), now); rerr == nil || rerr.Scope != "rpmKey" {
			t.Fatalf("same ip should reject: %+v", rerr)
		}
		if _, rerr := rl.Admit(http.Header{}, "8.8.8.8", info(10, nil), now); rerr != nil {
			t.Fatalf("other ip should pass: %v", rerr)
		}
		rlCfg.KeyFallbackToIP = false
		_, rl2 := rateTestGateway(rlCfg)
		if _, rerr := rl2.Admit(http.Header{}, "1.1.1.1", info(10, nil), now); rerr != nil {
			t.Fatal(rerr)
		}
		if _, rerr := rl2.Admit(http.Header{}, "2.2.2.2", info(10, nil), now); rerr == nil {
			t.Fatalf("anonymous key should be shared")
		}
	}
}

func TestUsageObserverGo(t *testing.T) {
	o := newUsageObserver(true)
	o.Feed([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"你好\"}}]}\n\n"))
	o.Feed([]byte("data: {\"choices\":[],\"usage\":{\"completion_tokens\":42,\"prompt_tokens\":7}}\n\ndata: [DONE]\n\n"))
	u := o.Finish()
	if u.CompletionTokens != 42 || u.Estimated || u.PromptTokens == nil || *u.PromptTokens != 7 {
		t.Fatalf("stream usage wrong: %+v", u)
	}
	line := []byte("data: {\"choices\":[{\"delta\":{\"content\":\"你好世界\"}}]}\n\n")
	idx := bytes.Index(line, []byte("你"))
	o = newUsageObserver(true)
	o.Feed(line[:idx+1])
	o.Feed(line[idx+1:])
	o.Feed([]byte("data: [DONE]\n\n"))
	u = o.Finish()
	if !u.Estimated || u.CompletionTokens < 2 || u.CompletionTokens > 5 {
		t.Fatalf("stream content estimate wrong: %+v", u)
	}
	o = newUsageObserver(false)
	o.Feed([]byte(`{"choices":[{"message":{"content":"ignored"}}],"usage":{"completion_tokens":5,"prompt_tokens":10}}`))
	u = o.Finish()
	if u.CompletionTokens != 5 || u.Estimated {
		t.Fatalf("nonstream usage wrong: %+v", u)
	}
	o = newUsageObserver(false)
	o.Feed([]byte(`{"choices":[{"message":{"content":"hello world"}}]}`))
	u = o.Finish()
	if !u.Estimated || u.CompletionTokens < 2 || u.CompletionTokens > 4 {
		t.Fatalf("nonstream content estimate wrong: %+v", u)
	}
	o = newUsageObserver(true)
	o.Feed([]byte(`{"choices":[{"message":{"content":"普通 JSON"}}],"usage":{"completion_tokens":9}}`))
	u = o.Finish()
	if u.CompletionTokens != 9 || u.Estimated {
		t.Fatalf("stream json fallback wrong: %+v", u)
	}
}

func TestReportModelGo(t *testing.T) {
	p1 := emptyPoint(1000)
	p1.DtMs = 5000
	p1.Samples = 1
	p1.Active, p1.ActiveMax = 4, 4
	p1.ActiveStreams, p1.ActiveStreamsMax = 2, 2
	p1.ActiveTokens, p1.ActiveTokensMax = 1000, 1000
	p1.Completed, p1.Success, p1.Errors, p1.ClientErrors, p1.ClientAborts, p1.Retries = 10, 9, 1, 0, 1, 1
	p1.TokensIn, p1.TokensOut = 100, 50
	p1.TtftCount, p1.TtftSum = 2, 300
	p1.TtftHist[2] = 2
	p1.StatusCodes = map[string]int64{"200": 9, "503": 1}
	p1.RateLimited = 2
	p1.RateLimitedScopes["rpmKey"] = 2
	p1.Models["llama-3-8b"] = PointModel{Completed: 10, Success: 9, Errors: 1, ClientErrors: 0, ClientAborts: 1, TokensIn: 100, TokensOut: 50, TtftCount: 2, TtftSum: 300, ActiveMax: 4}
	p1.Upstreams["ua"] = PointUpstream{Attempts: 10, Tokens: 100, Errors: 1, ActiveMax: 3, InflightTokensMax: 80, ScoreSum: 2, ScoreSamples: 1, OverloadedSamples: 1, Samples: 2, PoolQueuedMax: 2, PoolLimitMin: 5}
	p1.Resources = PointResources{RssMbMax: 120.5, HeapUsedMbMax: 60, EventLoopLagMsMax: 12}

	p2 := emptyPoint(6000)
	p2.DtMs = 5000
	p2.Samples = 1
	p2.Active, p2.ActiveMax = 2, 2
	p2.Completed, p2.Success = 5, 5
	p2.TokensIn, p2.TokensOut = 50, 25
	p2.TtftCount, p2.TtftSum = 1, 100
	p2.TtftHist[1] = 1
	p2.StatusCodes = map[string]int64{"200": 5}
	p2.Models["llama-3-8b"] = PointModel{Completed: 5, Success: 5, TokensIn: 50, TokensOut: 25, TtftCount: 1, TtftSum: 100, ActiveMax: 2}

	agg := aggregatePoints([]Point{p1, p2})
	if agg.Completed != 15 || agg.Samples != 2 || agg.ActiveMax != 4 || math.Abs(agg.Active-3) > 1e-9 || agg.TtftHist[2] != 2 || agg.StatusCodes["503"] != 1 {
		t.Fatalf("aggregate wrong: %+v", agg)
	}
	rep := buildReport(ReportMetaInput{
		ID: "rec-x", Name: "晚高峰", Note: "含,逗号\"引号", Source: "recording", Status: "completed",
		StartAt: 1000, EndAt: 11000,
	}, []Point{p2, p1}, map[string]string{"ua": "实例A"}, 1700000000000)
	s := rep.Summary
	if s.DurationMs != 10000 || s.Requests != 15 || s.Success != 14 || s.Errors != 1 || s.ClientAborts != 1 {
		t.Fatalf("summary counts wrong: %+v", s)
	}
	if s.SuccessRate == nil || *s.SuccessRate != 100 || s.ErrorRate == nil || math.Abs(*s.ErrorRate-6.67) > 0.01 {
		t.Fatalf("summary rates wrong: success=%v err=%v", s.SuccessRate, s.ErrorRate)
	}
	if s.QpsAvg != 1.5 || s.QpsPeak != 2 || s.ActivePeak != 4 || s.TokensIn != 150 || s.TokensOut != 75 || s.RateLimited != 2 {
		t.Fatalf("summary traffic wrong: %+v", s)
	}
	if s.TtftAvgMs == nil || math.Abs(*s.TtftAvgMs-133) > 1 || s.TtftP50Ms == nil || *s.TtftP50Ms != 500 || s.TtftP95Ms == nil || *s.TtftP95Ms != 500 {
		t.Fatalf("summary ttft wrong: %+v", s)
	}
	if len(rep.Series) != 2 || rep.Series[0].Qps != 2 || rep.Series[0].Tps != 30 {
		t.Fatalf("series wrong: %+v", rep.Series)
	}
	if len(rep.Models) != 1 || rep.Models[0].Name != "llama-3-8b" || rep.Models[0].SharePct != 100 {
		t.Fatalf("models wrong: %+v", rep.Models)
	}
	if len(rep.Upstreams) != 1 || rep.Upstreams[0].Name != "实例A" || rep.Upstreams[0].OverloadedPct != 50 || rep.Upstreams[0].PoolQueuedPeak != 2 || rep.Upstreams[0].PoolLimitMin == nil || *rep.Upstreams[0].PoolLimitMin != 5 {
		t.Fatalf("upstreams wrong: %+v", rep.Upstreams)
	}
	hasLimitRec := false
	for _, r := range rep.Recommendations {
		if strings.Contains(r.Title, "限流") {
			hasLimitRec = true
		}
	}
	if !hasLimitRec || len(rep.Recommendations) < 2 {
		t.Fatalf("recommendations wrong: %+v", rep.Recommendations)
	}
	csvText := reportToCsv(rep)
	for _, want := range []string{"# Airu 运行报表", "\"含,逗号\"\"引号\"", "# 时间序列", "# 按模型", "# 按上游实例"} {
		if !strings.Contains(csvText, want) {
			t.Fatalf("csv missing %q", want)
		}
	}

	if sm, em, ok := parsePeakWindow("09:00-12:00"); !ok || sm != 540 || em != 720 {
		t.Fatalf("parse window wrong: %d %d %v", sm, em, ok)
	}
	if _, _, ok := parsePeakWindow("25:00-01:00"); ok {
		t.Fatalf("invalid hour should fail")
	}
	if _, _, ok := parsePeakWindow("09:00-09:00"); ok {
		t.Fatalf("same time should fail")
	}
	loc := time.Local
	tMorning := time.Date(2026, 12, 28, 10, 30, 0, 0, loc).UnixMilli()
	w := currentPeakWindow(tMorning, true, []string{"09:00-12:00"})
	if w == nil || w.Window != "09:00-12:00" || !strings.HasPrefix(w.Key, "2026-12-28|") {
		t.Fatalf("morning window wrong: %+v", w)
	}
	if currentPeakWindow(time.Date(2026, 12, 28, 13, 0, 0, 0, loc).UnixMilli(), true, []string{"09:00-12:00"}) != nil {
		t.Fatalf("outside window should be nil")
	}
	tOvernight := time.Date(2026, 12, 29, 1, 0, 0, 0, loc).UnixMilli()
	w2 := currentPeakWindow(tOvernight, true, []string{"22:00-02:00"})
	if w2 == nil || !strings.HasPrefix(w2.Key, "2026-12-28|") || w2.EndAt <= tOvernight {
		t.Fatalf("overnight window wrong: %+v", w2)
	}
	if currentPeakWindow(tMorning, false, []string{"09:00-12:00"}) != nil {
		t.Fatalf("disabled should be nil")
	}
}

// ---------------- 集成测试辅助 ----------------

func startRateReportGateway(t *testing.T, raw map[string]any) *Gateway {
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
	t.Cleanup(func() { _ = g.Stop("test", 0, 200*time.Millisecond) })
	return g
}

func putGatewayConfig(t *testing.T, g *Gateway, baseURL string, mutate func(c *config.Config)) {
	t.Helper()
	cur := *g.Config()
	mutate(&cur)
	b, _ := json.Marshal(cur)
	var raw map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		t.Fatalf("decode cloned config: %v", err)
	}
	status, _, body := doHTTP(t, "PUT", baseURL+"/api/config", map[string]string{"Content-Type": "application/json"}, map[string]any{"config": raw})
	if status != 200 {
		t.Fatalf("put config failed: %d %s", status, body)
	}
}

func rateReportRaw(upURL string, rl map[string]any, rp map[string]any) map[string]any {
	raw := map[string]any{
		"collector": map[string]any{"directIntervalMs": 250, "directTimeoutMs": 500, "promIntervalMs": 500, "promQueryTimeoutMs": 500, "staleAfterMs": 2600},
		"logging":   map[string]any{"ringSize": 3000, "stdout": false, "flushIntervalMs": 60, "maxStreamClients": 20},
		"affinity":  map[string]any{"enabled": false},
		"upstreams": []any{map[string]any{"id": "ua", "name": "A", "baseUrl": upURL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "llama-3-8b", "upstreams": []any{"ua"}}},
	}
	if rl != nil {
		raw["rateLimit"] = rl
	}
	if rp != nil {
		raw["report"] = rp
	}
	return raw
}

func decodeErrCode(t *testing.T, body []byte) string {
	t.Helper()
	var obj struct {
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &obj)
	return obj.Error.Code
}

func TestGatewayRateLimitIntegrationGo(t *testing.T) {
	var delayMs atomic.Int64
	var active atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/v1/chat/completions") {
			active.Add(1)
			defer active.Add(-1)
			_, _ = io.ReadAll(r.Body)
			if d := delayMs.Load(); d > 0 {
				time.Sleep(time.Duration(d) * time.Millisecond)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from:A"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer up.Close()
	raw := rateReportRaw(up.URL, map[string]any{
		"enabled": true, "keyHeaders": []any{"x-user-id"}, "keyFallbackToIp": true, "windowMs": 60000,
		"rpmPerKey": 2, "rpmGlobal": 4, "tpmPerKey": 0, "tpmGlobal": 0,
		"concurrencyPerKey": 0, "concurrencyGlobal": 0, "maxPromptTokens": 0, "maxOutputTokens": 0,
	}, map[string]any{"enabled": false})
	g := startRateReportGateway(t, raw)
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	post := func(headers map[string]string, extra map[string]any) (int, http.Header, []byte) {
		h := map[string]string{"Content-Type": "application/json"}
		for k, v := range headers {
			h[k] = v
		}
		body := map[string]any{"model": "llama-3-8b", "messages": []any{map[string]any{"role": "user", "content": "你好，请简单回答。"}}}
		for k, v := range extra {
			body[k] = v
		}
		return doHTTP(t, "POST", base+"/v1/chat/completions", h, body)
	}
	alice := map[string]string{"X-User-Id": "alice"}
	for i := 0; i < 2; i++ {
		if st, _, body := post(alice, nil); st != 200 {
			t.Fatalf("alice request %d failed: %d %s", i, st, body)
		}
	}
	st, hdr, body := post(alice, nil)
	if st != 429 || decodeErrCode(t, body) != "rate_limit_rpm_exceeded" {
		t.Fatalf("alice 3rd should 429 rpm: %d %s", st, body)
	}
	if hdr.Get("Retry-After") == "" || hdr.Get("X-RateLimit-Scope") != "rpmKey" || hdr.Get("X-RateLimit-Limit") != "2" || hdr.Get("X-RateLimit-Remaining") != "0" || hdr.Get("X-RateLimit-Reset") == "" {
		t.Fatalf("rate headers wrong: %+v", hdr)
	}
	bob := map[string]string{"X-User-Id": "bob"}
	if st, _, body := post(bob, nil); st != 200 {
		t.Fatalf("bob 1 failed: %d %s", st, body)
	}
	if st, _, body := post(bob, nil); st != 200 {
		t.Fatalf("bob 2 failed: %d %s", st, body)
	}
	st, hdr, body = post(map[string]string{"X-User-Id": "carol"}, nil)
	if st != 429 || decodeErrCode(t, body) != "rate_limit_global_rpm_exceeded" || hdr.Get("X-RateLimit-Scope") != "rpmGlobal" || hdr.Get("X-RateLimit-Limit") != "4" {
		t.Fatalf("carol should hit global rpm: %d %s hdr=%v", st, body, hdr)
	}
	ov := g.buildSnapshot()
	rl := ov["rateLimit"].(map[string]any)
	totals := rl["totals"].(map[string]any)
	if totals["rejected"] != int64(2) {
		t.Fatalf("overview rateLimit rejected wrong: %+v", totals)
	}
	logs := g.Logger.Query(loggerQueryOptions("", "", "", "", "[限流]", "", 20)).Logs
	if len(logs) < 2 || logs[0].IP() == "" {
		t.Fatalf("rate limit logs should carry IP: %+v", logs)
	}

	// 输入 Token 上限 400
	putGatewayConfig(t, g, base, func(c *config.Config) {
		c.RateLimit.RpmPerKey = 0
		c.RateLimit.RpmGlobal = 0
		c.RateLimit.MaxPromptTokens = 5
	})
	st, _, body = post(alice, nil)
	if st != 400 || decodeErrCode(t, body) != "prompt_tokens_exceeded" {
		t.Fatalf("expected prompt_tokens_exceeded: %d %s", st, body)
	}
	// 输出 Token 上限 400
	putGatewayConfig(t, g, base, func(c *config.Config) {
		c.RateLimit.MaxPromptTokens = 0
		c.RateLimit.MaxOutputTokens = 10
	})
	st, _, body = post(alice, map[string]any{"max_tokens": 11})
	if st != 400 || decodeErrCode(t, body) != "max_output_tokens_exceeded" {
		t.Fatalf("expected max_output_tokens_exceeded: %d %s", st, body)
	}
	if st, _, body := post(alice, map[string]any{"max_tokens": 10}); st != 200 {
		t.Fatalf("max_tokens boundary should pass: %d %s", st, body)
	}
	// 每 key 并发
	putGatewayConfig(t, g, base, func(c *config.Config) {
		c.RateLimit.MaxOutputTokens = 0
		c.RateLimit.ConcurrencyPerKey = 1
	})
	delayMs.Store(200)
	ch := make(chan int, 1)
	go func() {
		s, _, _ := post(alice, nil)
		ch <- s
	}()
	waitUntil(t, func() bool { return active.Load() == 1 }, 3*time.Second, "first active")
	st, hdr, body = post(alice, nil)
	if st != 429 || decodeErrCode(t, body) != "rate_limit_concurrency_exceeded" || hdr.Get("X-RateLimit-Scope") != "concurrencyKey" || hdr.Get("Retry-After") != "1" {
		t.Fatalf("expected concurrency reject: %d %s hdr=%v", st, body, hdr)
	}
	if st, _, body := post(bob, nil); st != 200 {
		t.Fatalf("other key should pass: %d %s", st, body)
	}
	if s := <-ch; s != 200 {
		t.Fatalf("first concurrent request should finish 200, got %d", s)
	}
	if st, _, body := post(alice, nil); st != 200 {
		t.Fatalf("after release alice should pass: %d %s", st, body)
	}
	delayMs.Store(0)
	// 每 key TPM
	putGatewayConfig(t, g, base, func(c *config.Config) {
		c.RateLimit.ConcurrencyPerKey = 0
		c.RateLimit.TpmPerKey = 15
	})
	tpmUser := map[string]string{"X-User-Id": "tpm-user"}
	if st, _, body := post(tpmUser, nil); st != 200 {
		t.Fatalf("tpm first should pass: %d %s", st, body)
	}
	st, hdr, body = post(tpmUser, nil)
	if st != 429 || decodeErrCode(t, body) != "rate_limit_tpm_exceeded" || hdr.Get("X-RateLimit-Scope") != "tpmKey" {
		t.Fatalf("expected tpm reject: %d %s hdr=%v", st, body, hdr)
	}
	// 全局 TPM
	putGatewayConfig(t, g, base, func(c *config.Config) {
		c.RateLimit.TpmPerKey = 0
		c.RateLimit.TpmGlobal = 15
	})
	st, hdr, body = post(map[string]string{"X-User-Id": "tpm-other"}, nil)
	if st != 429 || decodeErrCode(t, body) != "rate_limit_global_tpm_exceeded" || hdr.Get("X-RateLimit-Scope") != "tpmGlobal" {
		t.Fatalf("expected global tpm reject: %d %s hdr=%v", st, body, hdr)
	}
}

func decodeReportResponse(t *testing.T, body []byte) (Report, map[string]any) {
	t.Helper()
	var out struct {
		Ok     bool           `json:"ok"`
		Report Report         `json:"report"`
		Status map[string]any `json:"status"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode report response: %v body=%s", err, body)
	}
	return out.Report, out.Status
}

func TestGatewayReportIntegrationGo(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/v1/chat/completions") {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from:A"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer up.Close()
	raw := rateReportRaw(up.URL, map[string]any{
		"enabled": true, "keyHeaders": []any{"x-user-id"}, "windowMs": 60000, "rpmPerKey": 2,
		"rpmGlobal": 0, "tpmPerKey": 0, "tpmGlobal": 0, "concurrencyPerKey": 0, "concurrencyGlobal": 0,
		"maxPromptTokens": 0, "maxOutputTokens": 0,
	}, map[string]any{
		"enabled": true, "sampleIntervalMs": 1000, "historyHours": 24, "maxSessions": 20, "maxSessionHours": 12,
		"autoPeakEnabled": false, "autoPeakWindows": []any{},
	})
	g := startRateReportGateway(t, raw)
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	getJSON := func(method, path string, body any) (int, http.Header, []byte) {
		var headers map[string]string
		if body != nil {
			headers = map[string]string{"Content-Type": "application/json"}
		}
		return doHTTP(t, method, base+path, headers, body)
	}
	st, _, body := getJSON("GET", "/api/reports/status", nil)
	if st != 200 {
		t.Fatalf("status failed: %d %s", st, body)
	}
	var status struct {
		Ok        bool           `json:"ok"`
		Recording map[string]any `json:"recording"`
		History   map[string]any `json:"history"`
	}
	_ = json.Unmarshal(body, &status)
	if !status.Ok || status.Recording != nil || status.History["enabled"] != true {
		t.Fatalf("initial report status wrong: %s", body)
	}
	// 开始记录
	st, _, body = getJSON("POST", "/api/reports/recordings/start", map[string]any{"name": "晚高峰测试", "note": "E2E 备注", "durationMin": 0})
	if st != 200 {
		t.Fatalf("start recording failed: %d %s", st, body)
	}
	var startRes struct {
		Ok        bool           `json:"ok"`
		Recording map[string]any `json:"recording"`
	}
	_ = json.Unmarshal(body, &startRes)
	recID, _ := startRes.Recording["id"].(string)
	if recID == "" || startRes.Recording["status"] != "recording" || startRes.Recording["name"] != "晚高峰测试" {
		t.Fatalf("start response wrong: %s", body)
	}
	st, _, body = getJSON("POST", "/api/reports/recordings/start", map[string]any{"name": "dup"})
	if st != 409 {
		t.Fatalf("duplicate start should 409: %d %s", st, body)
	}
	// 产生流量：2 成功 + 1 个 429
	postUser := func() int {
		s, _, _ := doHTTP(t, "POST", base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json", "X-User-Id": "report-user"},
			map[string]any{"model": "llama-3-8b", "messages": []any{map[string]any{"role": "user", "content": "你好，请简单回答。"}}})
		return s
	}
	if s := postUser(); s != 200 {
		t.Fatalf("rate limit traffic first call: %d", s)
	}
	if s := postUser(); s != 200 {
		t.Fatalf("rate limit traffic second call: %d", s)
	}
	if s := postUser(); s != 429 {
		t.Fatalf("rate limit traffic third call: want 429, got %d", s)
	}
	waitUntil(t, func() bool {
		_, _, b := getJSON("GET", "/api/reports/status", nil)
		var s struct {
			Recording *struct {
				SampleCount int64 `json:"sampleCount"`
			} `json:"recording"`
		}
		_ = json.Unmarshal(b, &s)
		return s.Recording != nil && s.Recording.SampleCount >= 1
	}, 5*time.Second, "sample recorded")
	// 停止并生成报告
	st, _, body = getJSON("POST", "/api/reports/recordings/stop", map[string]any{"id": recID})
	if st != 200 {
		t.Fatalf("stop recording failed: %d %s", st, body)
	}
	report, newStatus := decodeReportResponse(t, body)
	if report.ID != recID || report.Name != "晚高峰测试" || report.Note != "E2E 备注" || report.Source != "recording" || report.Status != "completed" {
		t.Fatalf("report meta wrong: %+v", report)
	}
	s := report.Summary
	if s.Requests != 2 || s.Success != 2 || s.Errors != 0 || s.RateLimited != 1 || s.RateLimitedByScope["rpmKey"] != 1 {
		t.Fatalf("report summary counts wrong: %+v", s)
	}
	if s.TokensIn != 20 || s.TokensOut < 10 {
		t.Fatalf("report tokens wrong: in=%d out=%d", s.TokensIn, s.TokensOut)
	}
	if len(report.Models) != 1 || report.Models[0].Name != "llama-3-8b" || report.Models[0].Completed != 2 {
		t.Fatalf("report models wrong: %+v", report.Models)
	}
	if len(report.Upstreams) != 1 || report.Upstreams[0].ID != "ua" || report.Upstreams[0].Name != "A" || report.Upstreams[0].Attempts != 2 {
		t.Fatalf("report upstreams wrong: %+v", report.Upstreams)
	}
	if len(report.Series) < 1 {
		t.Fatalf("report series empty")
	}
	hasLimit := false
	for _, r := range report.Recommendations {
		if strings.Contains(r.Title, "限流") {
			hasLimit = true
		}
	}
	if !hasLimit {
		t.Fatalf("report recommendation missing limit warning: %+v", report.Recommendations)
	}
	if newStatus["recording"] != nil {
		t.Fatalf("status should have no active recording after stop: %+v", newStatus)
	}
	reportsDir := filepath.Join(g.DataDir, "reports")
	if _, err := os.Stat(filepath.Join(reportsDir, "index.json")); err != nil {
		t.Fatalf("index.json missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(reportsDir, "session-"+recID+".jsonl")); err != nil {
		t.Fatalf("session jsonl missing: %v", err)
	}
	waitUntil(t, func() bool {
		_, err := os.Stat(filepath.Join(reportsDir, "history.json"))
		return err == nil
	}, 3*time.Second, "history persisted")
	// 查询与导出
	st, _, body = getJSON("GET", "/api/reports/sessions/"+recID, nil)
	if st != 200 {
		t.Fatalf("get session failed: %d %s", st, body)
	}
	st, hdr, body := getJSON("GET", "/api/reports/sessions/"+recID+"/export?format=csv", nil)
	if st != 200 || !strings.Contains(hdr.Get("Content-Type"), "text/csv") || !strings.Contains(hdr.Get("Content-Disposition"), "attachment") {
		t.Fatalf("csv export headers wrong: %d %+v", st, hdr)
	}
	if !bytes.HasPrefix(body, []byte{0xEF, 0xBB, 0xBF}) || !bytes.Contains(body, []byte("摘要指标")) || !bytes.Contains(body, []byte("# 时间序列")) || bytes.Contains(body, []byte("report-user")) {
		t.Fatalf("csv export body wrong: %s", body[:minInt(len(body), 200)])
	}
	st, hdr, body = getJSON("GET", "/api/reports/sessions/"+recID+"/export?format=json", nil)
	if st != 200 || !strings.Contains(hdr.Get("Content-Type"), "application/json") {
		t.Fatalf("json export failed: %d %s", st, body)
	}
	var expRep Report
	if err := json.Unmarshal(body, &expRep); err != nil || expRep.ID != recID {
		t.Fatalf("json export wrong: %v %s", err, body[:minInt(len(body), 120)])
	}
	st, _, _ = getJSON("GET", "/api/reports/sessions/nope", nil)
	if st != 404 {
		t.Fatalf("unknown session should 404, got %d", st)
	}
	// 历史区间补生成
	now := time.Now().UnixMilli()
	st, _, body = getJSON("POST", "/api/reports/history", map[string]any{"from": now - 120000, "to": now + 1000, "name": "历史回看"})
	if st != 200 {
		t.Fatalf("history report failed: %d %s", st, body)
	}
	var histRes struct {
		Ok     bool           `json:"ok"`
		Report Report         `json:"report"`
		Meta   map[string]any `json:"session"`
	}
	_ = json.Unmarshal(body, &histRes)
	if !histRes.Ok || histRes.Report.Name != "历史回看" || histRes.Report.Source != "history" || histRes.Report.Summary.Requests < 2 || len(histRes.Report.Series) < 1 {
		t.Fatalf("history report wrong: %s", body)
	}
	st, _, body = getJSON("POST", "/api/reports/history", map[string]any{"from": now, "to": now - 1})
	if st != 400 || !bytes.Contains(body, []byte("invalid_range")) {
		t.Fatalf("invalid range should 400 invalid_range: %d %s", st, body)
	}
	st, _, body = getJSON("POST", "/api/reports/history", map[string]any{"from": 1, "to": 2})
	if st != 400 || !bytes.Contains(body, []byte("no_history_data")) {
		t.Fatalf("empty history should 400 no_history_data: %d %s", st, body)
	}
	exportURL := fmt.Sprintf("/api/reports/history/export?from=%d&to=%d&name=%s&format=csv", now-120000, now+1000, "%E5%8E%86%E5%8F%B2%E5%9B%9E%E7%9C%8B")
	st, hdr, body = getJSON("GET", exportURL, nil)
	if st != 200 || !strings.Contains(hdr.Get("Content-Type"), "text/csv") || !strings.Contains(string(body), "历史回看") {
		t.Fatalf("history csv export failed: %d %s", st, body)
	}
	// 删除记录：进行中不可删，停止后可删
	_, _, body = getJSON("POST", "/api/reports/recordings/start", map[string]any{"name": "待删除记录"})
	var r2 struct {
		Recording map[string]any `json:"recording"`
	}
	_ = json.Unmarshal(body, &r2)
	rec2, _ := r2.Recording["id"].(string)
	st, _, _ = getJSON("DELETE", "/api/reports/sessions/"+rec2, nil)
	if st != 409 {
		t.Fatalf("delete active should 409, got %d", st)
	}
	st, _, body = getJSON("POST", "/api/reports/recordings/stop", map[string]any{})
	if st != 200 {
		t.Fatalf("stop 2 failed: %d %s", st, body)
	}
	st, _, body = getJSON("DELETE", "/api/reports/sessions/"+rec2, nil)
	if st != 200 {
		t.Fatalf("delete completed failed: %d %s", st, body)
	}
	if _, err := os.Stat(filepath.Join(reportsDir, "session-"+rec2+".jsonl")); err == nil {
		t.Fatalf("session file should be removed")
	}
	st, _, _ = getJSON("GET", "/api/reports/sessions/"+rec2, nil)
	if st != 404 {
		t.Fatalf("deleted session should 404, got %d", st)
	}
}

func TestGatewayReportResumeAfterRestartGo(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/v1/chat/completions") {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from:A"}}]}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer up.Close()
	raw := rateReportRaw(up.URL, nil, map[string]any{"enabled": true, "sampleIntervalMs": 1000, "historyHours": 24})
	cfg, err := config.NormalizeConfig(raw)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := config.SaveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatalf("save: %v", err)
	}
	g1 := NewGateway(Options{AuthDisabled: true, ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g1.Start(); err != nil {
		t.Fatalf("start 1: %v", err)
	}
	base1 := fmt.Sprintf("http://127.0.0.1:%d", g1.ActualPort)
	st, _, body := doHTTP(t, "POST", base1+"/api/reports/recordings/start", map[string]string{"Content-Type": "application/json"}, map[string]any{"name": "跨重启记录"})
	if st != 200 {
		t.Fatalf("start recording: %d %s", st, body)
	}
	var rs struct {
		Recording map[string]any `json:"recording"`
	}
	_ = json.Unmarshal(body, &rs)
	recID, _ := rs.Recording["id"].(string)
	if s, _, b := doHTTP(t, "POST", base1+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "llama-3-8b", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}); s != 200 {
		t.Fatalf("request failed: %d %s", s, b)
	}
	waitUntil(t, func() bool {
		g1.Recorder.mu.Lock()
		defer g1.Recorder.mu.Unlock()
		return len(g1.Recorder.activeSamples) >= 1
	}, 5*time.Second, "sample before restart")
	if err := g1.Stop("test-restart", 0, 200*time.Millisecond); err != nil {
		t.Fatalf("stop g1: %v", err)
	}
	g2 := NewGateway(Options{AuthDisabled: true, ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g2.Start(); err != nil {
		t.Fatalf("start 2: %v", err)
	}
	defer func() { _ = g2.Stop("test", 0, 200*time.Millisecond) }()
	base2 := fmt.Sprintf("http://127.0.0.1:%d", g2.ActualPort)
	st, _, body = doHTTP(t, "GET", base2+"/api/reports/status", nil, nil)
	if st != 200 {
		t.Fatalf("status after restart: %d %s", st, body)
	}
	var stRes struct {
		Recording *struct {
			ID          string `json:"id"`
			SampleCount int64  `json:"sampleCount"`
		} `json:"recording"`
	}
	_ = json.Unmarshal(body, &stRes)
	if stRes.Recording == nil || stRes.Recording.ID != recID || stRes.Recording.SampleCount < 1 {
		t.Fatalf("recording not resumed: %s", body)
	}
	st, _, body = doHTTP(t, "POST", base2+"/api/reports/recordings/stop", map[string]string{"Content-Type": "application/json"}, map[string]any{"id": recID})
	if st != 200 {
		t.Fatalf("stop after restart: %d %s", st, body)
	}
	rep, _ := decodeReportResponse(t, body)
	if rep.ID != recID || rep.Summary.Requests < 1 {
		t.Fatalf("resumed report wrong: %+v", rep.Summary)
	}
}
