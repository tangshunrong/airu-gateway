package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/logger"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

func quotaCfg(mutate func(rl *config.RateLimitConfig)) *config.Config {
	cfg := config.DefaultConfig()
	mutate(&cfg.RateLimit)
	return cfg
}

func TestRateLimiterDailyMonthlyQuotasGo(t *testing.T) {
	dayNoon := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local).UnixMilli()
	nextDayNoon := time.Date(2026, 12, 16, 12, 0, 0, 0, time.Local).UnixMilli()
	nextMonthNoon := time.Date(2027, 1, 1, 12, 0, 0, 0, time.Local).UnixMilli()
	info := func(prompt int) AnalyzeResult { return AnalyzeResult{PromptTokens: prompt} }
	mkHeader := func(u string) http.Header { h := http.Header{}; h.Set("X-User-Id", u); return h }

	// 每日请求限额：每 key 2、全局 3
	{
		cfg := quotaCfg(func(rl *config.RateLimitConfig) {
			rl.DailyRequestsPerKey = 2
			rl.DailyRequestsGlobal = 3
		})
		_, rl := rateTestGateway(cfg.RateLimit)
		ha := mkHeader("a")
		a1, err := rl.Admit(ha, "1.1.1.1", info(10), dayNoon)
		if err != nil || a1 == nil {
			t.Fatalf("a1 should pass: %v", err)
		}
		if _, err := rl.Admit(ha, "1.1.1.1", info(10), dayNoon); err != nil {
			t.Fatalf("a2 should pass: %v", err)
		}
		_, rerr := rl.Admit(ha, "1.1.1.1", info(10), dayNoon)
		if rerr == nil || rerr.Status != 429 || rerr.Code != "daily_request_quota_exceeded" || rerr.Scope != "dailyRequestsKey" || rerr.Limit != 2 || !rerr.HasLimit || rerr.RetryAfter < 1 || rerr.RetryAfter > 86400 || !rerr.HasReset || rerr.ResetAt <= dayNoon/1000 {
			t.Fatalf("a3 should daily reject: %+v", rerr)
		}
		if _, err := rl.Admit(mkHeader("b"), "1.1.1.1", info(10), dayNoon); err != nil {
			t.Fatalf("b1 should pass: %v", err)
		}
		_, rerr = rl.Admit(mkHeader("c"), "1.1.1.1", info(10), dayNoon)
		if rerr == nil || rerr.Code != "daily_global_request_quota_exceeded" || rerr.Scope != "dailyRequestsGlobal" || rerr.Limit != 3 {
			t.Fatalf("c1 should global daily reject: %+v", rerr)
		}
		snap := rl.Snapshot(dayNoon)
		quotas := snap["quotas"].(map[string]any)
		if quotas["dayKey"] != "2026-12-15" || quotas["monthKey"] != "2026-12" || quotas["dayRequests"] != int64(3) {
			t.Fatalf("quota snapshot wrong: %+v", quotas)
		}
		totals := snap["totals"].(map[string]any)
		scopes := totals["rejectedByScope"].(map[string]int64)
		if scopes["dailyRequestsKey"] != 1 || scopes["dailyRequestsGlobal"] != 1 {
			t.Fatalf("scope counts wrong: %+v", scopes)
		}
		if _, err := rl.Admit(ha, "1.1.1.1", info(10), nextDayNoon); err != nil {
			t.Fatalf("next day should reset: %v", err)
		}
		quotas = rl.Snapshot(nextDayNoon)["quotas"].(map[string]any)
		if quotas["dayKey"] != "2026-12-16" || quotas["dayRequests"] != int64(1) {
			t.Fatalf("next day quota reset wrong: %+v", quotas)
		}
	}

	// 每日 Token 限额：每 key / 全局
	{
		_, rl := rateTestGateway(quotaCfg(func(c *config.RateLimitConfig) { c.DailyTokensPerKey = 12 }).RateLimit)
		ha := mkHeader("a")
		a1, err := rl.Admit(ha, "1.1.1.1", info(10), dayNoon)
		if err != nil {
			t.Fatal(err)
		}
		rl.Release(a1, 5, dayNoon)
		_, rerr := rl.Admit(ha, "1.1.1.1", info(10), dayNoon)
		if rerr == nil || rerr.Code != "daily_token_quota_exceeded" || rerr.Scope != "dailyTokensKey" || rerr.Limit != 12 {
			t.Fatalf("expected daily token reject: %+v", rerr)
		}
		_, rl2 := rateTestGateway(quotaCfg(func(c *config.RateLimitConfig) { c.DailyTokensGlobal = 12 }).RateLimit)
		x1, err := rl2.Admit(mkHeader("x"), "1.1.1.1", info(10), dayNoon)
		if err != nil {
			t.Fatal(err)
		}
		rl2.Release(x1, 5, dayNoon)
		_, rerr = rl2.Admit(mkHeader("y"), "1.1.1.1", info(1), dayNoon)
		if rerr == nil || rerr.Code != "daily_global_token_quota_exceeded" || rerr.Scope != "dailyTokensGlobal" {
			t.Fatalf("expected global daily token reject: %+v", rerr)
		}
	}

	// 每月请求/Token 限额（每 key / 全局）与跨月重置
	{
		_, rl := rateTestGateway(quotaCfg(func(c *config.RateLimitConfig) {
			c.MonthlyRequestsPerKey = 1
			c.MonthlyRequestsGlobal = 2
		}).RateLimit)
		if _, err := rl.Admit(mkHeader("a"), "1.1.1.1", info(10), dayNoon); err != nil {
			t.Fatal(err)
		}
		_, rerr := rl.Admit(mkHeader("a"), "1.1.1.1", info(10), nextDayNoon)
		if rerr == nil || rerr.Code != "monthly_request_quota_exceeded" || rerr.Scope != "monthlyRequestsKey" || rerr.Limit != 1 || rerr.RetryAfter <= 24*3600 {
			t.Fatalf("expected monthly request reject across days: %+v", rerr)
		}
		if _, err := rl.Admit(mkHeader("b"), "1.1.1.1", info(10), nextDayNoon); err != nil {
			t.Fatal(err)
		}
		_, rerr = rl.Admit(mkHeader("c"), "1.1.1.1", info(10), nextDayNoon)
		if rerr == nil || rerr.Code != "monthly_global_request_quota_exceeded" || rerr.Scope != "monthlyRequestsGlobal" {
			t.Fatalf("expected global monthly request reject: %+v", rerr)
		}
		if _, err := rl.Admit(mkHeader("a"), "1.1.1.1", info(10), nextMonthNoon); err != nil {
			t.Fatalf("next month should reset: %v", err)
		}
		if rl.Snapshot(nextMonthNoon)["quotas"].(map[string]any)["monthKey"] != "2027-01" {
			t.Fatalf("monthKey should roll")
		}
		_, rl2 := rateTestGateway(quotaCfg(func(c *config.RateLimitConfig) { c.MonthlyTokensPerKey = 12 }).RateLimit)
		t1, err := rl2.Admit(mkHeader("t"), "1.1.1.1", info(10), dayNoon)
		if err != nil {
			t.Fatal(err)
		}
		rl2.Release(t1, 5, dayNoon)
		_, rerr = rl2.Admit(mkHeader("t"), "1.1.1.1", info(1), dayNoon)
		if rerr == nil || rerr.Code != "monthly_token_quota_exceeded" || rerr.Scope != "monthlyTokensKey" {
			t.Fatalf("expected monthly token reject: %+v", rerr)
		}
		_, rl3 := rateTestGateway(quotaCfg(func(c *config.RateLimitConfig) { c.MonthlyTokensGlobal = 12 }).RateLimit)
		g1, err := rl3.Admit(mkHeader("g"), "1.1.1.1", info(10), dayNoon)
		if err != nil {
			t.Fatal(err)
		}
		rl3.Release(g1, 5, dayNoon)
		_, rerr = rl3.Admit(mkHeader("h"), "1.1.1.1", info(1), dayNoon)
		if rerr == nil || rerr.Code != "monthly_global_token_quota_exceeded" || rerr.Scope != "monthlyTokensGlobal" {
			t.Fatalf("expected monthly global token reject: %+v", rerr)
		}
	}

	// 持久化：重启后加载每日/每月额度，继续拦截；文件不含原始 key
	{
		dir := t.TempDir()
		now := time.Now().UnixMilli()
		cfg := quotaCfg(func(c *config.RateLimitConfig) { c.DailyRequestsPerKey = 2; c.DailyTokensPerKey = 100 })
		cfgCopy := *cfg
		g1 := &Gateway{cfg: &cfgCopy, DataDir: dir}
		rl1 := NewRateLimiter(g1)
		rl1.Load()
		for i := 0; i < 2; i++ {
			if _, err := rl1.Admit(mkHeader("persist-user"), "1.1.1.1", info(10), now); err != nil {
				t.Fatalf("persist admit %d: %v", i, err)
			}
		}
		rl1.Flush()
		statePath := filepath.Join(dir, "quota-state.json")
		data, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatalf("quota-state.json missing: %v", err)
		}
		if bytes.Contains(data, []byte("persist-user")) {
			t.Fatalf("quota state must not contain raw key")
		}
		cfg2 := *cfg
		g2 := &Gateway{cfg: &cfg2, DataDir: dir}
		rl2 := NewRateLimiter(g2)
		rl2.Load()
		_, rerr := rl2.Admit(mkHeader("persist-user"), "1.1.1.1", info(10), now)
		if rerr == nil || rerr.Code != "daily_request_quota_exceeded" {
			t.Fatalf("reloaded limiter should reject: %+v", rerr)
		}
		quotas := rl2.Snapshot(now)["quotas"].(map[string]any)
		if quotas["dayRequests"] != int64(2) || quotas["dayTokens"] != int64(20) {
			t.Fatalf("reloaded quotas wrong: %+v", quotas)
		}
	}
}

