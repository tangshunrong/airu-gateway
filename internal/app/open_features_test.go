package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func startFeatureGateway(t *testing.T, raw map[string]any, opts Options) (*Gateway, string, func()) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg, err := config.NormalizeConfig(raw)
	if err != nil {
		t.Fatalf("normalize config: %v", err)
	}
	if err := config.SaveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	opts.ConfigPath = cfgPath
	opts.DataDir = dir
	opts.Host = "127.0.0.1"
	if opts.Port == 0 {
		opts.Port = 0
	}
	g := NewGateway(opts)
	if _, err := g.Start(); err != nil {
		t.Fatalf("start gateway: %v", err)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", g.ActualPort)
	cleanup := func() {
		_ = g.Stop("test", 0, 150*time.Millisecond)
	}
	return g, base, cleanup
}

func TestAPIKeysAuditAndMetricsGo(t *testing.T) {
	var upAuth string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	authH := func(tok string) map[string]string {
		h := map[string]string{"Content-Type": "application/json"}
		if tok != "" {
			h["Authorization"] = "Bearer " + tok
		}
		return h
	}
	post := func(path string, body any, tok string) (int, map[string]any) {
		st, _, b := doHTTP(t, http.MethodPost, base+path, authH(tok), body)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return st, out
	}
	// login admin (default credentials)
	st, out := post("/api/auth/login", map[string]any{"username": "admin", "password": "Admin@123456"}, "")
	if st != 200 || out["token"] == "" {
		t.Fatalf("login: %d %+v", st, out)
	}
	tok := out["token"].(string)

	// Prometheus metrics endpoint
	st, _, b := doHTTP(t, http.MethodGet, base+"/metrics", nil, nil)
	if st != 200 || !strings.Contains(string(b), "airu_build_info") || !strings.Contains(string(b), "airu_upstream_enabled") {
		t.Fatalf("metrics: %d %s", st, string(b))
	}

	// create API key
	st, out = post("/api/keys", map[string]any{"name": "ci-key", "note": "test"}, tok)
	if st != 200 || out["ok"] != true || !strings.HasPrefix(fmt.Sprint(out["key"]), "airu_") {
		t.Fatalf("create key: %d %+v", st, out)
	}
	secret := out["key"].(string)
	rec := out["record"].(map[string]any)
	keyID := rec["id"].(string)
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/keys", authH(tok), nil)
	if st != 200 || !strings.Contains(string(b), keyID) || strings.Contains(string(b), secret) {
		t.Fatalf("list keys must not expose secret: %d %s", st, string(b))
	}

	// enable API key enforcement via the API Keys settings endpoint
	st, out = post("/api/keys/settings", map[string]any{"requireForInference": true}, tok)
	if st != 200 || out["ok"] != true || out["requireForInference"] != true || out["forwardClientKey"] != false {
		t.Fatalf("enable require api key: %d %+v", st, out)
	}
	chatBody := map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	st, _ = post("/v1/chat/completions", chatBody, "")
	if st != 401 {
		t.Fatalf("missing key should 401, got %d", st)
	}
	st, _ = post("/v1/chat/completions", chatBody, "airu_invalid")
	if st != 401 {
		t.Fatalf("invalid key should 401, got %d", st)
	}
	st, out = post("/v1/chat/completions", chatBody, secret)
	if st != 200 {
		t.Fatalf("valid key should 200, got %d %+v", st, out)
	}
	if upAuth != "" {
		t.Fatalf("gateway API key must not be forwarded upstream by default, got %q", upAuth)
	}
	// opt-in forwarding for upstreams that need the client credential
	st, out = post("/api/keys/settings", map[string]any{"forwardClientKey": true}, tok)
	if st != 200 || out["ok"] != true || out["requireForInference"] != true || out["forwardClientKey"] != true {
		t.Fatalf("enable forwardClientKey: %d %+v", st, out)
	}
	st, out = post("/v1/chat/completions", chatBody, secret)
	if st != 200 {
		t.Fatalf("valid key should 200 with forwarding, got %d %+v", st, out)
	}
	if upAuth != "Bearer "+secret {
		t.Fatalf("forwardClientKey=true should forward client Authorization, got %q", upAuth)
	}

	// revoke key
	st, out = post("/api/keys/"+keyID+"/revoke", map[string]any{}, tok)
	if st != 200 || out["ok"] != true {
		t.Fatalf("revoke: %d %+v", st, out)
	}
	st, _ = post("/v1/chat/completions", chatBody, secret)
	if st != 401 {
		t.Fatalf("revoked key should 401, got %d", st)
	}

	// audit API + persisted file
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/audit?limit=50", authH(tok), nil)
	if st != 200 || !strings.Contains(string(b), "api_key_create") || !strings.Contains(string(b), "api_key_revoke") || !strings.Contains(string(b), "config_update") {
		t.Fatalf("audit API: %d %s", st, string(b))
	}
	auditFile := filepath.Join(g.DataDir, "audit.jsonl")
	ab, err := os.ReadFile(auditFile)
	if err != nil || !strings.Contains(string(ab), `"action":"api_key_create"`) || strings.Contains(string(ab), secret) {
		t.Fatalf("audit file wrong: err=%v content=%s", err, string(ab))
	}
}

