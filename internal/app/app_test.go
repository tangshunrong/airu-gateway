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
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func TestAnalyzeRequest(t *testing.T) {
	// 正常 JSON：提取 model/stream，计入中文与英文内容
	body := []byte(`{"model":"llama-3-8b","stream":true,"messages":[{"role":"user","content":"你好，请做一个简单的自我介绍 hello world"}],"max_tokens":128}`)
	r := analyzeRequest(body)
	if r.Model != "llama-3-8b" || !r.Stream || !r.Parsed || r.PromptTokens <= 0 {
		t.Fatalf("analyze basic wrong: %+v", r)
	}
	if r.MaxTokens == nil || *r.MaxTokens != 128 {
		t.Fatalf("max tokens wrong: %+v", r.MaxTokens)
	}
	// 图片 content part 按固定 256 Token 计，不计 base64
	img := `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"描述图片"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + strings.Repeat("A", 5000) + `"}}]}]}`
	rImg := analyzeRequest([]byte(img))
	if rImg.Images != 1 || rImg.PromptTokens < 256 || rImg.PromptTokens > 400 {
		t.Fatalf("image token estimate wrong: images=%d tokens=%d", rImg.Images, rImg.PromptTokens)
	}
	// 非法 JSON：正则提取 model/stream
	bad := []byte(`{"model":"fallback-model", "stream": true, "messages": [`)
	rBad := analyzeRequest(bad)
	if rBad.Model != "fallback-model" || !rBad.Stream || rBad.Parsed || rBad.PromptTokens < 1 {
		t.Fatalf("fallback analyze wrong: %+v", rBad)
	}
	// token id prompt 数组
	prompt := []byte(`{"model":"m","prompt":[1,2,3,4,5,6,7,8,9,10]}`)
	rP := analyzeRequest(prompt)
	if rP.PromptTokens < 10 {
		t.Fatalf("prompt token ids should count overhead: %+v", rP)
	}
	// tools 计入
	withTools := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"get_weather","description":"查询天气","parameters":{"type":"object"}}}]}`)
	if analyzeRequest(withTools).PromptTokens <= rP.PromptTokens {
		t.Fatalf("tools should add tokens")
	}
}

func TestTestUpstreamCases(t *testing.T) {
	// 正常 /v1/models
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m1"},{"id":"m2"}]}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	res := testUpstream(srv.URL, "", 2000)
	if res["ok"] != true || res["modelCount"] != float64(2) && res["modelCount"] != 2 {
		t.Fatalf("normal upstream test wrong: %+v", res)
	}
	// 404 → 可达但无 /v1/models
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
	}))
	defer srv404.Close()
	res404 := testUpstream(srv404.URL+"/prefix", "", 2000)
	if res404["ok"] != true || res404["noModelsEndpoint"] != true || res404["status"] != 404 {
		t.Fatalf("404 upstream test wrong: %+v", res404)
	}
	note, _ := res404["note"].(string)
	if !strings.Contains(note, "未提供 /v1/models") {
		t.Fatalf("404 note wrong: %q", note)
	}
	// 500 → 失败
	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte("server error"))
	}))
	defer srv500.Close()
	res500 := testUpstream(srv500.URL, "", 2000)
	if res500["ok"] != false || !strings.Contains(fmt.Sprint(res500["error"]), "HTTP 500") {
		t.Fatalf("500 upstream test wrong: %+v", res500)
	}
	// 非法 URL / 连接拒绝
	if r := testUpstream("ftp://bad", "", 1000); r["ok"] != false {
		t.Fatalf("invalid url should fail: %+v", r)
	}
	if r := testUpstream("", "", 1000); r["ok"] != false {
		t.Fatalf("empty url should fail: %+v", r)
	}
	if r := testUpstream("http://127.0.0.1:1", "", 1000); r["ok"] != false {
		t.Fatalf("connection refused should fail: %+v", r)
	}
}

func doHTTP(t *testing.T, method, url string, headers map[string]string, body any) (int, http.Header, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		if s, ok := body.(string); ok {
			rdr = strings.NewReader(s)
		} else {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, data
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return p
}

func TestGatewayProxyRetryListenersLogs(t *testing.T) {
	var failCalls atomic.Int32
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			w.WriteHeader(200)
			fl.Flush()
			time.Sleep(60 * time.Millisecond)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"你\"}}]}\n\n"))
			fl.Flush()
			time.Sleep(50 * time.Millisecond)
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from:A"}}]}`))
	}))
	defer upA.Close()
	upC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failCalls.Add(1)
		w.WriteHeader(503)
		_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
	}))
	defer upC.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	port := freePort(t)
	extraPort := freePort(t)
	for extraPort == port {
		extraPort = freePort(t)
	}
	rawCfg := map[string]any{
		"collector": map[string]any{"directIntervalMs": 1000, "directTimeoutMs": 500, "promIntervalMs": 500, "promQueryTimeoutMs": 500, "staleAfterMs": 10000},
		"logging":   map[string]any{"ringSize": 1000, "stdout": false, "flushIntervalMs": 60, "maxStreamClients": 10},
		"proxy":     map[string]any{"maxBodyBytes": 1024 * 1024, "connectTimeoutMs": 500, "upstreamIdleTimeoutMs": 10000, "maxSocketsPerHost": 20},
		"watchdog":  map[string]any{"intervalMs": 2000, "maxRssMb": 2048, "eventLoopLagWarnMs": 1500, "unhealthyThreshold": 3},
		"scheduler": map[string]any{"maxAttempts": 2, "failureCooldownMs": 100, "retryOnStatuses": []any{502, 503, 504}},
		"upstreams": []any{
			map[string]any{"id": "ua", "name": "A", "baseUrl": upA.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "uc", "name": "C", "baseUrl": upC.URL, "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{
			map[string]any{"name": "model-a", "upstreams": []any{"ua"}},
			map[string]any{"name": "model-c", "upstreams": []any{"ua", "uc"}},
		},
	}
	cfg, err := config.NormalizeConfig(rawCfg)
	if err != nil {
		t.Fatalf("normalize config: %v", err)
	}
	if err := config.SaveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	g := NewGateway(Options{AuthDisabled: true, ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: port})
	if _, err := g.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() {
		_ = g.Stop("test", 0, 150*time.Millisecond)
	}()
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)

	// health + static + /v1/models
	status, _, body := doHTTP(t, "GET", base+"/healthz", nil, nil)
	if status != 200 || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("healthz: %d %s", status, body)
	}
	status, _, body = doHTTP(t, "GET", base+"/assets/app.js", nil, nil)
	if status != 200 || !strings.Contains(string(body), "listener-add") {
		t.Fatalf("static app.js: %d", status)
	}
	status, _, body = doHTTP(t, "GET", base+"/v1/models", nil, nil)
	if status != 200 {
		t.Fatalf("/v1/models: %d %s", status, body)
	}
	var modelsResp struct {
		Data []struct{ ID string } `json:"data"`
	}
	_ = json.Unmarshal(body, &modelsResp)
	if len(modelsResp.Data) != 2 {
		t.Fatalf("models count wrong: %s", body)
	}

	// 非流式 + IP 日志
	status, hdr, body := doHTTP(t, "POST", base+"/v1/chat/completions",
		map[string]string{"Content-Type": "application/json", "X-Forwarded-For": "203.0.113.9, 10.0.0.1"},
		map[string]any{"model": "model-a", "messages": []any{map[string]any{"role": "user", "content": "你好"}}})
	if status != 200 || !strings.Contains(string(body), "from:A") {
		t.Fatalf("chat A: %d %s", status, body)
	}
	if hdr.Get("X-Gateway-Upstream-Id") != "ua" || hdr.Get("X-Gateway-Model") != "model-a" || hdr.Get("X-Gateway-Trace-Id") == "" {
		t.Fatalf("gateway headers wrong: %v", hdr)
	}

	// 首字节前 503 重试到 A
	status, hdr, body = doHTTP(t, "POST", base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "model-c", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if status != 200 || !strings.Contains(string(body), "from:A") || hdr.Get("X-Gateway-Attempt") != "2" {
		t.Fatalf("retry failover wrong: %d %v %s", status, hdr, body)
	}
	if failCalls.Load() != 1 {
		t.Fatalf("C should be called once, got %d", failCalls.Load())
	}

	// SSE 流式
	t0 := time.Now()
	req, _ := http.NewRequest("POST", base+"/v1/chat/completions", strings.NewReader(`{"model":"model-a","stream":true,"messages":[{"role":"user","content":"stream"}]}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("stream request: %v", err)
	}
	firstByteAt := time.Time{}
	buf := make([]byte, 4096)
	var streamBuf strings.Builder
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if firstByteAt.IsZero() {
				firstByteAt = time.Now()
			}
			streamBuf.Write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	_ = resp.Body.Close()
	total := time.Since(t0)
	if resp.StatusCode != 200 || !strings.Contains(streamBuf.String(), "[DONE]") {
		t.Fatalf("stream bad: %d %s", resp.StatusCode, streamBuf.String())
	}
	if !firstByteAt.IsZero() && firstByteAt.Sub(t0) >= total-30*time.Millisecond {
		t.Fatalf("SSE should stream before finish: first=%v total=%v", firstByteAt.Sub(t0), total)
	}

	// 日志：route/done 带 IP
	logs := g.Logger.Query(loggerQueryOptions("", "done", "model-a", "", "", "", 10))
	if len(logs.Logs) == 0 || logs.Logs[0].GetString("ip") != "203.0.113.9" {
		t.Fatalf("done log ip wrong: %+v", logs.Logs)
	}
	rlogs := g.Logger.Query(loggerQueryOptions("", "route", "model-a", "", "", "", 10))
	if len(rlogs.Logs) == 0 || rlogs.Logs[0].GetString("ip") != "203.0.113.9" || rlogs.Logs[0].Ts <= 0 {
		t.Fatalf("route log ip/ts wrong: %+v", rlogs.Logs)
	}

	// 热更新监听端口
	status, _, body = doHTTP(t, "GET", base+"/api/config", nil, nil)
	if status != 200 {
		t.Fatalf("get config: %d", status)
	}
	var cfgResp struct {
		Config   map[string]any `json:"config"`
		Revision int64          `json:"revision"`
	}
	_ = json.Unmarshal(body, &cfgResp)
	cfgResp.Config["listeners"] = []any{map[string]any{"port": extraPort, "host": "", "models": []any{"model-a"}}}
	status, _, body = doHTTP(t, "PUT", base+"/api/config", map[string]string{"Content-Type": "application/json"}, map[string]any{"config": cfgResp.Config})
	if status != 200 {
		t.Fatalf("put config listener: %d %s", status, body)
	}
	extraBase := fmt.Sprintf("http://127.0.0.1:%d", extraPort)
	status, _, body = doHTTP(t, "GET", extraBase+"/v1/models", nil, nil)
	if status != 200 || !strings.Contains(string(body), "model-a") || strings.Contains(string(body), "model-c") {
		t.Fatalf("extra port models: %d %s", status, body)
	}
	status, _, body = doHTTP(t, "GET", base+"/v1/models", nil, nil)
	if status != 404 || !strings.Contains(string(body), "port_not_configured") {
		t.Fatalf("main port should be admin-only: %d %s", status, body)
	}
	status, _, body = doHTTP(t, "POST", extraBase+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "model-c", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if status != 404 || !strings.Contains(string(body), "model_port_mismatch") {
		t.Fatalf("cross port should 404 mismatch: %d %s", status, body)
	}
	// 端口冲突回滚：把监听端口设为 mock 上游已占用端口
	busyAddr := strings.TrimPrefix(upA.URL, "http://")
	_, portStr, _ := net.SplitHostPort(busyAddr)
	var busyPort int
	_, _ = fmt.Sscanf(portStr, "%d", &busyPort)
	// 重新读取当前配置
	_, _, body = doHTTP(t, "GET", base+"/api/config", nil, nil)
	_ = json.Unmarshal(body, &cfgResp)
	cfgResp.Config["listeners"] = []any{map[string]any{"port": busyPort, "host": "", "models": []any{"model-a"}}}
	status, _, body = doHTTP(t, "PUT", base+"/api/config", map[string]string{"Content-Type": "application/json"}, map[string]any{"config": cfgResp.Config})
	if status != 400 || !strings.Contains(string(body), "已被占用") {
		t.Fatalf("busy port should 400: %d %s", status, body)
	}
	// 旧端口仍可用
	status, _, body = doHTTP(t, "GET", extraBase+"/v1/models", nil, nil)
	if status != 200 {
		t.Fatalf("existing listener should stay after rollback: %d %s", status, body)
	}
	// 快照字段
	status, _, body = doHTTP(t, "GET", base+"/api/overview", nil, nil)
	if status != 200 || !strings.Contains(string(body), `"fullScale"`) || !strings.Contains(string(body), `"listeners"`) {
		t.Fatalf("overview missing fields: %d", status)
	}
	_ = os.Remove(cfgPath)
}

func TestGatewaySessionAffinity(t *testing.T) {
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from:A"}}]}`))
	}))
	defer upA.Close()
	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"from:B"}}]}`))
	}))
	defer upB.Close()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	rawCfg := map[string]any{
		"collector": map[string]any{"directIntervalMs": 1000, "directTimeoutMs": 500, "promIntervalMs": 500, "promQueryTimeoutMs": 500, "staleAfterMs": 10000},
		"logging":   map[string]any{"ringSize": 1000, "stdout": false, "flushIntervalMs": 60, "maxStreamClients": 10},
		"affinity":  map[string]any{"enabled": true, "ttlMs": 60000, "maxEntries": 1000, "contentHash": true, "streamOnly": false},
		"upstreams": []any{
			map[string]any{"id": "ua", "name": "A", "baseUrl": upA.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "ub", "name": "B", "baseUrl": upB.URL, "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{map[string]any{"name": "model-a", "upstreams": []any{"ua", "ub"}}},
	}
	cfg, err := config.NormalizeConfig(rawCfg)
	if err != nil {
		t.Fatalf("normalize config: %v", err)
	}
	if err := config.SaveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	g := NewGateway(Options{AuthDisabled: true, ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = g.Stop("test", 0, 150*time.Millisecond) }()
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	H := map[string]string{"Content-Type": "application/json"}
	chat := func(extra map[string]string, body map[string]any) (int, http.Header, []byte) {
		hdrs := map[string]string{"Content-Type": "application/json"}
		for k, v := range extra {
			hdrs[k] = v
		}
		_ = H
		return doHTTP(t, "POST", base+"/v1/chat/completions", hdrs, body)
	}
	// 请求头会话 ID：同一会话第二次仍粘在同一实例
	status, hdr, body := chat(map[string]string{"X-Session-Id": "sess-go-1"}, map[string]any{"model": "model-a", "messages": []any{map[string]any{"role": "user", "content": "turn one"}}})
	if status != 200 {
		t.Fatalf("first session request: %d %s", status, body)
	}
	first := hdr.Get("X-Gateway-Upstream-Id")
	if first != "ua" && first != "ub" {
		t.Fatalf("unexpected upstream id %q", first)
	}
	status, hdr, body = chat(map[string]string{"X-Session-Id": "sess-go-1"}, map[string]any{"model": "model-a", "messages": []any{map[string]any{"role": "user", "content": "turn two completely different"}}})
	if status != 200 {
		t.Fatalf("second session request: %d %s", status, body)
	}
	if got := hdr.Get("X-Gateway-Upstream-Id"); got != first {
		t.Fatalf("session affinity not sticky: first=%s second=%s", first, got)
	}
	rlogs := g.Logger.Query(loggerQueryOptions("", "route", "model-a", "", "", "", 5))
	if len(rlogs.Logs) == 0 {
		t.Fatalf("no route logs")
	}
	last := rlogs.Logs[len(rlogs.Logs)-1]
	if last.GetString("reason") != "affinity" {
		t.Fatalf("route reason should be affinity, got %+v", last.Extra)
	}
	if aff, _ := last.Extra["affinity"].(bool); !aff {
		t.Fatalf("route affinity flag should be true: %+v", last.Extra)
	}
	if last.Extra["upstreamId"] != first {
		t.Fatalf("route log upstream mismatch")
	}
	// 内容指纹：无会话头时首条 user 消息相同 → 多轮粘性
	status, hdr, body = chat(nil, map[string]any{"model": "model-a", "messages": []any{map[string]any{"role": "user", "content": "content-root-go"}}})
	if status != 200 {
		t.Fatalf("first content request: %d %s", status, body)
	}
	contentFirst := hdr.Get("X-Gateway-Upstream-Id")
	status, hdr, body = chat(nil, map[string]any{"model": "model-a", "messages": []any{
		map[string]any{"role": "user", "content": "content-root-go"},
		map[string]any{"role": "assistant", "content": "ok"},
		map[string]any{"role": "user", "content": "follow up"},
	}})
	if status != 200 {
		t.Fatalf("followup request: %d %s", status, body)
	}
	if got := hdr.Get("X-Gateway-Upstream-Id"); got != contentFirst {
		t.Fatalf("content affinity not sticky: first=%s second=%s", contentFirst, got)
	}
	// 请求体 session_id 优先于内容指纹
	status, hdr, _ = chat(nil, map[string]any{"model": "model-a", "session_id": "body-go", "messages": []any{map[string]any{"role": "user", "content": "body one"}}})
	if status != 200 {
		t.Fatalf("body session request failed")
	}
	bodyFirst := hdr.Get("X-Gateway-Upstream-Id")
	status, hdr, _ = chat(nil, map[string]any{"model": "model-a", "session_id": "body-go", "messages": []any{map[string]any{"role": "user", "content": "different text"}}})
	if status != 200 || hdr.Get("X-Gateway-Upstream-Id") != bodyFirst {
		t.Fatalf("body field affinity not sticky")
	}
}