func TestIPBlockRulesAndBlockerGo(t *testing.T) {
	if r, err := util.ParseIPRule("203.0.113.7"); err != nil || r.Kind != "ip" {
		t.Fatalf("ip rule parse wrong: %+v %v", r, err)
	}
	if r, err := util.ParseIPRule("10.0.0.0/8"); err != nil || r.Kind != "cidr" {
		t.Fatalf("cidr parse wrong: %+v %v", r, err)
	}
	if r, err := util.ParseIPRule("192.168.1.10-192.168.1.20"); err != nil || r.Kind != "range" {
		t.Fatalf("range parse wrong: %+v %v", r, err)
	}
	if r, err := util.ParseIPRule("172.16.*.*"); err != nil || r.Kind != "wildcard" {
		t.Fatalf("wildcard parse wrong: %+v %v", r, err)
	}
	if r, err := util.ParseIPRule("2001:db8::/32"); err != nil || r.Family != 6 {
		t.Fatalf("ipv6 cidr parse wrong: %+v %v", r, err)
	}
	if r, err := util.ParseIPRule("198.51.100.0-198.51.100.10"); err != nil || r.Kind != "range" {
		t.Fatalf("second range parse wrong: %+v %v", r, err)
	}
	for _, bad := range []string{"", "bad-rule", "10.0.0.0/33", "2001:db8::/129", "192.168.1.20-192.168.1.10", "192.168.*", "300.1.2.3", "10.0.0.1 10.0.0.2", "10.0.0.1/8/9"} {
		if _, err := util.ParseIPRule(bad); err == nil {
			t.Fatalf("rule %q should be invalid", bad)
		}
	}
	lg := logger.New()
	g := &Gateway{Logger: lg}
	blk := NewIPBlocker(g)
	blk.Configure(config.IPBlockConfig{Enabled: true, Rules: []string{
		"203.0.113.7", "10.0.0.0/8", "192.168.1.10-192.168.1.20", "172.16.*.*", "2001:db8::/32", "198.51.100.0-198.51.100.10",
	}})
	check := func(ip string, want bool) {
		t.Helper()
		if got := blk.Blocked("127.0.0.1", ip); got != want {
			t.Fatalf("client %s blocked=%v want %v", ip, got, want)
		}
	}
	check("203.0.113.7", true)
	check("203.0.113.8", false)
	check("10.255.1.2", true)
	check("11.0.0.1", false)
	check("192.168.1.10", true)
	check("192.168.1.20", true)
	check("192.168.1.21", false)
	check("172.16.0.1", true)
	check("172.16.255.255", true)
	check("172.17.0.1", false)
	check("2001:db8::abcd", true)
	check("2001:db9::1", false)
	if !blk.Blocked("10.1.2.3", "8.8.8.8") {
		t.Fatalf("peer IP match should block even if client header differs")
	}
	if blk.Blocked("127.0.0.1", "8.8.8.8") {
		t.Fatalf("unmatched should pass")
	}
	snap := blk.Snapshot()
	if snap["enabled"] != true || snap["ruleCount"] != 6 {
		t.Fatalf("snapshot wrong: %+v", snap)
	}
	blk.Record("203.0.113.7")
	blk.Record("203.0.113.7")
	if blk.Snapshot()["blocked"] != int64(2) {
		t.Fatalf("blocked count wrong: %+v", blk.Snapshot())
	}
	logs := lg.Query(loggerQueryOptions("", "", "", "", "[IP屏蔽]", "", 20)).Logs
	if len(logs) != 1 || !strings.Contains(logs[0].Text, "[IP屏蔽]") {
		t.Fatalf("IP block log throttle wrong: %+v", logs)
	}
	blk.Configure(config.IPBlockConfig{Enabled: false, Rules: []string{"203.0.113.7"}})
	if blk.Blocked("127.0.0.1", "203.0.113.7") {
		t.Fatalf("disabled blocker should not block")
	}
	if blk.Snapshot()["enabled"] != false {
		t.Fatalf("snapshot enabled should be false")
	}
}

