package app

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/secretbox"
)

func installTestCodec(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	c, err := secretbox.NewLocalCodec(key)
	if err != nil {
		t.Fatal(err)
	}
	secretbox.SetCodec(c)
	t.Cleanup(func() { secretbox.SetCodec(nil) })
	return key
}

func TestAPIKeyTenantCredentialsSealedAtRest(t *testing.T) {
	installTestCodec(t)
	dir := t.TempDir()
	s := NewAPIKeyStore(dir)
	rec, secret, err := s.CreateWithOptions(APIKeyCreateOptions{
		Name: "tenant-a", UpstreamCredentials: map[string]string{"u1": "Bearer tenant-secret-1"},
	})
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	if rec.UpstreamCredentials["u1"] != "Bearer tenant-secret-1" {
		t.Fatalf("in-memory creds wrong: %+v", rec.UpstreamCredentials)
	}
	raw, err := os.ReadFile(filepath.Join(dir, apiKeysFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "tenant-secret-1") {
		t.Fatal("tenant credential leaked to api-keys.json in plaintext")
	}
	if !strings.Contains(string(raw), secretbox.PrefixLocal) {
		t.Fatal("api-keys.json should contain sealed ciphertext")
	}

	s2 := NewAPIKeyStore(dir)
	if lerr := s2.LoadErr(); lerr != "" {
		t.Fatalf("reload load error: %s", lerr)
	}
	got, ok := s2.Validate(secret)
	if !ok || got.ID != rec.ID || got.UpstreamCredentials["u1"] != "Bearer tenant-secret-1" {
		t.Fatalf("reloaded creds mismatch: ok=%v rec=%+v", ok, got)
	}

	// A different key must fail closed and surface an error on the store.
	otherKey := make([]byte, 32)
	_, _ = rand.Read(otherKey)
	other, _ := secretbox.NewLocalCodec(otherKey)
	secretbox.SetCodec(other)
	s3 := NewAPIKeyStore(dir)
	if s3.LoadErr() == "" {
		t.Fatal("loading with wrong master key should report an error")
	}
	if _, ok := s3.Validate(secret); ok {
		t.Fatal("keys encrypted under another master key must not load")
	}
}

func TestInitEncryptionForConfig(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	b64 := base64.StdEncoding.EncodeToString(key)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	data := `{"encryption":{"enabled":true,"keySource":"local"},"models":[],"upstreams":[]}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { secretbox.SetCodec(nil) })
	t.Setenv("AIRU_MASTER_KEY", b64)
	if err := InitEncryptionForConfig(path); err != nil {
		t.Fatalf("init encryption: %v", err)
	}
	if !secretbox.Enabled() {
		t.Fatal("codec should be enabled")
	}
	t.Setenv("AIRU_MASTER_KEY", "")
	if err := InitEncryptionForConfig(path); err == nil {
		t.Fatal("missing master key should fail")
	}
	if secretbox.Enabled() {
		t.Fatal("failed init must not leave a codec installed")
	}
	// Disabled config without key material clears any active codec.
	disabledPath := filepath.Join(dir, "plain.json")
	if err := os.WriteFile(disabledPath, []byte(`{"encryption":{"enabled":false},"models":[],"upstreams":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	secretbox.SetCodec(&dummyCodec{})
	if err := InitEncryptionForConfig(disabledPath); err != nil {
		t.Fatal(err)
	}
	if secretbox.Enabled() {
		t.Fatal("disabled encryption without key material should clear the codec")
	}
	// Disabled config WITH key material installs a decrypt-only codec: old ciphertext opens, new writes stay plaintext.
	secretbox.SetCodec(nil)
	t.Setenv("AIRU_MASTER_KEY", b64)
	if err := InitEncryptionForConfig(disabledPath); err != nil {
		t.Fatalf("disabled config with key: %v", err)
	}
	if !secretbox.Enabled() {
		t.Fatal("decrypt-only codec should be installed when key material is available")
	}
	sealed, err := secretbox.SealString("legacy-secret")
	if err != nil || sealed != "legacy-secret" {
		t.Fatalf("decrypt-only mode must write plaintext, got %q %v", sealed, err)
	}
	// Re-enable, seal, then disable again and ensure the old ciphertext still opens.
	if err := os.WriteFile(path, []byte(`{"encryption":{"enabled":true,"keySource":"local"},"models":[],"upstreams":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InitEncryptionForConfig(path); err != nil {
		t.Fatal(err)
	}
	sealed, err = secretbox.SealString("legacy-secret")
	if err != nil || !secretbox.IsEncrypted(sealed) {
		t.Fatalf("sealed write failed: %q %v", sealed, err)
	}
	if err := InitEncryptionForConfig(disabledPath); err != nil {
		t.Fatal(err)
	}
	if plain, err := secretbox.OpenString(sealed); err != nil || plain != "legacy-secret" {
		t.Fatalf("decrypt-only codec should open old ciphertext: %q %v", plain, err)
	}
}

type dummyCodec struct{}

func (d *dummyCodec) SealString(s string) (string, error) { return secretbox.PrefixLocal + s, nil }
func (d *dummyCodec) OpenString(s string) (string, error) { return s, nil }
func (d *dummyCodec) Mode() string                        { return "dummy" }

func TestGatewayFailsStartWhenEncryptionKeyMissing(t *testing.T) {
	t.Setenv("AIRU_MASTER_KEY", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"encryption":{"enabled":true,"keySource":"local"},"models":[],"upstreams":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	g := NewGateway(Options{AuthDisabled: true, ConfigPath: path, DataDir: dir, Host: "127.0.0.1", Port: 0})
	if _, err := g.Start(); err == nil || !strings.Contains(err.Error(), "初始化静态加密失败") {
		t.Fatalf("expected encryption init error, got %v", err)
	}
}

func TestAuditShippingWebhook(t *testing.T) {
	type received struct {
		Header string
		Entry  AuditEntry
	}
	ch := make(chan received, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e AuditEntry
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		ch <- received{Header: r.Header.Get("X-Ship-Token"), Entry: e}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	a := NewAuditLogger("", 100, 1)
	m := NewAppMetrics()
	a.ConfigureShipping(config.AuditShipConfig{
		Enabled: true, Type: "webhook", URL: srv.URL, TimeoutMs: 1000,
		Headers: map[string]string{"X-Ship-Token": "ship-secret"},
	}, m)
	added := a.Add("admin", "admin", "10.0.0.1", "config.update", "scheduler", "changed weights", true)
	select {
	case got := <-ch:
		if got.Header != "ship-secret" {
			t.Fatalf("missing custom header: %q", got.Header)
		}
		if got.Entry.ID != added.ID || got.Entry.Action != "config.update" || got.Entry.Hash != added.Hash || got.Entry.Actor != "admin" || !got.Entry.OK {
			t.Fatalf("shipped entry mismatch: %+v vs %+v", got.Entry, added)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("audit entry was not shipped to webhook")
	}
	a.Close()
	// Close is idempotent and disables further enqueueing.
	a.Close()
	text := m.Render(nil, nil)
	if !strings.Contains(text, `airu_audit_ship_total{result="success"} 1`) {
		t.Fatalf("audit ship success metric missing:\n%s", text)
	}
	// After Close, Add must not panic or block.
	_ = a.Add("admin", "admin", "10.0.0.1", "after.close", "", "", true)
}

func TestAuditShippingCloseFlushesPending(t *testing.T) {
	var mu sync.Mutex
	var got []AuditEntry
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e AuditEntry
		_ = json.NewDecoder(r.Body).Decode(&e)
		mu.Lock()
		got = append(got, e)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	a := NewAuditLogger("", 100, 1)
	m := NewAppMetrics()
	a.ConfigureShipping(config.AuditShipConfig{Enabled: true, Type: "webhook", URL: srv.URL, TimeoutMs: 2000}, m)
	for i := 0; i < 20; i++ {
		_ = a.Add("admin", "admin", "127.0.0.1", "bulk", "", "", true)
	}
	done := make(chan struct{})
	go func() { a.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not finish")
	}
	mu.Lock()
	n := len(got)
	mu.Unlock()
	if n != 20 {
		t.Fatalf("expected all 20 entries flushed before Close returned, got %d", n)
	}
}

func TestAuditShippingSyslogUDPAndTCP(t *testing.T) {
	// UDP
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	udpCh := make(chan string, 1)
	go func() {
		buf := make([]byte, 8192)
		_ = pc.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, _, err := pc.ReadFrom(buf)
		if err == nil {
			udpCh <- string(buf[:n])
		}
	}()
	a := NewAuditLogger("", 100, 1)
	m := NewAppMetrics()
	a.ConfigureShipping(config.AuditShipConfig{
		Enabled: true, Type: "syslog", URL: "udp://" + pc.LocalAddr().String(), Protocol: "udp", TimeoutMs: 1000,
	}, m)
	added := a.Add("ops", "admin", "192.0.2.10", "apikey.revoke", "key_abc", "revoked", true)
	select {
	case msg := <-udpCh:
		if !strings.HasPrefix(msg, "<134>1 ") {
			t.Fatalf("bad RFC5424 header: %q", msg)
		}
		if !strings.Contains(msg, " airu - AUDIT - {") || !strings.Contains(msg, `"action":"apikey.revoke"`) || !strings.Contains(msg, added.Hash) {
			t.Fatalf("unexpected syslog payload: %q", msg)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("no UDP syslog datagram received")
	}
	a.Close()

	// TCP
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	tcpCh := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err == nil {
			tcpCh <- line
		}
	}()
	b := NewAuditLogger("", 100, 1)
	mb := NewAppMetrics()
	b.ConfigureShipping(config.AuditShipConfig{
		Enabled: true, Type: "syslog", URL: ln.Addr().String(), Protocol: "tcp", TimeoutMs: 1000,
	}, mb)
	_ = b.Add("ops", "admin", "192.0.2.10", "login", "", "", false)
	select {
	case line := <-tcpCh:
		if !strings.HasSuffix(line, "\n") || !strings.Contains(line, `"action":"login"`) || !strings.Contains(line, "<134>1 ") {
			t.Fatalf("unexpected tcp syslog line: %q", line)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("no TCP syslog line received")
	}
	b.Close()
	if !strings.Contains(mb.Render(nil, nil), `airu_audit_ship_total{result="success"} 1`) {
		t.Fatal("tcp syslog success metric missing")
	}
}

func TestAuditShippingFailureMetric(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "downstream down", http.StatusInternalServerError)
	}))
	defer srv.Close()
	a := NewAuditLogger("", 100, 1)
	m := NewAppMetrics()
	a.ConfigureShipping(config.AuditShipConfig{Enabled: true, Type: "webhook", URL: srv.URL, TimeoutMs: 500}, m)
	_ = a.Add("admin", "admin", "127.0.0.1", "config.update", "", "", true)
	waitUntil(t, func() bool {
		return strings.Contains(m.Render(nil, nil), `airu_audit_ship_total{result="failure"} 1`)
	}, 3*time.Second, "audit ship failure metric")
	a.Close()
}

func TestAuditShippingDropsWhenBufferFull(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	defer unblock()

	a := NewAuditLogger("", 100, 1)
	m := NewAppMetrics()
	a.ConfigureShipping(config.AuditShipConfig{Enabled: true, Type: "webhook", URL: srv.URL, TimeoutMs: 5000}, m)
	for i := 0; i < 1200; i++ {
		_ = a.Add("admin", "admin", "127.0.0.1", "flood", "", "", true)
	}
	waitUntil(t, func() bool {
		return strings.Contains(m.Render(nil, nil), `airu_audit_ship_total{result="dropped"}`)
	}, 3*time.Second, "audit ship dropped metric")
	unblock()
	a.Close()
}

func TestGatewayWiresAuditShipping(t *testing.T) {
	ch := make(chan AuditEntry, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e AuditEntry
		if err := json.NewDecoder(r.Body).Decode(&e); err == nil {
			ch <- e
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"observability": map[string]any{
			"audit": map[string]any{
				"enabled": true,
				"ship":    map[string]any{"enabled": true, "type": "webhook", "url": srv.URL, "timeoutMs": 1000},
			},
		},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "http://127.0.0.1:1", "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
	}
	g, _, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	if g.Audit == nil {
		t.Fatal("gateway audit logger not initialized")
	}
	added := g.Audit.Add("admin", "admin", "127.0.0.1", "gateway.ship", "", "", true)
	select {
	case got := <-ch:
		if got.ID != added.ID || got.Action != "gateway.ship" {
			t.Fatalf("unexpected shipped entry: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("gateway-wired audit shipping did not deliver entry")
	}
}

func TestRekeyRotatesConfigAndAPIKeys(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	oldKey := base64.StdEncoding.EncodeToString(installTestCodecReturnKey(t))
	_ = os.WriteFile(cfgPath, []byte(`{
	  "encryption": {"enabled": true, "keySource": "local"},
	  "upstreams": [{"id": "u1", "name": "U1", "baseUrl": "https://u1.example.com", "apiKey": "sk-old-secret", "monitor": {"vllmMode": "off"}}],
	  "models": [{"name": "m1", "upstreams": ["u1"]}]
	}`), 0o600)
	// Seal config and api-keys with old key.
	data, _ := os.ReadFile(cfgPath)
	cfg, err := config.ParseConfigJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	store := NewAPIKeyStore(dir)
	_, secret, err := store.CreateWithOptions(APIKeyCreateOptions{Name: "tenant", UpstreamCredentials: map[string]string{"u1": "tenant-secret-old"}})
	if err != nil {
		t.Fatal(err)
	}
	sealedRaw, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(sealedRaw), "sk-old-secret") || !strings.Contains(string(sealedRaw), secretbox.PrefixLocal) {
		t.Fatal("config should be sealed with old key")
	}
	keysRaw, _ := os.ReadFile(filepath.Join(dir, apiKeysFile))
	if strings.Contains(string(keysRaw), "tenant-secret-old") {
		t.Fatal("api-keys should be sealed with old key")
	}

	// Rotate: new primary key with old key as previous.
	newKeyBytes := make([]byte, 32)
	_, _ = rand.Read(newKeyBytes)
	newB64 := base64.StdEncoding.EncodeToString(newKeyBytes)
	t.Setenv("AIRU_MASTER_KEY", newB64)
	t.Setenv("AIRU_MASTER_KEY_PREVIOUS", oldKey)
	if err := InitEncryptionForConfig(cfgPath); err != nil {
		t.Fatalf("init ring: %v", err)
	}
	// Simulate --rekey: load (decrypt via ring), save (seal with new primary).
	data, _ = os.ReadFile(cfgPath)
	cfg, err = config.ParseConfigJSONWithBase(data, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.SaveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	if n, err := RekeyAPIKeys(dir); err != nil || n != 1 {
		t.Fatalf("rekey api keys: n=%d err=%v", n, err)
	}
	// Now only the new key is available: everything must decrypt.
	t.Setenv("AIRU_MASTER_KEY_PREVIOUS", "")
	if err := InitEncryptionForConfig(cfgPath); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.ParseConfigJSONWithBase(mustReadFile(t, cfgPath), dir)
	if err != nil {
		t.Fatalf("reload after rekey failed: %v", err)
	}
	if reloaded.Upstreams[0].APIKey != "sk-old-secret" {
		t.Fatal("upstream key lost after rekey")
	}
	s2 := NewAPIKeyStore(dir)
	if lerr := s2.LoadErr(); lerr != "" {
		t.Fatalf("api-keys load after rekey: %s", lerr)
	}
	if rec, ok := s2.Validate(secret); !ok || rec.UpstreamCredentials["u1"] != "tenant-secret-old" {
		t.Fatalf("tenant credentials lost after rekey: ok=%v rec=%+v", ok, rec)
	}
	// Old-key-only codec must fail on re-encrypted files.
	var oldKeyBytes []byte
	oldKeyBytes, _ = base64.StdEncoding.DecodeString(oldKey)
	oldCodec, _ := secretbox.NewLocalCodec(oldKeyBytes)
	secretbox.SetCodec(oldCodec)
	if _, err := config.ParseConfigJSONWithBase(mustReadFile(t, cfgPath), dir); err == nil {
		t.Fatal("old key must not decrypt rekeyed config")
	}
}

func installTestCodecReturnKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	c, err := secretbox.NewLocalCodec(key)
	if err != nil {
		t.Fatal(err)
	}
	secretbox.SetCodec(c)
	t.Cleanup(func() { secretbox.SetCodec(nil) })
	return key
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
