package app

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func loginDefaultAdmin(t *testing.T, base string) string {
	t.Helper()
	st, _, body := doHTTP(t, http.MethodPost, base+"/api/auth/login", map[string]string{"Content-Type": "application/json"},
		map[string]any{"username": "admin", "password": "Admin@123456"})
	if st != 200 {
		t.Fatalf("login failed: %d %s", st, body)
	}
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	tok, _ := out["token"].(string)
	if tok == "" {
		t.Fatalf("login response missing token: %s", body)
	}
	return tok
}

func chatJSON(status int) []byte {
	return []byte(`{"id":"chatcmpl-p1","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
}

func TestAPIKeyScopesQuotaRotationUsageGo(t *testing.T) {
	var mu sync.Mutex
	var authSeen, apiVersionSeen string
	upstreamCalls := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		upstreamCalls++
		authSeen = r.Header.Get("Authorization")
		apiVersionSeen = r.URL.Query().Get("api-version")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"upstreams": []any{map[string]any{
			"id": "u1", "name": "U1", "baseUrl": up.URL,
			"query":   map[string]any{"api-version": "2024-10-21"},
			"monitor": map[string]any{"vllmMode": "off"},
		}},
		"models": []any{
			map[string]any{"name": "m1", "upstreams": []any{"u1"}},
			map[string]any{"name": "m2", "upstreams": []any{"u1"}},
		},
		"apiKeys":   map[string]any{"requireForInference": true},
		"rateLimit": map[string]any{"enabled": false},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	admin := loginDefaultAdmin(t, base)
	authH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + admin}
	post := func(path string, body any, h map[string]string) (int, map[string]any, []byte) {
		st, _, b := doHTTP(t, http.MethodPost, base+path, h, body)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return st, out, b
	}
	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	st, out, b := post("/api/keys", map[string]any{
		"name": "tenant-a", "note": "p1",
		"expiresAt":           exp,
		"models":              []any{"m1"},
		"rateLimit":           map[string]any{"rpm": 1},
		"upstreamCredentials": map[string]any{"u1": "tenant-secret"},
	}, authH)
	if st != 200 || out["ok"] != true {
		t.Fatalf("create scoped key: %d %s", st, b)
	}
	secret := out["key"].(string)
	rec := out["record"].(map[string]any)
	keyID := rec["id"].(string)
	if ids, _ := rec["upstreamCredentialIds"].([]any); len(ids) != 1 || ids[0] != "u1" {
		t.Fatalf("credential ids missing: %+v", rec)
	}
	if strings.Contains(string(b), "tenant-secret") {
		t.Fatalf("create response leaked tenant secret: %s", b)
	}
	inferH := func(tok string) map[string]string {
		return map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + tok}
	}
	chat := func(model, tok string) (int, string) {
		st, _, body := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", inferH(tok), map[string]any{
			"model": model, "messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		return st, string(body)
	}
	// model allowlist
	if st, body := chat("m2", secret); st != 403 || !strings.Contains(body, "model_not_allowed") {
		t.Fatalf("model not allowed: want 403/model_not_allowed got %d %s", st, body)
	}
	mu.Lock()
	if upstreamCalls != 0 {
		t.Fatalf("disallowed model reached upstream")
	}
	mu.Unlock()
	// first allowed call: tenant credential + query param + usage
	if st, body := chat("m1", secret); st != 200 {
		t.Fatalf("first call failed: %d %s", st, body)
	}
	mu.Lock()
	if authSeen != "Bearer tenant-secret" || apiVersionSeen != "2024-10-21" {
		t.Fatalf("upstream auth/query wrong: auth=%q api-version=%q", authSeen, apiVersionSeen)
	}
	mu.Unlock()
	// per-key rpm override (global limiter disabled, quota override activates it)
	if st, body := chat("m1", secret); st != 429 || !strings.Contains(body, "rate_limit_rpm_exceeded") {
		t.Fatalf("second call should hit per-key RPM override: %d %s", st, body)
	}
	// metadata + usage + no secret leakage in list API
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/keys", authH, nil)
	if st != 200 || strings.Contains(string(b), "tenant-secret") {
		t.Fatalf("list keys: %d %s", st, b)
	}
	var listResp struct {
		Keys  []APIKeyRecord `json:"keys"`
		Stats map[string]any `json:"stats"`
	}
	_ = json.Unmarshal(b, &listResp)
	if len(listResp.Keys) != 1 {
		t.Fatalf("want 1 key: %+v", listResp)
	}
	k := listResp.Keys[0]
	if k.Requests != 1 || k.Tokens < 5 || !k.ExpiringSoon || len(k.Models) != 1 || k.RateLimit == nil || k.RateLimit.Rpm == nil || *k.RateLimit.Rpm != 1 {
		t.Fatalf("key record wrong: %+v", k)
	}
	if listResp.Stats["active"].(float64) != 1 {
		t.Fatalf("stats wrong: %+v", listResp.Stats)
	}
	_, _, b = doHTTP(t, http.MethodGet, base+"/metrics", nil, nil)
	metricText := string(b)
	for _, want := range []string{
		"airu_api_keys_expiring_soon 1", "airu_api_key_requests_total", "airu_go_goroutines",
		"airu_http_requests_total", "airu_http_request_duration_seconds_bucket",
	} {
		if !strings.Contains(metricText, want) {
			t.Fatalf("metrics missing %q", want)
		}
	}
	// rotate: old secret invalid, metadata preserved
	st, out, b = post("/api/keys/"+keyID+"/rotate", map[string]any{}, authH)
	if st != 200 || out["ok"] != true || out["key"] == "" || out["key"] == secret {
		t.Fatalf("rotate failed: %d %s", st, b)
	}
	newSecret := out["key"].(string)
	if st, body := chat("m1", secret); st != 401 || !strings.Contains(body, "invalid_api_key") {
		t.Fatalf("old rotated key must be invalid: %d %s", st, body)
	}
	if st, body := chat("m1", newSecret); st != 200 {
		t.Fatalf("new rotated key should work: %d %s", st, body)
	}
	// second unrestricted key (with tenant credential) used while enforcement is off
	st, out, b = post("/api/keys", map[string]any{
		"name": "tenant-b", "models": []any{"m1"}, "upstreamCredentials": map[string]any{"u1": "tenant-secret"},
	}, authH)
	if st != 200 {
		t.Fatalf("create second key: %d %s", st, b)
	}
	secondSecret := out["key"].(string)
	// optional recognition when enforcement is off: unknown bearer passes through as client credential
	st, out, b = post("/api/keys/settings", map[string]any{"requireForInference": false}, authH)
	if st != 200 || out["requireForInference"] != false {
		t.Fatalf("disable require: %d %s", st, b)
	}
	st, _, b = doHTTP(t, http.MethodGet, base+"/metrics", nil, nil)
	if st != 200 || !strings.Contains(string(b), `airu_config_reloads_total{result="success"}`) {
		t.Fatalf("metrics missing config reload counter: %d", st)
	}
	if st, body := chat("m1", "sk-upstream-native"); st != 200 {
		t.Fatalf("client-native key should pass when enforcement off: %d %s", st, body)
	}
	mu.Lock()
	if authSeen != "Bearer sk-upstream-native" {
		t.Fatalf("native client key not forwarded: %q", authSeen)
	}
	mu.Unlock()
	if st, body := chat("m1", secondSecret); st != 200 {
		t.Fatalf("valid gateway key with enforcement off: %d %s", st, body)
	}
	mu.Lock()
	if authSeen != "Bearer tenant-secret" {
		t.Fatalf("tenant credential mapping not applied when enforcement off: %q", authSeen)
	}
	mu.Unlock()
	// usage statistics are flushed/persisted
	if err := g.APIKeys.Flush(); err != nil {
		t.Fatalf("flush keys: %v", err)
	}
	fileData, err := os.ReadFile(filepath.Join(g.DataDir, "api-keys.json"))
	if err != nil {
		t.Fatalf("read api keys file: %v", err)
	}
	var persisted apiKeysFileFormat
	if err := json.Unmarshal(fileData, &persisted); err != nil || len(persisted.Keys) != 2 {
		t.Fatalf("persisted api keys invalid: %v", err)
	}
	seenFirst := false
	for _, pk := range persisted.Keys {
		if pk.ID == keyID {
			seenFirst = true
			if pk.Requests < 2 || pk.LastUsedAt == 0 || pk.UpstreamCredentials["u1"] != "tenant-secret" {
				t.Fatalf("usage/lastUsedAt/tenant cred not persisted: %+v", pk)
			}
		}
	}
	if !seenFirst {
		t.Fatalf("rotated key missing from persisted store")
	}
	// rotate audit event recorded
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/audit?limit=100", authH, nil)
	if st != 200 || !strings.Contains(string(b), `"action":"api_key_rotate"`) {
		t.Fatalf("rotate audit missing: %d %s", st, b)
	}
}

func TestOAuthAndAPIKeyHeaderQueryGo(t *testing.T) {
	var tokenCalls int32
	var mu sync.Mutex
	var oauthOK bool
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&tokenCalls, 1)
		u, p, ok := r.BasicAuth()
		_ = r.ParseForm()
		mu.Lock()
		oauthOK = ok && u == "cid" && p == "csecret" && r.Form.Get("grant_type") == "client_credentials" &&
			r.Form.Get("scope") == "inference" && r.Form.Get("audience") == "api://airu"
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok-abc","token_type":"Bearer","expires_in":3600}`))
	}))
	defer oauthSrv.Close()
	var mu2 sync.Mutex
	var oauthAuth, oauthQuery, staticHeader string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu2.Lock()
		if strings.HasPrefix(r.URL.Path, "/oauth/") {
			oauthAuth = r.Header.Get("Authorization")
			oauthQuery = r.URL.Query().Get("api-version")
		} else {
			staticHeader = r.Header.Get("x-upstream-key")
		}
		mu2.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{
			map[string]any{
				"id": "u1", "name": "OAuthUp", "baseUrl": up.URL + "/oauth",
				"query": map[string]any{"api-version": "2025-01-01"},
				"oauth": map[string]any{
					"enabled": true, "tokenUrl": oauthSrv.URL + "/token", "clientId": "cid", "clientSecret": "csecret",
					"scope": "inference", "audience": "api://airu",
				},
				"monitor": map[string]any{"vllmMode": "off"},
			},
			map[string]any{
				"id": "u2", "name": "StaticHeaderUp", "baseUrl": up.URL + "/static",
				"apiKey": "raw-key", "apiKeyHeader": "x-upstream-key", "apiKeyPrefix": "",
				"monitor": map[string]any{"vllmMode": "off"},
			},
		},
		"models": []any{
			map[string]any{"name": "m1", "upstreams": []any{"u1"}},
			map[string]any{"name": "m2", "upstreams": []any{"u2"}},
		},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	for i := 0; i < 2; i++ {
		st, _, body := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
			map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		if st != 200 {
			t.Fatalf("oauth call %d failed: %d %s", i, st, body)
		}
	}
	if atomic.LoadInt32(&tokenCalls) != 1 {
		t.Fatalf("oauth token should be cached, calls=%d", tokenCalls)
	}
	mu.Lock()
	if !oauthOK {
		t.Fatalf("oauth token request params/basic auth wrong")
	}
	mu.Unlock()
	mu2.Lock()
	if oauthAuth != "Bearer tok-abc" || oauthQuery != "2025-01-01" {
		t.Fatalf("oauth upstream headers/query wrong: %q %q", oauthAuth, oauthQuery)
	}
	mu2.Unlock()
	st, _, body := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "m2", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if st != 200 {
		t.Fatalf("static header upstream failed: %d %s", st, body)
	}
	mu2.Lock()
	if staticHeader != "raw-key" {
		t.Fatalf("custom apiKeyHeader/prefix wrong: %q", staticHeader)
	}
	mu2.Unlock()
}