func quotaTestUpstream(t *testing.T) (*httptest.Server, *int64) {
	t.Helper()
	var requests int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/v1/chat/completions") {
			requests++
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from:A"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
			return
		}
		w.WriteHeader(404)
	}))
	return up, &requests
}

func TestGatewayQuotaIntegrationGo(t *testing.T) {
	up, upstreamReqs := quotaTestUpstream(t)
	defer up.Close()
	// 每日请求限额 + 重启持久化
	raw := rateReportRaw(up.URL, map[string]any{
		"enabled": true, "keyHeaders": []any{"x-user-id"}, "keyFallbackToIp": true, "windowMs": 60000,
		"dailyRequestsPerKey": 2, "dailyRequestsGlobal": 3,
	}, map[string]any{"enabled": false})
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
		t.Fatalf("start g1: %v", err)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", g1.ActualPort)
	post := func(b, user string) (int, http.Header, []byte) {
		return doHTTP(t, "POST", b+"/v1/chat/completions", map[string]string{"Content-Type": "application/json", "X-User-Id": user},
			map[string]any{"model": "llama-3-8b", "messages": []any{map[string]any{"role": "user", "content": "你好"}}})
	}
	for i := 0; i < 2; i++ {
		if st, _, body := post(base, "alice"); st != 200 {
			t.Fatalf("alice %d failed: %d %s", i, st, body)
		}
	}
	st, hdr, body := post(base, "alice")
	if st != 429 || decodeErrCode(t, body) != "daily_request_quota_exceeded" || hdr.Get("X-RateLimit-Scope") != "dailyRequestsKey" || hdr.Get("X-RateLimit-Limit") != "2" || hdr.Get("Retry-After") == "" || hdr.Get("X-RateLimit-Reset") == "" {
		t.Fatalf("alice 3rd should daily reject: %d %s hdr=%v", st, body, hdr)
	}
	if st, _, body := post(base, "bob"); st != 200 {
		t.Fatalf("bob 1 failed: %d %s", st, body)
	}
	st, hdr, body = post(base, "carol")
	if st != 429 || decodeErrCode(t, body) != "daily_global_request_quota_exceeded" || hdr.Get("X-RateLimit-Scope") != "dailyRequestsGlobal" || hdr.Get("X-RateLimit-Limit") != "3" {
		t.Fatalf("carol should global daily reject: %d %s hdr=%v", st, body, hdr)
	}
	ov := g1.buildSnapshot()
	rl := ov["rateLimit"].(map[string]any)
	quotas := rl["quotas"].(map[string]any)
	if quotas["dayRequests"] != int64(3) {
		t.Fatalf("overview quotas wrong: %+v", quotas)
	}
	if err := g1.Stop("quota-restart", 0, 150*time.Millisecond); err != nil {
		t.Fatalf("stop g1: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "quota-state.json")); err != nil {
		t.Fatalf("quota-state.json missing: %v", err)
	}
	g2 := NewGateway(Options{AuthDisabled: true, ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g2.Start(); err != nil {
		t.Fatalf("start g2: %v", err)
	}
	base2 := fmt.Sprintf("http://127.0.0.1:%d", g2.ActualPort)
	st, _, body = post(base2, "alice")
	if st != 429 || decodeErrCode(t, body) != "daily_request_quota_exceeded" {
		t.Fatalf("after restart alice should still reject: %d %s", st, body)
	}
	if q := g2.buildSnapshot()["rateLimit"].(map[string]any)["quotas"].(map[string]any); q["dayRequests"] != int64(3) {
		t.Fatalf("reloaded quotas wrong: %+v", q)
	}
	_ = g2.Stop("test", 0, 150*time.Millisecond)

	// 每月请求限额（新网关）
	gM := startRateReportGateway(t, rateReportRaw(up.URL, map[string]any{
		"enabled": true, "keyHeaders": []any{"x-user-id"}, "monthlyRequestsPerKey": 1, "monthlyRequestsGlobal": 2,
	}, map[string]any{"enabled": false}))
	baseM := fmt.Sprintf("http://127.0.0.1:%d", gM.ActualPort)
	if st, _, body := post(baseM, "ma"); st != 200 {
		t.Fatalf("ma 1 failed: %d %s", st, body)
	}
	st, hdr, body = post(baseM, "ma")
	if st != 429 || decodeErrCode(t, body) != "monthly_request_quota_exceeded" || hdr.Get("X-RateLimit-Scope") != "monthlyRequestsKey" || hdr.Get("X-RateLimit-Limit") != "1" || hdr.Get("Retry-After") == "" {
		t.Fatalf("ma 2 should monthly reject: %d %s hdr=%v", st, body, hdr)
	}
	if st, _, body := post(baseM, "mb"); st != 200 {
		t.Fatalf("mb 1 failed: %d %s", st, body)
	}
	st, hdr, body = post(baseM, "mc")
	if st != 429 || decodeErrCode(t, body) != "monthly_global_request_quota_exceeded" || hdr.Get("X-RateLimit-Scope") != "monthlyRequestsGlobal" || hdr.Get("X-RateLimit-Limit") != "2" {
		t.Fatalf("mc should global monthly reject: %d %s hdr=%v", st, body, hdr)
	}

	// Token 每日/每月限额（新网关；输入 10 + 输出 5 = 15）
	gT := startRateReportGateway(t, rateReportRaw(up.URL, map[string]any{
		"enabled": true, "keyHeaders": []any{"x-user-id"}, "dailyTokensPerKey": 12,
	}, map[string]any{"enabled": false}))
	baseT := fmt.Sprintf("http://127.0.0.1:%d", gT.ActualPort)
	if st, _, body := post(baseT, "tok"); st != 200 {
		t.Fatalf("tok 1 failed: %d %s", st, body)
	}
	st, hdr, body = post(baseT, "tok")
	if st != 429 || decodeErrCode(t, body) != "daily_token_quota_exceeded" || hdr.Get("X-RateLimit-Scope") != "dailyTokensKey" || hdr.Get("X-RateLimit-Limit") != "12" {
		t.Fatalf("tok 2 should daily token reject: %d %s hdr=%v", st, body, hdr)
	}
	putGatewayConfig(t, gT, baseT, func(c *config.Config) {
		c.RateLimit.DailyTokensPerKey = 0
		c.RateLimit.MonthlyTokensPerKey = 12
	})
	st, hdr, body = post(baseT, "tok")
	if st != 429 || decodeErrCode(t, body) != "monthly_token_quota_exceeded" || hdr.Get("X-RateLimit-Scope") != "monthlyTokensKey" {
		t.Fatalf("tok 3 should monthly token reject: %d %s hdr=%v", st, body, hdr)
	}
	putGatewayConfig(t, gT, baseT, func(c *config.Config) {
		c.RateLimit.MonthlyTokensPerKey = 0
		c.RateLimit.MonthlyTokensGlobal = 12
	})
	st, hdr, body = post(baseT, "other")
	if st != 429 || decodeErrCode(t, body) != "monthly_global_token_quota_exceeded" || hdr.Get("X-RateLimit-Scope") != "monthlyTokensGlobal" {
		t.Fatalf("other should monthly global token reject: %d %s hdr=%v", st, body, hdr)
	}
	// 全局每日 Token 限额（新网关）
	gD := startRateReportGateway(t, rateReportRaw(up.URL, map[string]any{
		"enabled": true, "keyHeaders": []any{"x-user-id"}, "dailyTokensGlobal": 12,
	}, map[string]any{"enabled": false}))
	baseD := fmt.Sprintf("http://127.0.0.1:%d", gD.ActualPort)
	if st, _, body := post(baseD, "dx"); st != 200 {
		t.Fatalf("dx 1 failed: %d %s", st, body)
	}
	st, hdr, body = post(baseD, "dy")
	if st != 429 || decodeErrCode(t, body) != "daily_global_token_quota_exceeded" || hdr.Get("X-RateLimit-Scope") != "dailyTokensGlobal" {
		t.Fatalf("dy should daily global token reject: %d %s hdr=%v", st, body, hdr)
	}
	_ = upstreamReqs
}

func rawTCPExchange(t *testing.T, addr, raw string) []byte {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = conn.Write([]byte(raw))
	buf, err := io.ReadAll(conn)
	if err != nil && len(buf) == 0 {
		return buf
	}
	return buf
}

func TestGatewayIPBlockIntegrationGo(t *testing.T) {
	up, upstreamReqs := quotaTestUpstream(t)
	defer up.Close()
	g := startRateReportGateway(t, rateReportRaw(up.URL, nil, map[string]any{"enabled": false}))
	// 更新 ipBlock 配置（通过配置文件热更新）
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	putGatewayConfig(t, g, base, func(c *config.Config) {
		c.IPBlock.Enabled = true
		c.IPBlock.Rules = []string{"203.0.113.0/24", "198.51.100.10-198.51.100.20", "172.16.*.*", "2001:db8::/32"}
	})
	addr := fmt.Sprintf("127.0.0.1:%d", g.ActualPort)
	body := `{"model":"llama-3-8b","messages":[{"role":"user","content":"blocked"}]}`
	blockedCases := []string{
		"GET /healthz HTTP/1.1\r\nHost: gw\r\nX-Forwarded-For: 203.0.113.7\r\nConnection: close\r\n\r\n",
		fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: gw\r\nContent-Type: application/json\r\nX-Forwarded-For: 198.51.100.15, 10.0.0.1\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body),
		"GET /api/overview HTTP/1.1\r\nHost: gw\r\nX-Real-IP: 172.16.5.9\r\nConnection: close\r\n\r\n",
		"GET /v1/models HTTP/1.1\r\nHost: gw\r\nX-Forwarded-For: 2001:db8::1\r\nConnection: close\r\n\r\n",
	}
	for i, raw := range blockedCases {
		received := rawTCPExchange(t, addr, raw)
		if len(received) != 0 {
			t.Fatalf("blocked request %d should receive no HTTP response, got %q", i, string(received[:minInt(len(received), 80)]))
		}
	}
	if *upstreamReqs != 0 {
		t.Fatalf("blocked requests should not reach upstream, got %d", *upstreamReqs)
	}
	for _, ip := range []string{"198.51.100.21", "172.17.0.1", "10.1.2.3", "2001:db9::1"} {
		st, _, b := doHTTP(t, "GET", base+"/healthz", map[string]string{"X-Forwarded-For": ip}, nil)
		if st != 200 || !bytes.Contains(b, []byte(`"ok":true`)) {
			t.Fatalf("allowed ip %s should pass: %d %s", ip, st, b)
		}
	}
	st, _, b := doHTTP(t, "POST", base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json", "X-Forwarded-For": "198.51.100.21"},
		map[string]any{"model": "llama-3-8b", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if st != 200 {
		t.Fatalf("allowed chat should pass: %d %s", st, b)
	}
	if *upstreamReqs != 1 {
		t.Fatalf("upstream requests should be 1, got %d", *upstreamReqs)
	}
	ov := g.buildSnapshot()
	ipb := ov["ipBlock"].(map[string]any)
	if ipb["enabled"] != true || ipb["ruleCount"] != 4 || ipb["blocked"] != int64(4) {
		t.Fatalf("overview ipBlock wrong: %+v", ipb)
	}
	logs := g.Logger.Query(loggerQueryOptions("", "", "", "", "[IP屏蔽]", "", 20)).Logs
	if len(logs) < 1 || logs[0].IP() == "" {
		t.Fatalf("IP block logs wrong: %+v", logs)
	}
	// 非法规则 400
	cur := *g.Config()
	cur.IPBlock.Rules = []string{"not-an-ip"}
	cb, _ := json.Marshal(cur)
	var rawBad map[string]any
	dec := json.NewDecoder(bytes.NewReader(cb))
	dec.UseNumber()
	_ = dec.Decode(&rawBad)
	st, _, b = doHTTP(t, "PUT", base+"/api/config", map[string]string{"Content-Type": "application/json"}, map[string]any{"config": rawBad})
	if st != 400 || !bytes.Contains(b, []byte("IP 屏蔽规则无效")) {
		t.Fatalf("invalid IP rule should 400: %d %s", st, b)
	}
	// 热更新清空规则后原被屏蔽 IP 恢复
	putGatewayConfig(t, g, base, func(c *config.Config) { c.IPBlock.Rules = []string{} })
	st, _, b = doHTTP(t, "GET", base+"/healthz", map[string]string{"X-Forwarded-For": "203.0.113.7"}, nil)
	if st != 200 {
		t.Fatalf("after clearing rules blocked IP should pass: %d %s", st, b)
	}
}
