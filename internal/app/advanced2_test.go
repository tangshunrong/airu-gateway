package app

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func TestCacheCanonicalDiskRedisAndStreamGo(t *testing.T) {
	// canonical JSON ignores key order/whitespace and configured volatile fields
	a := canonicalCacheBody([]byte(`{"model":"m1","messages":[{"role":"user","content":"hi"}],"user":"u1"}`), []string{"user"})
	b := canonicalCacheBody([]byte("{\n \"user\":\"u2\", \"messages\":[{\"content\":\"hi\",\"role\":\"user\"}], \"model\":\"m1\" }\n"), []string{"user"})
	if a != b {
		t.Fatalf("canonical cache body mismatch:\n%s\n%s", a, b)
	}
	// disk persistence roundtrip
	dir := t.TempDir()
	cfg := config.CacheConfig{Enabled: true, TtlMs: 60000, MaxEntries: 10, MaxBodyBytes: 1 << 20, Persist: true, DiskMaxMb: 1, Normalize: true, RedisKeyPrefix: "airu:test:"}
	c1 := NewResponseCache()
	c1.ConfigureWithDir(cfg, dir)
	now := time.Now().UnixMilli()
	c1.Set("disk-key", &cacheEntry{status: 200, headers: http.Header{"Content-Type": []string{"application/json"}}, body: []byte(`{"ok":true}`), expiresAt: now + 60000, lastAccess: now})
	if err := c1.Flush(); err != nil {
		t.Fatalf("cache flush: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cache.json")); err != nil {
		t.Fatalf("cache.json not written: %v", err)
	}
	c2 := NewResponseCache()
	c2.ConfigureWithDir(cfg, dir)
	if e := c2.Get("disk-key", now+1); e == nil || string(e.body) != `{"ok":true}` {
		t.Fatalf("disk cache not reloaded: %+v", e)
	}
	// Redis shared backend
	addr, stopRedis := startFakeRedis(t)
	defer stopRedis()
	redisCfg := config.CacheConfig{Enabled: true, TtlMs: 60000, MaxEntries: 10, MaxBodyBytes: 1 << 20, Normalize: true, RedisAddr: addr, RedisKeyPrefix: "airu:test:"}
	ca := NewResponseCache()
	ca.Configure(redisCfg)
	cb := NewResponseCache()
	cb.Configure(redisCfg)
	ca.Set("shared", &cacheEntry{status: 200, headers: http.Header{"Content-Type": []string{"application/json"}}, body: []byte(`{"shared":1}`), expiresAt: time.Now().UnixMilli() + 60000, lastAccess: time.Now().UnixMilli()})
	if e := cb.Get("shared", time.Now().UnixMilli()); e == nil || string(e.body) != `{"shared":1}` {
		t.Fatalf("redis shared cache miss: %+v", e)
	}
	ca.Close()
	cb.Close()

	// Streaming SSE cache (opt-in cache.stream=true)
	var calls int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"cache":     map[string]any{"enabled": true, "ttlMs": 60000, "maxEntries": 10, "stream": true, "normalize": true},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	body := map[string]any{"model": "m1", "stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	st, hdr, b1 := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, body)
	if st != 200 || hdr.Get("X-Gateway-Cache") != "MISS" || !strings.Contains(string(b1), "[DONE]") {
		t.Fatalf("stream cache first request wrong: %d cache=%q body=%s", st, hdr.Get("X-Gateway-Cache"), b1)
	}
	st, hdr, b2 := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, body)
	if st != 200 || hdr.Get("X-Gateway-Cache") != "HIT" || string(b1) != string(b2) {
		t.Fatalf("stream cache hit wrong: %d cache=%q body=%s", st, hdr.Get("X-Gateway-Cache"), b2)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("stream cache hit called upstream: %d", calls)
	}
}

// startFakeRedis implements just enough RESP (GET/SET PX) for cache tests.
func startFakeRedis(t *testing.T) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake redis: %v", err)
	}
	var mu sync.Mutex
	store := map[string][]byte{}
	done := make(chan struct{})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				for {
					args, err := readFakeRESP(br)
					if err != nil {
						return
					}
					if len(args) == 0 {
						continue
					}
					switch strings.ToUpper(args[0]) {
					case "GET":
						mu.Lock()
						v, ok := store[args[1]]
						mu.Unlock()
						if !ok {
							_, _ = io.WriteString(c, "$-1\r\n")
						} else {
							_, _ = fmt.Fprintf(c, "$%d\r\n%s\r\n", len(v), v)
						}
					case "SET":
						mu.Lock()
						store[args[1]] = []byte(args[2])
						mu.Unlock()
						_, _ = io.WriteString(c, "+OK\r\n")
					default:
						_, _ = io.WriteString(c, "+OK\r\n")
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String(), func() {
		close(done)
		_ = ln.Close()
	}
}

func readFakeRESP(br *bufio.Reader) ([]string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		return strings.Fields(line), nil
	}
	n, _ := strconv.Atoi(line[1:])
	args := make([]string, 0, n)
	for i := 0; i < n; i++ {
		l, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		l = strings.TrimRight(l, "\r\n")
		if !strings.HasPrefix(l, "$") {
			return nil, fmt.Errorf("bad bulk header %q", l)
		}
		size, _ := strconv.Atoi(l[1:])
		buf := make([]byte, size+2)
		if _, err := io.ReadFull(br, buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:size]))
	}
	return args, nil
}