type p1CertBundle struct {
	caCertPEM, caKeyPEM         []byte
	serverCertPEM, serverKeyPEM []byte
	clientCertPEM, clientKeyPEM []byte
	caCert                      *x509.Certificate
	caKey                       *ecdsa.PrivateKey
}

func p1WriteKeyPEM(key *ecdsa.PrivateKey) []byte {
	b, _ := x509.MarshalECPrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: b})
}

func p1MakeCert(t *testing.T, cn string, ca *x509.Certificate, caKey *ecdsa.PrivateKey, isCA bool, dns []string, ips []net.IP, usage []x509.ExtKeyUsage) ([]byte, []byte, *x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true, IsCA: isCA,
		DNSNames: dns, IPAddresses: ips, ExtKeyUsage: usage,
	}
	if isCA {
		tmpl.KeyUsage |= x509.KeyUsageCertSign | x509.KeyUsageCRLSign
	}
	parent, signer := tmpl, key
	if ca != nil {
		parent, signer = ca, caKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	cert, _ := x509.ParseCertificate(der)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), p1WriteKeyPEM(key), cert, key
}

func TestUpstreamMTLSAndCustomCAGo(t *testing.T) {
	caPEM, caKeyPEM, caCert, caKey := p1MakeCert(t, "airu-test-ca", nil, nil, true, nil, nil, nil)
	srvPEM, srvKeyPEM, _, _ := p1MakeCert(t, "upstream", caCert, caKey, false, []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	cliPEM, cliKeyPEM, _, _ := p1MakeCert(t, "gateway-client", caCert, caKey, false, nil, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	var sawClientCert atomic.Bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 && r.TLS.PeerCertificates[0].Subject.CommonName == "gateway-client" {
			sawClientCert.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	srvCert, err := tls.X509KeyPair(srvPEM, srvKeyPEM)
	if err != nil {
		t.Fatalf("server keypair: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatalf("append ca")
	}
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{srvCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	srv.StartTLS()
	defer srv.Close()
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}
	_ = caKeyPEM
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{
			"id": "u1", "name": "MTLS", "baseUrl": srv.URL,
			"tlsCaFile":         write("ca.pem", caPEM),
			"tlsClientCertFile": write("client.crt", cliPEM),
			"tlsClientKeyFile":  write("client.key", cliKeyPEM),
			"monitor":           map[string]any{"vllmMode": "off"},
		}},
		"models": []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
	}
	// validation must pass for valid PEM files
	if _, err := config.NormalizeConfig(raw); err != nil {
		t.Fatalf("normalize mTLS config: %v", err)
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	st, _, body := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"},
		map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if st != 200 {
		t.Fatalf("mTLS request failed: %d %s", st, body)
	}
	if !sawClientCert.Load() {
		t.Fatalf("upstream did not receive verified client certificate")
	}
	// invalid pair must be rejected by validation
	bad := map[string]any{"upstreams": []any{map[string]any{
		"id": "u1", "name": "Bad", "baseUrl": "https://127.0.0.1:1", "tlsClientCertFile": filepath.Join(dir, "missing.crt"),
		"monitor": map[string]any{"vllmMode": "off"},
	}}}
	if _, err := config.NormalizeConfig(bad); err == nil || !strings.Contains(err.Error(), "必须同时配置") {
		t.Fatalf("expected cert/key pair validation error, got %v", err)
	}
}

func TestTracingP1RetryHeadersAndTLSGo(t *testing.T) {
	var attempts int32
	var mu sync.Mutex
	var headerSeen, querySeen string
	retrySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&attempts, 1)
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		headerSeen = r.Header.Get("X-Trace-Token")
		querySeen = r.URL.RawQuery
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer retrySrv.Close()
	tr := NewTracer()
	defer tr.Close()
	tr.Configure(config.TracingConfig{
		Enabled: true, OTLPEndpoint: retrySrv.URL, SampleRate: 1, ServiceName: "svc",
		Headers: map[string]string{"X-Trace-Token": "secret"}, TimeoutMs: 2000,
		BatchSize: 1, FlushIntervalMs: 100, MaxQueueSize: 8, RetryMax: 3, RetryBackoffMs: 10,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	span := tr.StartSpan(req, "inference")
	if span == nil {
		t.Fatalf("span not started")
	}
	span.SetAttribute("gen_ai.request.model", "m1")
	span.End()
	deadline := time.Now().Add(3 * time.Second)
	for atomic.LoadInt32(&attempts) < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if atomic.LoadInt32(&attempts) != 3 {
		t.Fatalf("expected 2 retries then success (3 attempts), got %d", attempts)
	}
	mu.Lock()
	if headerSeen != "secret" || querySeen != "" {
		t.Fatalf("trace headers wrong: %q %q", headerSeen, querySeen)
	}
	mu.Unlock()

	// TLS collector with custom CA
	var tlsGot int32
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&tlsGot, 1)
		w.WriteHeader(200)
	}))
	defer tlsSrv.Close()
	caPath := filepath.Join(t.TempDir(), "collector-ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatalf("write collector ca: %v", err)
	}
	tr2 := NewTracer()
	defer tr2.Close()
	tr2.Configure(config.TracingConfig{
		Enabled: true, OTLPEndpoint: tlsSrv.URL, SampleRate: 1, ServiceName: "tls-svc", TLSCAFile: caPath,
		TimeoutMs: 2000, BatchSize: 1, FlushIntervalMs: 100, MaxQueueSize: 8, RetryMax: 0, RetryBackoffMs: 10,
	})
	span2 := tr2.StartSpan(httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil), "inference")
	if span2 == nil {
		t.Fatalf("tls span not started")
	}
	span2.End()
	deadline = time.Now().Add(3 * time.Second)
	for atomic.LoadInt32(&tlsGot) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if atomic.LoadInt32(&tlsGot) == 0 {
		t.Fatalf("TLS collector did not receive span")
	}
}

