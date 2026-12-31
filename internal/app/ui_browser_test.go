package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func findBrowserBinary() string {
	if v := strings.TrimSpace(os.Getenv("AIRU_CHROME")); v != "" {
		if _, err := os.Stat(v); err == nil {
			return v
		}
	}
	candidates := []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome", "msedge"}
	if runtime.GOOS == "windows" {
		candidates = []string{
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
			`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		}
	}
	if runtime.GOOS == "darwin" {
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		}
	}
	for _, c := range candidates {
		if strings.ContainsAny(c, `/\`) {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return c
			}
			continue
		}
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
	}
	return ""
}

func dumpBrowserDOM(t *testing.T, bin, url string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	profile := filepath.Join(t.TempDir(), "profile")
	args := []string{
		"--headless=new",
		"--disable-gpu",
		"--no-sandbox",
		"--disable-dev-shm-usage",
		"--hide-scrollbars",
		"--no-first-run",
		"--no-default-browser-check",
		"--user-data-dir=" + profile,
		"--virtual-time-budget=2500",
		"--dump-dom",
		url,
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := string(out)
		if len(msg) > 1200 {
			msg = msg[len(msg)-1200:]
		}
		t.Fatalf("headless browser failed for %s: %v; output: %s", url, err, msg)
	}
	return string(out)
}

// TestBrowserUISmokeGo renders the embedded dashboard in a real headless browser
// when Chrome/Chromium/Edge is available on the host (CI installs Chrome).
func TestBrowserUISmokeGo(t *testing.T) {
	if strings.TrimSpace(os.Getenv("AIRU_SKIP_BROWSER_TEST")) != "" {
		t.Skip("browser test disabled via AIRU_SKIP_BROWSER_TEST")
	}
	bin := findBrowserBinary()
	if bin == "" {
		t.Skip("no Chrome/Chromium/Edge binary found; set AIRU_CHROME to enable browser smoke test")
	}
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{},
		"models":    []any{},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()

	// SSE never closes, which stalls headless virtual time; stub only the log
	// stream while proxying every other request to the real gateway.
	gwClient := &http.Client{Timeout: 10 * time.Second}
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
		req.Header.Set("X-Forwarded-For", "127.0.0.1")
		resp, err := gwClient.Do(req)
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

	cases := []struct {
		path  string
		wants []string
	}{
		{"/", []string{"Dashboard", "Live Logs", "Peak Reports", "Models", "Upstreams", "Data Sources", "Tools", "Audit Log", "Gateway online"}},
		{"/#/keys", []string{"API Keys", "Sign in to manage API keys", "API key management requires an admin or superuser login."}},
		{"/#/audit", []string{"Audit Log", "Sign in to view the audit log", "The audit log requires an admin or superuser sign-in."}},
		{"/#/playground", []string{"Playground", "Start a test conversation", "Request parameters", "No models are available yet. Create one on the Models page first."}},
		{"/?lang=zh", []string{"运行看板", "API Keys", "审计日志", "模型路由", "服务实例", "工作进程 PID"}},
		{"/?lang=zh#/keys", []string{"API Keys", "需要登录后管理 API Key"}},
		{"/?lang=zh#/playground", []string{"在线调试", "开始一次测试对话", "调用参数", "当前没有可用的模型路由，请先在「模型路由」中创建模型。"}},
	}
	for _, tc := range cases {
		dom := dumpBrowserDOM(t, bin, fmt.Sprintf("%s%s", proxy.URL, tc.path))
		for _, want := range tc.wants {
			if !strings.Contains(dom, want) {
				snippet := dom
				if len(snippet) > 1500 {
					snippet = snippet[len(snippet)-1500:]
				}
				t.Fatalf("browser DOM for %s missing %q (len=%d); tail: %s", tc.path, want, len(dom), snippet)
			}
		}
	}

	// Signed-in admin can access the full categorized settings UI and billing pages.
	st, loginOut, hdr := loginAPI(t, base, DefaultAdminUser, DefaultAdminPassword, "")
	if st != 200 {
		t.Fatalf("browser smoke admin login failed: %d %v", st, loginOut)
	}
	if tok, _ := loginOut["token"].(string); tok == "" {
		t.Fatalf("browser smoke admin login missing token: %v", loginOut)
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
		t.Fatalf("browser smoke admin login missing session cookie: %v", hdr)
	}
	adminProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		req.Header.Set("Cookie", cookie)
		resp, err := gwClient.Do(req)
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
	defer adminProxy.Close()
	adminCases := []struct {
		path  string
		wants []string
	}{
		{"/#/settings", []string{"Settings", "Routing & Scheduling", "Traffic & Limits", "Observability", "Security & Identity", "Integrations & Billing", "Storage & Cluster", "Organizations & Teams", "Model listener ports"}},
		{"/#/settings", []string{"Time schedule (busy / off-peak)", "Enable time schedule", "Add window", "Off-peak-only models"}},
		{"/#/keys", []string{"API Keys", "Configure schedule", "Create API Key"}},
		{"/#/settings", []string{"Identity providers (OIDC / LDAP / JWT / proxy SSO)", "OpenID Connect login", "Encryption at rest, security headers & CORS", "Policy hooks, guardrails & moderation", "Cluster control-plane sync & leader election"}},
		{"/#/billing", []string{"Usage & Billing", "Usage", "Invoices", "Reconcile & Sync", "Granularity"}},
		{"/?lang=zh#/settings", []string{"调度设置", "路由与调度", "流量与限流", "可观测性", "安全与身份", "集成与计费", "存储与集群", "组织与团队"}},
		{"/?lang=en&a11y=1#/settings", []string{`data-a11y-audit="pass"`, `"issues":[]`}},
	}
	for _, tc := range adminCases {
		dom := strings.ReplaceAll(dumpBrowserDOM(t, bin, fmt.Sprintf("%s%s", adminProxy.URL, tc.path)), "&amp;", "&")
		for _, want := range tc.wants {
			if !strings.Contains(dom, want) {
				snippet := dom
				if len(snippet) > 1500 {
					snippet = snippet[len(snippet)-1500:]
				}
				t.Fatalf("browser DOM for admin %s missing %q (len=%d); tail: %s", tc.path, want, len(dom), snippet)
			}
		}
	}
	// Basic accessibility landmarks: skip link and main content target must render.
	a11yDOM := dumpBrowserDOM(t, bin, adminProxy.URL+"/#/settings")
	for _, want := range []string{`class="skip-link"`, `id="page-root"`, `<main class="page"`, `class="side-nav"`} {
		if !strings.Contains(a11yDOM, want) {
			t.Fatalf("accessibility landmark %q missing from rendered settings DOM", want)
		}
	}
}