func TestBudgetsTeamsAndBillingExportGo(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models": []any{map[string]any{
			"name": "m1", "upstreams": []any{"u1"}, "inputPricePer1M": 1000, "outputPricePer1M": 2000,
		}},
		"apiKeys": map[string]any{"requireForInference": true},
		"teams":   []any{map[string]any{"name": "team-a", "dailyBudgetUsd": 0.001, "monthlyBudgetUsd": 100}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	admin := loginDefaultAdmin(t, base)
	authH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + admin}
	postJSON := func(path string, body any, h map[string]string) (int, map[string]any, string) {
		st, _, b := doHTTP(t, http.MethodPost, base+path, h, body)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return st, out, string(b)
	}
	chat := func(key string) (int, string) {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + key}, map[string]any{
			"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		return st, string(b)
	}
	// 1) team daily budget
	st, out, b := postJSON("/api/keys", map[string]any{
		"name": "team-key", "team": "team-a",
		"rateLimit": map[string]any{"dailyBudgetUsd": 100, "monthlyBudgetUsd": 100, "budgetUsd": 100},
	}, authH)
	if st != 200 {
		t.Fatalf("create team key: %d %s", st, b)
	}
	teamKey := out["key"].(string)
	if st, b := chat(teamKey); st != 200 {
		t.Fatalf("first team request failed: %d %s", st, b)
	}
	if st, b := chat(teamKey); st != 429 || !strings.Contains(b, "team_budget_exceeded") {
		t.Fatalf("team daily budget should reject: %d %s", st, b)
	}
	// 2) per-key daily budget
	st, out, b = postJSON("/api/keys", map[string]any{
		"name": "daily-key", "rateLimit": map[string]any{"dailyBudgetUsd": 0.001, "monthlyBudgetUsd": 100, "budgetUsd": 100},
	}, authH)
	if st != 200 {
		t.Fatalf("create daily key: %d %s", st, b)
	}
	dailyKey := out["key"].(string)
	if st, b := chat(dailyKey); st != 200 {
		t.Fatalf("daily first request failed: %d %s", st, b)
	}
	if st, b := chat(dailyKey); st != 429 || !strings.Contains(b, "daily_budget_exceeded") {
		t.Fatalf("daily budget should reject: %d %s", st, b)
	}
	// 3) per-key monthly budget
	st, out, b = postJSON("/api/keys", map[string]any{
		"name": "monthly-key", "rateLimit": map[string]any{"monthlyBudgetUsd": 0.001, "budgetUsd": 100},
	}, authH)
	if st != 200 {
		t.Fatalf("create monthly key: %d %s", st, b)
	}
	monthlyKey := out["key"].(string)
	if st, b := chat(monthlyKey); st != 200 {
		t.Fatalf("monthly first request failed: %d %s", st, b)
	}
	if st, b := chat(monthlyKey); st != 429 || !strings.Contains(b, "monthly_budget_exceeded") {
		t.Fatalf("monthly budget should reject: %d %s", st, b)
	}
	// billing export CSV + JSON
	st, hdr, bCSV := doHTTP(t, http.MethodGet, base+"/api/billing/export?format=csv", authH, nil)
	if st != 200 || !strings.Contains(hdr.Get("Content-Type"), "text/csv") || !strings.Contains(string(bCSV), "key_id,key_name,team") || !strings.Contains(string(bCSV), "team-a") {
		t.Fatalf("billing csv wrong: %d %s", st, bCSV)
	}
	st, _, bJSON := doHTTP(t, http.MethodGet, base+"/api/billing/export?format=json", authH, nil)
	if st != 200 || !strings.Contains(string(bJSON), `"dailyCostUsd"`) || !strings.Contains(string(bJSON), `"teams"`) {
		t.Fatalf("billing json wrong: %d %s", st, bJSON)
	}
	var export struct {
		Totals billingTotals    `json:"totals"`
		Teams  []map[string]any `json:"teams"`
	}
	_ = json.Unmarshal(bJSON, &export)
	if export.Totals.CostUsd <= 0 || export.Totals.DailyCostUsd <= 0 || len(export.Teams) == 0 {
		t.Fatalf("billing totals wrong: %+v", export)
	}
}