func TestAuditCoverageP1Go(t *testing.T) {
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{},
		"models":    []any{},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	admin := loginDefaultAdmin(t, base)
	h := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + admin}
	// upstream test (invalid URL fails fast)
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/upstreams/test", h, map[string]any{"baseUrl": "not a url"})
	if st != 200 || !strings.Contains(string(b), `"ok":false`) {
		t.Fatalf("upstream test unexpected: %d %s", st, b)
	}
	// datasource test against closed port
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/datasources/test", h, map[string]any{"datasource": map[string]any{
		"id": "ds1", "name": "DS1", "url": "http://127.0.0.1:1", "timeoutMs": 1000,
		"queries": map[string]any{"npuUtil": "up"},
	}})
	if st != 200 {
		t.Fatalf("datasource test unexpected: %d %s", st, b)
	}
	// report start / stop / delete
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/reports/recordings/start", h, map[string]any{"name": "p1-audit"})
	if st != 200 {
		t.Fatalf("report start failed: %d %s", st, b)
	}
	var startResp map[string]any
	_ = json.Unmarshal(b, &startResp)
	sid := ""
	if rec, ok := startResp["recording"].(map[string]any); ok {
		sid, _ = rec["id"].(string)
	}
	if sid == "" {
		sid, _ = startResp["id"].(string)
	}
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/reports/recordings/stop", h, map[string]any{})
	if st != 200 {
		t.Fatalf("report stop failed: %d %s", st, b)
	}
	if sid == "" {
		var stopResp map[string]any
		_ = json.Unmarshal(b, &stopResp)
		if sess, ok := stopResp["session"].(map[string]any); ok {
			sid, _ = sess["id"].(string)
		}
	}
	if sid != "" {
		st, _, b = doHTTP(t, http.MethodDelete, base+"/api/reports/sessions/"+sid, h, nil)
		if st != 200 {
			t.Fatalf("report delete failed: %d %s", st, b)
		}
	}
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/audit?limit=200", h, nil)
	if st != 200 {
		t.Fatalf("audit query failed: %d %s", st, b)
	}
	text := string(b)
	for _, want := range []string{`"action":"upstream_test"`, `"action":"datasource_test"`, `"action":"report_start"`, `"action":"report_stop"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("audit missing %s in %s", want, text)
		}
	}
	if sid != "" && !strings.Contains(text, `"action":"report_delete"`) {
		t.Fatalf("audit missing report_delete: %s", text)
	}
	_ = io.Discard
}

func TestResetPasswordByRoleGo(t *testing.T) {
	dir := t.TempDir()
	am := NewAuthManager(Options{DataDir: dir})
	if _, err := am.ResetPasswordByRole(RoleAdmin, "weak"); err == nil {
		t.Fatalf("weak password should be rejected")
	}
	user, pw, err := am.ResetPasswordRandomByRole("superuser")
	if err != nil || user == "" || pw == "" {
		t.Fatalf("random reset failed: user=%q err=%v", user, err)
	}
	am2 := NewAuthManager(Options{DataDir: dir})
	if res := am2.Login(user, pw); res == nil || res.Role != RoleSuperuser {
		t.Fatalf("reset password did not persist/login: %+v", res)
	}
	if res := am2.Login(DefaultAdminUser, DefaultAdminPassword); res != nil && res.Role == RoleSuperuser {
		t.Fatalf("default superuser password should no longer work")
	}
}
