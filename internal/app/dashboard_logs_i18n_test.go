package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/logger"
)

func TestBrowserEnglishDashboardLogsI18nGo(t *testing.T) {
	if strings.TrimSpace(os.Getenv("AIRU_SKIP_BROWSER_TEST")) != "" {
		t.Skip("browser test disabled via AIRU_SKIP_BROWSER_TEST")
	}
	bin := findBrowserBinary()
	if bin == "" {
		t.Skip("no browser binary")
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "vllm:num_requests_running 3\nvllm:num_requests_waiting 1\nvllm:gpu_cache_usage_perc 0.42\nvllm:gpu_prefix_cache_hit_rate 0.77\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
	}))
	defer promSrv.Close()
	raw := map[string]any{
		"logging":        map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector":      map[string]any{"directIntervalMs": 60000, "promIntervalMs": 60000, "staleAfterMs": 120000, "directTimeoutMs": 2000, "promQueryTimeoutMs": 2000},
		"watchdog":       map[string]any{"intervalMs": 60000},
		"rateLimit":      map[string]any{"enabled": true, "rpmGlobal": 2, "windowMs": 60000, "keyHeaders": []any{"authorization"}, "keyFallbackToIp": true},
		"vip":            map[string]any{"enabled": true, "tokens": []any{"vip-test-token"}, "bypassRateLimit": true},
		"lowPriorityIps": map[string]any{"enabled": true, "rules": []any{"127.0.0.1"}},
		"upstreams": []any{
			map[string]any{"id": "u1", "name": "Ascend-910B-01", "baseUrl": up.URL, "monitor": map[string]any{"npuEnabled": true, "npuSourceId": "ds1", "npuTarget": "10.0.0.1:9100", "vllmMode": "direct"}},
			map[string]any{"id": "u2", "name": "Ascend-910B-02", "baseUrl": up.URL, "enabled": false, "monitor": map[string]any{"npuEnabled": true, "npuSourceId": "ds1", "npuTarget": "10.0.0.2:9100", "vllmMode": "direct"}},
		},
		"models":      []any{map[string]any{"name": "deepseek-v3", "upstreams": []any{"u1", "u2"}, "note": "primary", "tokenSchedule": map[string]any{"allDayTokens": []any{"key-a"}, "offPeakTokens": []any{"key-b"}}}},
		"datasources": []any{map[string]any{"id": "ds1", "name": "Prom-A", "url": promSrv.URL, "auth": "none"}},
	}
	t.Setenv("AIRU_SUPERVISED", "1")
	g, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	sup := map[string]any{"supervisorPid": 4242, "restarts": 3, "workerPid": os.Getpid()}
	sb, _ := json.Marshal(sup)
	if err := os.WriteFile(filepath.Join(g.DataDir, "supervisor.json"), sb, 0o600); err != nil {
		t.Fatalf("write supervisor.json: %v", err)
	}

	// Wait for the initial collector run to finish (all empty Prometheus results set a warning).
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(5 * time.Second)
	lastTotal := int64(-1)
	for time.Now().Before(deadline) {
		resp, err := client.Get(base + "/api/overview")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			var ov map[string]any
			_ = json.Unmarshal(body, &ov)
			dsList, _ := ov["datasources"].([]any)
			total := int64(-1)
			warn := ""
			if len(dsList) > 0 {
				d, _ := dsList[0].(map[string]any)
				if v, ok := d["totalQueries"].(float64); ok {
					total = int64(v)
				}
				warn, _ = d["lastWarning"].(string)
			}
			s := string(body)
			if total > 0 && total == lastTotal && warn != "" && strings.Contains(s, `"status":"ok"`) {
				break
			}
			lastTotal = total
		}
		time.Sleep(100 * time.Millisecond)
	}
	g.Watchdog.mu.Lock()
	g.Watchdog.issues = []string{"事件循环延迟 3200ms ≥ 1500 ms"}
	g.Watchdog.mu.Unlock()

	chatBody := `{"model":"deepseek-v3","messages":[{"role":"user","content":"hello"}]}`
	send := func(hdr map[string]string) {
		req, _ := http.NewRequest(http.MethodPost, base+"/v1/chat/completions", strings.NewReader(chatBody))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}
	send(map[string]string{"X-Forwarded-For": "127.0.0.1"})
	send(map[string]string{"X-Forwarded-For": "127.0.0.1"})
	send(map[string]string{"X-Forwarded-For": "127.0.0.1"})
	send(map[string]string{"Authorization": "Bearer vip-test-token", "X-Forwarded-For": "127.0.0.2"})
	time.Sleep(150 * time.Millisecond)

	g.Logger.Config("[配置] 已热更新（revision 7）：模型 1 个、实例 2 个、数据源 1 个")
	g.Logger.Admin("[登录] 用户「admin」登录成功（password，127.0.0.1）")
	g.Logger.Collector("warn", "[采集] 实例「Ascend-910B-02」直连 /metrics 失败：未在 /metrics 中找到 vLLM 指标（running / waiting / kv cache），vLLM 指标改用网关本地飞行中 Token 估算")
	g.Logger.Collector("warn", "[采集] 实例「Ascend-910B-02」指标 npuUtil 无数据（数据源「Prom-A」）。请检查数据源查询模板、target 或对应 exporter 是否上报该指标。")
	g.Logger.Watchdog("warn", "[看门狗] 检测到异常（事件循环延迟 3200ms ≥ 1500 ms），连续 1/3 次")
	g.Logger.Watchdog("error", "[看门狗] 连续 3 次检测异常：事件循环延迟 3200ms ≥ 1500 ms；内存 RSS 2100 MB 超过上限 2048 MB，触发自愈重启")
	g.Logger.Proxy("warn", "[连接池] [trace-1] 实例「Ascend-910B-02」动态并发上限 6 → 4（请求失败/超时）")
	g.Logger.Proxy("warn", "[护栏] [trace-2] model=deepseek-v3 拦截（guardrail_prompt_injection）：请求疑似包含提示词注入内容，已被护栏拦截")
	g.Logger.Info("[报表] 开始记录「peak」，最长记录 5 分钟")
	g.Logger.Info("[报表] 停止记录「peak」（manual），共 12 个采样点、300 秒")
	g.Logger.Proxy("warn", "[限流] [trace-3] 模型=deepseek-v3 拒绝（rate_limit_global_rpm_exceeded / rpmGlobal）：网关总请求频率超限：每 60 秒最多 2 次请求（当前窗口已用 3 次）")
	g.Logger.Collector("warn", "[采集] 实例「Ascend-910B-02」直连 /metrics 失败：请求超时（3000ms），vLLM 指标改用网关本地飞行中 Token 估算")
	g.Logger.Collector("warn", "[采集] 普罗数据源「Prom-A」查询失败：Prometheus 查询超时（3000ms）")
	g.Logger.Collector("warn", "[采集] 实例「Ascend-910B-02」NPU 查询模板解析失败：IP 段无效：10.0.0.999")
	g.Logger.Collector("warn", "[采集] 实例「Ascend-910B-02」vLLM 查询解析失败：Prometheus 返回的不是有效 JSON")
	g.Logger.Retry(logger.RetryInfo{TraceID: "trace-4", Model: "deepseek-v3", UpstreamID: "u2", UpstreamName: "Ascend-910B-02", Attempt: 1, MaxAttempts: 2, Message: "连接上游超时（3000ms）"})
	g.Logger.Done(logger.DoneInfo{TraceID: "trace-5", Model: "deepseek-v3", UpstreamID: "u2", UpstreamName: "Ascend-910B-02", Status: 504, TotalMs: 30000, Attempt: 1, UpstreamError: true, Error: "上游 30s 无响应"})
	g.Logger.Done(logger.DoneInfo{TraceID: "trace-6", Model: "deepseek-v3", UpstreamID: "u2", UpstreamName: "Ascend-910B-02", Status: 502, TotalMs: 1200, Attempt: 1, UpstreamError: true, Error: "上游请求失败：connection refused"})
	g.Logger.Proxy("warn", "[熔断] 实例「Ascend-910B-02」请求失败：连接上游超时（3000ms），进入 3000ms 冷却")
	g.Logger.Proxy("warn", "[连接池] [trace-7] 实例「Ascend-910B-02」模型「deepseek-v3」VIP 连接池排队已满（上限 6，队列上限 2）")
	g.Logger.Proxy("warn", "[钩子] [trace-8] model=deepseek-v3 前置钩子调用失败：hook HTTP 500（failureMode=open）")
	g.Logger.Proxy("warn", "[审核] [trace-9] model=deepseek-v3 审核服务调用失败（fail-open）：审核服务返回 HTTP 502：bad gateway")
	g.Logger.Proxy("warn", "[忙闲时] [trace-10] Key「test-key」在忙时访问仅闲时模型「deepseek-v3」被拒绝")
	g.Logger.Proxy("warn", "[模型发现] 实例 u2 探测 /v1/models 失败：请求超时（3000ms）")
	g.Logger.Info("[系统] 正在停止服务（watchdog: 连续 1 次检测异常：事件循环延迟 3200ms ≥ 1500 ms），最多等待 1200ms 让在途请求结束…")
	g.Logger.Info("[系统] 服务已停止（watchdog: 连续 1 次检测异常：事件循环延迟 3200ms ≥ 1500 ms）")
	g.Logger.Warn("[上游] 实例「Ascend-910B-02」TLS 配置加载失败：读取自定义 CA 失败：open /tmp/ca.pem: no such file or directory（已降级为默认 TLS 传输）")
	g.Logger.Warn("[分布式] 初始化失败：redis 地址未配置")
	g.Logger.Warn("[登录] LDAP 认证失败（alice）：LDAP 用户名或密码错误")
	g.Logger.Proxy("warn", "[路由] [trace-11] 模型「unknown」未在当前端口 8000开放（当前端口可用模型：无）")

	newProxy := func(cookie string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/logs/stream" {
				resp, err := client.Get(base + "/api/logs?limit=100")
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadGateway)
					return
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				var qr struct {
					Logs []json.RawMessage `json:"logs"`
				}
				_ = json.Unmarshal(body, &qr)
				arr, _ := json.Marshal(qr.Logs)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(200)
				_, _ = fmt.Fprintf(w, "event: logs\ndata: %s\n\n", arr)
				return
			}
			req, err := http.NewRequestWithContext(r.Context(), r.Method, base+r.URL.RequestURI(), r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			for k, vals := range r.Header {
				for _, v := range vals {
					req.Header.Add(k, v)
				}
			}
			if cookie != "" {
				req.Header.Set("Cookie", cookie)
			}
			resp, err := client.Do(req)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			for k, vals := range resp.Header {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(resp.StatusCode)
			_, _ = io.Copy(w, resp.Body)
		}))
	}
	proxy := newProxy("")
	defer proxy.Close()

	cjk := regexp.MustCompile(`[\p{Han}]`)
	langBtn := regexp.MustCompile(`(?s)<button[^>]*id="lang-btn"[^>]*>.*?</button>`)
	scan := func(name, dom string) {
		clean := langBtn.ReplaceAllString(dom, "")
		matches := cjk.FindAllStringIndex(clean, -1)
		if len(matches) == 0 {
			return
		}
		var b strings.Builder
		seen := map[string]bool{}
		for _, m := range matches {
			lo := m[0] - 80
			if lo < 0 {
				lo = 0
			}
			hi := m[1] + 120
			if hi > len(clean) {
				hi = len(clean)
			}
			snip := clean[lo:hi]
			if !seen[snip] && b.Len() < 5000 {
				seen[snip] = true
				b.WriteString(" ... " + snip + " ...\n")
			}
		}
		t.Errorf("%s has %d CJK chars in English DOM:\n%s", name, len(matches), b.String())
	}
	scan("dashboard", dumpBrowserDOM(t, bin, proxy.URL+"/#/dashboard"))
	scan("logs", dumpBrowserDOM(t, bin, proxy.URL+"/#/logs"))
	g.mu.Lock()
	if st := g.dsStatuses["ds1"]; st != nil {
		st.LastWarning = ""
		st.LastError = "Prometheus 查询超时（3000ms）"
		st.FailedQueries = 2
	}
	g.mu.Unlock()
	scan("dashboard-ds-error", dumpBrowserDOM(t, bin, proxy.URL+"/#/dashboard"))
	for _, route := range []string{"models", "upstreams", "datasources", "reports", "playground"} {
		scan("page-"+route, dumpBrowserDOM(t, bin, proxy.URL+"/#/"+route))
	}

	st, loginOut, hdr := loginAPI(t, base, DefaultAdminUser, DefaultAdminPassword, "")
	if st != 200 {
		t.Fatalf("admin login failed: %d %v", st, loginOut)
	}
	cookie := ""
	for _, sc := range hdr.Values("Set-Cookie") {
		if i := strings.Index(sc, ";"); i > 0 {
			sc = sc[:i]
		}
		if strings.HasPrefix(sc, SessionCookieName+"=") {
			cookie = sc
		}
	}
	if cookie == "" {
		t.Fatalf("admin login missing cookie")
	}
	adminProxy := newProxy(cookie)
	defer adminProxy.Close()
	for _, route := range []string{"settings", "keys", "billing", "audit"} {
		scan("admin-"+route, dumpBrowserDOM(t, bin, adminProxy.URL+"/#/"+route))
	}
}