func TestTracerOTLPExportGo(t *testing.T) {
	var mu sync.Mutex
	var payloads []map[string]any
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/traces" {
			w.WriteHeader(404)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(body, &p)
		mu.Lock()
		payloads = append(payloads, p)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer collector.Close()
	var gotTraceparent string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTraceparent = r.Header.Get("traceparent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"observability": map[string]any{
			"tracing": map[string]any{"enabled": true, "otlpEndpoint": collector.URL, "sampleRate": 1.0, "serviceName": "airu-test"},
		},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	incomingTrace := "4bf92f3577b34da6a3ce929d0e0e4736"
	reqBody := `{"model":"m1","messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, base+"/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("traceparent", "00-"+incomingTrace+"-00f067aa0ba902b7-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	if !strings.HasPrefix(gotTraceparent, "00-"+incomingTrace+"-") || !strings.HasSuffix(gotTraceparent, "-01") {
		t.Fatalf("traceparent not propagated: %q", gotTraceparent)
	}
	cleanup() // flushes tracer spans
	mu.Lock()
	defer mu.Unlock()
	if len(payloads) == 0 {
		t.Fatalf("expected OTLP span export")
	}
	jb, _ := json.Marshal(payloads[0])
	if !strings.Contains(string(jb), incomingTrace) || !strings.Contains(string(jb), "gen_ai.request.model") || !strings.Contains(string(jb), "airu-test") {
		t.Fatalf("otlp payload missing trace/model/service: %s", string(jb))
	}
}

func TestClusterStateSyncAndSignedSessionsGo(t *testing.T) {
	// free ports for two replicas
	ln1, err := netListenFree()
	if err != nil {
		t.Fatal(err)
	}
	p1 := ln1
	p2, err := netListenFree()
	if err != nil || p2 == p1 {
		t.Fatalf("ports: %v", err)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer up.Close()
	makeRaw := func(nodeID, peerURL string) map[string]any {
		return map[string]any{
			"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
			"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
			"cluster": map[string]any{
				"enabled": true, "nodeId": nodeID, "peers": []any{peerURL}, "syncIntervalMs": 1000,
			},
			"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
			"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		}
	}
	secret := "test-cluster-secret-123"
	g1, base1, stop1 := startFeatureGateway(t, makeRaw("n1", fmt.Sprintf("http://127.0.0.1:%d", p2)), Options{Port: p1, ClusterSecret: secret})
	defer stop1()
	g2, base2, stop2 := startFeatureGateway(t, makeRaw("n2", fmt.Sprintf("http://127.0.0.1:%d", p1)), Options{Port: p2, ClusterSecret: secret})
	defer stop2()

	post := func(base, path string, body any, tok string) (int, map[string]any) {
		h := map[string]string{"Content-Type": "application/json"}
		if tok != "" {
			h["Authorization"] = "Bearer " + tok
		}
		st, _, b := doHTTP(t, http.MethodPost, base+path, h, body)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return st, out
	}
	// login on n1 -> signed stateless token accepted by n2
	st, out := post(base1, "/api/auth/login", map[string]any{"username": "admin", "password": "Admin@123456"}, "")
	if st != 200 || !strings.HasPrefix(fmt.Sprint(out["token"]), signedTokenPrefix) {
		t.Fatalf("expected signed token from n1: %d %+v", st, out)
	}
	tok := out["token"].(string)
	authH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + tok}
	st, _, b := doHTTP(t, http.MethodGet, base2+"/api/config", authH, nil)
	if st != 200 || !strings.Contains(string(b), `"role":"admin"`) {
		t.Fatalf("signed token should be accepted by peer: %d %s", st, string(b))
	}
	// config change on n1 replicates to n2
	_, _, b = doHTTP(t, http.MethodGet, base1+"/api/config", authH, nil)
	var cfgResp struct {
		Config map[string]any `json:"config"`
	}
	_ = json.Unmarshal(b, &cfgResp)
	cfgResp.Config["scheduler"].(map[string]any)["maxAttempts"] = float64(3)
	cfgResp.Config["apiKeys"] = map[string]any{"requireForInference": false}
	st, _, b = doHTTP(t, http.MethodPut, base1+"/api/config", authH, map[string]any{"config": cfgResp.Config})
	if st != 200 {
		t.Fatalf("config put on n1: %d %s", st, string(b))
	}
	// API key on n1 replicates to n2
	st, out = post(base1, "/api/keys", map[string]any{"name": "cluster-key"}, tok)
	if st != 200 {
		t.Fatalf("create key n1: %d %+v", st, out)
	}
	secretKey := out["key"].(string)
	waitForCondition(t, 5*time.Second, func() bool {
		if g2.Config().Scheduler.MaxAttempts != 3 {
			return false
		}
		_, ok := g2.APIKeys.Validate(secretKey)
		return ok
	}, "peer n2 applies config and API key")
	// logout on n1 revokes signed token on n2 too
	st, _, b = doHTTP(t, http.MethodPost, base1+"/api/auth/logout", authH, map[string]any{})
	if st != 200 {
		t.Fatalf("logout n1: %d %s", st, string(b))
	}
	waitForCondition(t, 5*time.Second, func() bool {
		st, _, b := doHTTP(t, http.MethodGet, base2+"/api/config", authH, nil)
		return st == 200 && strings.Contains(string(b), `"role":"viewer"`)
	}, "peer n2 revokes logged-out signed token")
	_ = g1
}

func waitForCondition(t *testing.T, timeout time.Duration, fn func() bool, label string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("wait timeout: %s", label)
}

func TestBootstrapRandomCredentialsGo(t *testing.T) {
	dir := t.TempDir()
	am := NewAuthManager(Options{DataDir: dir})
	if !am.UsingDefaultPasswords() {
		t.Fatalf("fresh AuthManager should report default passwords")
	}
	creds, created, err := am.BootstrapRandomPasswords(nil)
	if err != nil || !created || len(creds[RoleAdmin]) < 8 || len(creds[RoleSuperuser]) < 8 {
		t.Fatalf("bootstrap: err=%v created=%v creds=%+v", err, created, creds)
	}
	if len(creds[RoleAdmin]) < 16 || creds[RoleAdmin] == DefaultAdminPassword {
		t.Fatalf("bootstrap password too weak/unchanged")
	}
	if ok, _, _ := CheckPasswordStrength(creds[RoleAdmin]); !ok {
		t.Fatalf("bootstrap admin password should satisfy four-element policy")
	}
	if am.Login("admin", DefaultAdminPassword) != nil {
		t.Fatalf("default password must not work after bootstrap")
	}
	if r := am.Login("admin", creds[RoleAdmin]); r == nil || r.Role != RoleAdmin {
		t.Fatalf("bootstrap admin password should work")
	}
	if r := am.Login("superadmin", creds[RoleSuperuser]); r == nil || r.Role != RoleSuperuser {
		t.Fatalf("bootstrap superuser password should work")
	}
	// second bootstrap is a no-op because auth-state.json exists
	if _, created2, _ := am.BootstrapRandomPasswords(nil); created2 {
		t.Fatalf("bootstrap should only run once")
	}
	// persisted hashes only
	state, err := os.ReadFile(filepath.Join(dir, AuthStateFile))
	if err != nil || strings.Contains(string(state), creds[RoleAdmin]) {
		t.Fatalf("auth-state.json missing or contains plaintext: err=%v", err)
	}
	am2 := NewAuthManager(Options{DataDir: dir})
	if am2.Login("admin", creds[RoleAdmin]) == nil {
		t.Fatalf("reloaded AuthManager should accept bootstrapped password")
	}
}

func TestEmbeddedUIAssetsContainNewPages(t *testing.T) {
	if !strings.Contains(webAppJS, "keysPageHtml") || !strings.Contains(webAppJS, "auditPageHtml") || !strings.Contains(webAppJS, "创建 API Key") {
		t.Fatalf("embedded app.js missing API Keys / audit pages")
	}
	if !strings.Contains(webAppJS, "queriesStandard") || (!strings.Contains(webAppJS, "OpenAI") && !strings.Contains(webAppJS, "OpenAI 兼容")) {
		t.Fatalf("embedded app.js missing generic GPU preset / OpenAI-compatible UI")
	}
	if !strings.Contains(webIndexHTML, "Airu") {
		t.Fatalf("embedded index.html branding missing")
	}
	if !strings.Contains(webIndexHTML, `id="toast-root" class="toast-stack"`) {
		t.Fatalf("toast root must use fixed toast-stack positioning")
	}
	if !strings.Contains(webAppJS, "配置版本") || !strings.Contains(webAppJS, "lastHotReload") || !strings.Contains(webAppJS, "已热生效") {
		t.Fatalf("embedded app.js missing hot-reload success toast / status pill")
	}
	for _, want := range []string{"orgs-editor", "md-costEnabled", "md-canarySticky", "md-cacheTtl", "md-org", "md-regions", "up-org", "up-region", "up-latencySlo", "cache-providers-editor", "embeddingProviderRowsHtml", "kvField", "distributed.redisTls", "scheduler.hedging.enabled", "modelDiscovery.enabled", "mfaPolicy.enforce", "audit-org-filter", "organizationsPageHtml", "openTenantModelModal", "openInviteModal", "accept-invite", "revokeInvite", "runPlaygroundEmbeddings", "runPlaygroundResponses", "savePlaygroundConversation", "previewConfigDiff", "validateSettingsLive", "settings-live-validation", "runAccessibilityAudit", "timeSchedule.enabled", "time-schedule-windows", "openTimeScheduleSettings", "openKeyEditModal", "offPeakModels", "scheduleWindowRowHtml", "pgResolveTarget", "pgTargetHintHtml", "pgMissingListenerMsg", "/api/playground/port/", "weightedRouting", "md-weightedEnabled", "md-weightedWeights", "syncWeightedRows", "tokenSchedule", "md-tokenAllDay", "md-tokenOffPeak"} {
		if !strings.Contains(webAppJS, want) {
			t.Fatalf("embedded app.js missing new UI control %q", want)
		}
	}
}

func TestLoginGuardLockoutGo(t *testing.T) {
	raw := map[string]any{"logging": map[string]any{"stdout": false, "flushIntervalMs": 50}, "upstreams": []any{}, "models": []any{}}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	h := map[string]string{"Content-Type": "application/json"}
	bad := map[string]any{"username": "admin", "password": "wrong-password"}
	for i := 0; i < 5; i++ {
		st, _, _ := doHTTP(t, http.MethodPost, base+"/api/auth/login", h, bad)
		if st != 401 {
			t.Fatalf("attempt %d: want 401 got %d", i+1, st)
		}
	}
	st, hdr, b := doHTTP(t, http.MethodPost, base+"/api/auth/login", h, bad)
	if st != 429 || hdr.Get("Retry-After") == "" {
		t.Fatalf("6th attempt: want 429 + Retry-After, got %d hdr=%v body=%s", st, hdr, string(b))
	}
	// Correct credentials are also blocked while locked.
	good := map[string]any{"username": "admin", "password": "Admin@123456"}
	st, _, _ = doHTTP(t, http.MethodPost, base+"/api/auth/login", h, good)
	if st != 429 {
		t.Fatalf("locked account should reject even valid password, got %d", st)
	}
	// Another username from the same IP is not locked by account lockout.
	other := map[string]any{"username": "superadmin", "password": "SuperAdmin@123456"}
	st, _, _ = doHTTP(t, http.MethodPost, base+"/api/auth/login", h, other)
	if st != 200 {
		t.Fatalf("other account should still be able to login, got %d", st)
	}
}

func TestLoginGuardUnitGo(t *testing.T) {
	now := int64(1700000000000)
	lg := NewLoginGuard()
	lg.now = func() time.Time { return time.UnixMilli(now) }
	for i := 0; i < 4; i++ {
		lg.Fail("1.2.3.4", "admin")
		if _, blocked := lg.Blocked("1.2.3.4", "admin"); blocked {
			t.Fatalf("blocked too early at %d", i+1)
		}
	}
	lg.Fail("1.2.3.4", "admin")
	if retry, blocked := lg.Blocked("1.2.3.4", "admin"); !blocked || retry <= 0 {
		t.Fatalf("should be locked after 5 failures")
	}
	now += loginLockMs + 1
	if _, blocked := lg.Blocked("1.2.3.4", "admin"); blocked {
		t.Fatalf("lock should expire after lock window")
	}
	// IP-wide threshold
	for i := 0; i < 20; i++ {
		lg.Fail("5.6.7.8", "u"+strconv.Itoa(i))
	}
	if _, blocked := lg.Blocked("5.6.7.8", "fresh"); !blocked {
		t.Fatalf("IP should be locked after 20 failures across accounts")
	}
}