func TestAuditChainSecurityHeadersPprofAWSGo(t *testing.T) {
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{},
		"models":    []any{},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	admin := loginDefaultAdmin(t, base)
	authH := map[string]string{"Authorization": "Bearer " + admin}
	st, _, b := doHTTP(t, http.MethodGet, base+"/api/audit/verify", authH, nil)
	if st != 200 || !strings.Contains(string(b), `"ok":true`) || !strings.Contains(string(b), `"verified":`) {
		t.Fatalf("audit verify fresh wrong: %d %s", st, b)
	}
	// tamper with the audit file
	af := filepath.Join(g.DataDir, "audit.jsonl")
	f, err := os.OpenFile(af, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open audit file: %v", err)
	}
	_, _ = f.WriteString(`{"id":999999,"time":1,"actor":"x","role":"admin","ip":"","action":"tamper","ok":true,"prevHash":"deadbeef","hash":"deadbeef"}` + "\n")
	_ = f.Close()
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/audit/verify", authH, nil)
	if st != 200 || !strings.Contains(string(b), `"ok":false`) {
		t.Fatalf("audit verify should detect tamper: %d %s", st, b)
	}
	// security headers
	st, hdr, _ := doHTTP(t, http.MethodGet, base+"/healthz", nil, nil)
	if st != 200 || hdr.Get("X-Content-Type-Options") != "nosniff" || hdr.Get("X-Frame-Options") != "DENY" || !strings.Contains(hdr.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatalf("security headers missing: %+v", hdr)
	}
	// pprof disabled by default
	st, _, _ = doHTTP(t, http.MethodGet, base+"/debug/pprof/", authH, nil)
	if st != 404 {
		t.Fatalf("pprof should be disabled by default, got %d", st)
	}
	// pprof enabled requires admin
	raw2 := cloneMap(raw)
	raw2["observability"] = map[string]any{"pprofEnabled": true}
	_, base2, cleanup2 := startFeatureGateway(t, raw2, Options{})
	defer cleanup2()
	admin2 := loginDefaultAdmin(t, base2)
	st, _, _ = doHTTP(t, http.MethodGet, base2+"/debug/pprof/", nil, nil)
	if st != 403 {
		t.Fatalf("pprof guest should be 403, got %d", st)
	}
	st, _, b = doHTTP(t, http.MethodGet, base2+"/debug/pprof/", map[string]string{"Authorization": "Bearer " + admin2}, nil)
	if st != 200 || !strings.Contains(string(b), "Airu pprof") {
		t.Fatalf("pprof admin failed: %d %s", st, b)
	}

	// AWS SigV4 signing
	var mu sync.Mutex
	var gotAuth, gotDate, gotToken string
	awsUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotDate = r.Header.Get("X-Amz-Date")
		gotToken = r.Header.Get("X-Amz-Security-Token")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer awsUp.Close()
	rawAWS := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{
			"id": "u1", "name": "AWS", "baseUrl": awsUp.URL,
			"awsSigV4": map[string]any{
				"enabled": true, "region": "us-east-1", "service": "bedrock",
				"accessKey": "AKIDTEST", "secretKey": "SECRETKEY", "sessionToken": "TOKEN123",
			},
			"monitor": map[string]any{"vllmMode": "off"},
		}},
		"models": []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
	}
	cfgAWS, err := config.NormalizeConfig(rawAWS)
	if err != nil {
		t.Fatalf("normalize aws config: %v", err)
	}
	red := buildConfigForRole(cfgAWS, RoleViewer)
	upArr, _ := red["upstreams"].([]any)
	if len(upArr) == 0 || strings.Contains(fmt.Sprint(upArr[0]), "SECRETKEY") || strings.Contains(fmt.Sprint(upArr[0]), "TOKEN123") {
		t.Fatalf("viewer redaction leaked aws credentials: %+v", upArr)
	}
	_, base3, cleanup3 := startFeatureGateway(t, rawAWS, Options{AuthDisabled: true})
	defer cleanup3()
	st, _, b = doHTTP(t, http.MethodPost, base3+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, map[string]any{
		"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if st != 200 {
		t.Fatalf("aws signed request failed: %d %s", st, b)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=AKIDTEST/") || !strings.Contains(gotAuth, "/us-east-1/bedrock/aws4_request") ||
		!strings.Contains(gotAuth, "SignedHeaders=") || !strings.Contains(gotAuth, "Signature=") || len(gotDate) != 16 || gotToken != "TOKEN123" {
		t.Fatalf("aws signature wrong: auth=%q date=%q token=%q", gotAuth, gotDate, gotToken)
	}
}
