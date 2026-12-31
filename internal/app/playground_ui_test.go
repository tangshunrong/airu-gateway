package app

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestBrowserPlaygroundUsesModelListenerPortGo(t *testing.T) {
	if strings.TrimSpace(os.Getenv("AIRU_SKIP_BROWSER_TEST")) != "" {
		t.Skip("browser test disabled via AIRU_SKIP_BROWSER_TEST")
	}
	bin := findBrowserBinary()
	if bin == "" {
		t.Skip("no Chrome/Chromium/Edge binary found; set AIRU_CHROME to enable browser smoke test")
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	mainPort := freePort(t)
	extraPort := freePort(t)
	for extraPort == mainPort {
		extraPort = freePort(t)
	}
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"upstreams": []any{map[string]any{
			"id": "u1", "name": "U1", "baseUrl": up.URL,
			"monitor": map[string]any{"vllmMode": "off"},
		}},
		"models":    []any{map[string]any{"name": "model-a", "upstreams": []any{"u1"}}},
		"listeners": []any{map[string]any{"port": extraPort, "models": []any{"model-a"}}},
		"rateLimit": map[string]any{"enabled": false},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{Port: mainPort})
	defer cleanup()

	client := &http.Client{Timeout: 10 * time.Second}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/logs/stream" {
			w.WriteHeader(http.StatusServiceUnavailable)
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
	defer proxy.Close()

	en := dumpBrowserDOM(t, bin, proxy.URL+"/#/playground")
	wantEn := fmt.Sprintf("Model listener port: :%d (same-origin via console)", extraPort)
	if !strings.Contains(en, wantEn) {
		t.Fatalf("playground English DOM missing %q; tail: %s", wantEn, tailSnippet(en))
	}
	if strings.Contains(en, "未开放到任何模型监听端口") {
		t.Fatalf("playground should resolve model-a listener port; tail: %s", tailSnippet(en))
	}
	zh := dumpBrowserDOM(t, bin, proxy.URL+"/?lang=zh#/playground")
	wantZh := fmt.Sprintf("模型监听端口：:%d（控制台同源转发）", extraPort)
	if !strings.Contains(zh, wantZh) {
		t.Fatalf("playground Chinese DOM missing %q; tail: %s", wantZh, tailSnippet(zh))
	}
}

func tailSnippet(s string) string {
	if len(s) > 2000 {
		return s[len(s)-2000:]
	}
	return s
}
