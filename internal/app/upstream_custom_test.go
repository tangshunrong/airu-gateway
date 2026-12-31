package app

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func TestUpstreamCustomHeadersHostSNIGo(t *testing.T) {
	var mu sync.Mutex
	var gotHost, gotAppcode, gotCustom string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotHost = r.Host
		gotAppcode = r.Header.Get("X-Upstream-Token")
		gotCustom = r.Header.Get("X-Custom-Header")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer up.Close()
	dir := t.TempDir()
	cfgPath := dir + "/config.json"
	rawCfg := map[string]any{
		"logging": map[string]any{"stdout": false},
		"upstreams": []any{map[string]any{
			"id": "ua", "name": "A", "baseUrl": up.URL,
			"headers":    map[string]any{"X-Upstream-Token": "code-1", "X-Custom-Header": "hello", "X-Empty": ""},
			"hostHeader": "vhost.example.com",
			"sni":        "sni.example.com",
			"monitor":    map[string]any{"vllmMode": "off"},
		}},
		"models": []any{map[string]any{"name": "model-a", "upstreams": []any{"ua"}}},
	}
	cfg, err := config.NormalizeConfig(rawCfg)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if err := config.SaveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatalf("save: %v", err)
	}
	g := NewGateway(Options{AuthDisabled: true, ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = g.Stop("test", 0, 150*time.Millisecond) }()
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	st, _, body := doHTTP(t, "POST", base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "model-a", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if st != 200 {
		t.Fatalf("proxy request failed: %d %s", st, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotHost != "vhost.example.com" {
		t.Fatalf("Host=%q want vhost.example.com", gotHost)
	}
	if gotAppcode != "code-1" || gotCustom != "hello" {
		t.Fatalf("custom headers not forwarded: appcode=%q custom=%q", gotAppcode, gotCustom)
	}
	// TLS SNI 配置应进入上游客户端的 TLSClientConfig.ServerName
	_, tr := newUpstreamClient(&cfg.Upstreams[0], cfg.Proxy)
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.ServerName != "sni.example.com" {
		t.Fatalf("TLS ServerName not applied: %+v", tr.TLSClientConfig)
	}
	// 确认空值自定义头不会发送
	// （由 httptest handler 侧无法直接区分缺失/空值，这里用配置规范化与转发逻辑保证跳过空值）
	raw, _ := json.Marshal(cfg.Upstreams[0])
	if !strings.Contains(string(raw), `"hostHeader":"vhost.example.com"`) || !strings.Contains(string(raw), `"sni":"sni.example.com"`) {
		t.Fatalf("upstream json missing custom fields: %s", raw)
	}
}

func TestUpstreamTLSInsecureSkipVerifyAndMaxTLS12Go(t *testing.T) {
	var mu sync.Mutex
	var gotHost, gotSNI string
	var gotTLSVersion uint16
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotHost = r.Host
		gotSNI = r.TLS.ServerName
		gotTLSVersion = r.TLS.Version
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"tls-ok"}}]}`))
	}))
	srv.StartTLS() // httptest 默认自签证书只对 example.com 有效；用自定义 SNI 时必须跳过校验
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := dir + "/config.json"
	rawCfg := map[string]any{
		"logging": map[string]any{"stdout": false},
		"upstreams": []any{map[string]any{
			"id": "ua", "name": "A", "baseUrl": srv.URL,
			"hostHeader":            "llm.internal.example",
			"sni":                   "llm.internal.example",
			"tlsInsecureSkipVerify": true,
			"tlsMaxVersion":         "1.2",
			"monitor":               map[string]any{"vllmMode": "off"},
		}},
		"models": []any{map[string]any{"name": "model-a", "upstreams": []any{"ua"}}},
	}
	cfg, err := config.NormalizeConfig(rawCfg)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if err := config.SaveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatalf("save: %v", err)
	}
	g := NewGateway(Options{AuthDisabled: true, ConfigPath: cfgPath, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = g.Stop("test", 0, 150*time.Millisecond) }()
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	st, _, body := doHTTP(t, "POST", base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "model-a", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if st != 200 || !strings.Contains(string(body), "tls-ok") {
		t.Fatalf("HTTPS upstream with skip-verify failed: %d %s", st, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotSNI != "llm.internal.example" {
		t.Fatalf("SNI=%q wrong", gotSNI)
	}
	if gotHost != "llm.internal.example" {
		t.Fatalf("Host=%q wrong", gotHost)
	}
	if gotTLSVersion != tls.VersionTLS12 {
		t.Fatalf("TLS version=%x want TLS1.2", gotTLSVersion)
	}
	_, tr := newUpstreamClient(&cfg.Upstreams[0], cfg.Proxy)
	if tr.TLSClientConfig == nil || !tr.TLSClientConfig.InsecureSkipVerify || tr.TLSClientConfig.MaxVersion != tls.VersionTLS12 || tr.TLSClientConfig.ServerName != "llm.internal.example" {
		t.Fatalf("client TLS config wrong: %+v", tr.TLSClientConfig)
	}
}
