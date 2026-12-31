package secretbox

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseKeyFormats(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		hex.EncodeToString(key),
		base64.StdEncoding.EncodeToString(key),
		base64.RawStdEncoding.EncodeToString(key),
		base64.URLEncoding.EncodeToString(key),
		"  " + base64.StdEncoding.EncodeToString(key) + "\n",
	} {
		got, err := ParseKey(raw)
		if err != nil {
			t.Fatalf("ParseKey(%q) error: %v", raw, err)
		}
		if !bytes.Equal(got, key) {
			t.Fatalf("ParseKey(%q) mismatch", raw)
		}
	}
	for _, raw := range []string{"", "short", strings.Repeat("a", 63), base64.StdEncoding.EncodeToString(make([]byte, 16))} {
		if _, err := ParseKey(raw); err == nil {
			t.Fatalf("ParseKey(%q) should fail", raw)
		}
	}
}

func TestLocalCodecRoundTripAndErrors(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	c, err := NewLocalCodec(key)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := c.SealString("sk-super-secret")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, PrefixLocal) || strings.Contains(sealed, "sk-super-secret") {
		t.Fatalf("unexpected sealed value: %s", sealed)
	}
	again, err := c.SealString(sealed)
	if err != nil || again != sealed {
		t.Fatalf("sealing encrypted value should be a no-op: %q %v", again, err)
	}
	plain, err := c.OpenString(sealed)
	if err != nil || plain != "sk-super-secret" {
		t.Fatalf("open failed: %q %v", plain, err)
	}
	if got, err := c.OpenString("plain"); err != nil || got != "plain" {
		t.Fatalf("plaintext should pass through: %q %v", got, err)
	}
	if _, err := c.OpenString(PrefixVault + "vault:v1:abc"); err == nil {
		t.Fatal("local codec must reject vault ciphertext")
	}
	if _, err := c.OpenString(PrefixAWSKMS + "abc"); err == nil {
		t.Fatal("local codec must reject aws kms ciphertext")
	}
	// tampered ciphertext
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, PrefixLocal))
	raw[len(raw)-1] ^= 0xff
	if _, err := c.OpenString(PrefixLocal + base64.StdEncoding.EncodeToString(raw)); err == nil {
		t.Fatal("tampered ciphertext should fail authentication")
	}
	// wrong key
	otherKey := make([]byte, 32)
	_, _ = rand.Read(otherKey)
	other, _ := NewLocalCodec(otherKey)
	if _, err := other.OpenString(sealed); err == nil {
		t.Fatal("wrong key should fail")
	}
	if _, err := NewLocalCodec(make([]byte, 16)); err == nil {
		t.Fatal("short key should fail")
	}
}

func TestBuildLocalFromEnvAndFile(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	b64 := base64.StdEncoding.EncodeToString(key)

	c, err := Build(Options{KeySource: "local"}, envMap(map[string]string{"AIRU_MASTER_KEY": b64}))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := c.SealString("token")
	if err != nil || !strings.HasPrefix(sealed, PrefixLocal) {
		t.Fatalf("seal: %q %v", sealed, err)
	}
	if plain, err := c.OpenString(sealed); err != nil || plain != "token" {
		t.Fatalf("open: %q %v", plain, err)
	}

	dir := t.TempDir()
	keyPath := filepath.Join(dir, "master.key")
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(key)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c2, err := Build(Options{KeySource: "local", KeyFile: keyPath}, envMap(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	// Same underlying key, so ciphertext from the env-built codec opens with the file-built codec.
	if plain, err := c2.OpenString(sealed); err != nil || plain != "token" {
		t.Fatalf("cross-codec open: %q %v", plain, err)
	}

	if _, err := Build(Options{KeySource: "local"}, envMap(map[string]string{})); err == nil {
		t.Fatal("missing key should fail")
	}
	if _, err := Build(Options{KeySource: "unknown"}, envMap(nil)); err == nil {
		t.Fatal("unknown key source should fail")
	}
	// Global helpers
	SetCodec(c)
	defer SetCodec(nil)
	if !Enabled() || !IsEncrypted(sealed) {
		t.Fatal("global codec should be active")
	}
	g, err := SealString("hello")
	if err != nil || !IsEncrypted(g) {
		t.Fatalf("global seal: %q %v", g, err)
	}
	if plain, err := OpenString(g); err != nil || plain != "hello" {
		t.Fatalf("global open: %q %v", plain, err)
	}
	SetCodec(nil)
	if _, err := OpenString(g); err == nil {
		t.Fatal("opening ciphertext without codec must fail")
	}
	if out, err := SealString("x"); err != nil || out != "x" {
		t.Fatalf("sealing with no codec should pass through: %q %v", out, err)
	}
}

func TestVaultKVKeyFetch(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	var gotToken, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Vault-Token")
		gotPath = r.URL.Path
		if gotToken != "vault-token-123" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"data": map[string]any{"masterKey": base64.StdEncoding.EncodeToString(key)},
			},
		})
	}))
	defer srv.Close()

	c, err := Build(Options{KeySource: "vault", VaultAddr: srv.URL, VaultSecretPath: "secret/data/airu", VaultKeyField: "masterKey"},
		envMap(map[string]string{"AIRU_VAULT_TOKEN": "vault-token-123"}))
	if err != nil {
		t.Fatal(err)
	}
	if gotToken != "vault-token-123" || gotPath != "/v1/secret/data/airu" {
		t.Fatalf("unexpected vault request: token=%q path=%q", gotToken, gotPath)
	}
	sealed, err := c.SealString("vault-secret")
	if err != nil || !strings.HasPrefix(sealed, PrefixLocal) {
		t.Fatalf("vault kv should use local AES codec: %q %v", sealed, err)
	}
	if plain, err := c.OpenString(sealed); err != nil || plain != "vault-secret" {
		t.Fatalf("open: %q %v", plain, err)
	}

	if _, err := Build(Options{KeySource: "vault", VaultAddr: srv.URL}, envMap(map[string]string{"VAULT_TOKEN": "wrong"})); err == nil {
		t.Fatal("bad vault token should fail")
	}
	if _, err := Build(Options{KeySource: "vault", VaultAddr: srv.URL, VaultKeyField: "missing"}, envMap(map[string]string{"VAULT_TOKEN": "vault-token-123"})); err == nil {
		t.Fatal("missing key field should fail")
	}
	if _, err := Build(Options{KeySource: "vault"}, envMap(map[string]string{})); err == nil {
		t.Fatal("missing vault addr/token should fail")
	}
}

func TestVaultTransitCodec(t *testing.T) {
	var mu sync.Mutex
	store := map[string]string{}
	var seq int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "vt-token" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/transit/encrypt/airu"):
			raw, _ := base64.StdEncoding.DecodeString(body["plaintext"])
			mu.Lock()
			seq++
			ct := "vault:v1:" + hex.EncodeToString([]byte{byte(seq)})
			store[ct] = string(raw)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ciphertext": ct}})
		case strings.HasPrefix(r.URL.Path, "/v1/transit/decrypt/airu"):
			mu.Lock()
			plain, ok := store[body["ciphertext"]]
			mu.Unlock()
			if !ok {
				http.Error(w, "bad ciphertext", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"plaintext": base64.StdEncoding.EncodeToString([]byte(plain))}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := Build(Options{KeySource: "vault-transit", VaultAddr: srv.URL, VaultTransitKey: "airu"},
		envMap(map[string]string{"VAULT_TOKEN": "vt-token"}))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := c.SealString("transit-secret")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, PrefixVault) || strings.Contains(sealed, "transit-secret") {
		t.Fatalf("unexpected transit ciphertext: %s", sealed)
	}
	if plain, err := c.OpenString(sealed); err != nil || plain != "transit-secret" {
		t.Fatalf("open: %q %v", plain, err)
	}
	if plain, err := c.OpenString("plain"); err != nil || plain != "plain" {
		t.Fatalf("plain passthrough: %q %v", plain, err)
	}
	if _, err := c.OpenString(PrefixLocal + "abc"); err == nil {
		t.Fatal("transit codec must reject local ciphertext")
	}
	if _, err := c.OpenString(PrefixVault + "vault:v1:deadbeef"); err == nil {
		t.Fatal("unknown vault transit ciphertext should fail")
	}
}

func TestAWSKMSCodecRoundTrip(t *testing.T) {
	var mu sync.Mutex
	store := map[string]string{}
	var seq int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/") || !strings.Contains(auth, "/kms/aws4_request") {
			http.Error(w, "bad auth: "+auth, http.StatusForbidden)
			return
		}
		if r.Header.Get("X-Amz-Security-Token") != "session-tok" {
			http.Error(w, "missing session token", http.StatusForbidden)
			return
		}
		target := r.Header.Get("X-Amz-Target")
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch target {
		case "TrentService.Encrypt":
			if body["KeyId"] != "alias/airu" {
				http.Error(w, "bad key id", http.StatusBadRequest)
				return
			}
			raw, _ := base64.StdEncoding.DecodeString(body["Plaintext"])
			mu.Lock()
			seq++
			blob := "kmsblob-" + hex.EncodeToString([]byte{byte(seq)})
			store[blob] = string(raw)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"CiphertextBlob": base64.StdEncoding.EncodeToString([]byte(blob)), "KeyId": "arn:aws:kms:..."})
		case "TrentService.Decrypt":
			blobRaw, _ := base64.StdEncoding.DecodeString(body["CiphertextBlob"])
			mu.Lock()
			plain, ok := store[string(blobRaw)]
			mu.Unlock()
			if !ok {
				http.Error(w, "bad blob", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Plaintext": base64.StdEncoding.EncodeToString([]byte(plain))})
		default:
			http.Error(w, "bad target", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	env := envMap(map[string]string{
		"AWS_REGION": "us-east-1", "AWS_ACCESS_KEY_ID": "AKIAEXAMPLE", "AWS_SECRET_ACCESS_KEY": "secret",
		"AWS_SESSION_TOKEN": "session-tok",
	})
	c, err := Build(Options{KeySource: "aws-kms", AWSKMSKeyID: "alias/airu", AWSEndpoint: srv.URL}, env)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := c.SealString("kms-secret")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, PrefixAWSKMS) || strings.Contains(sealed, "kms-secret") {
		t.Fatalf("unexpected kms ciphertext: %s", sealed)
	}
	if plain, err := c.OpenString(sealed); err != nil || plain != "kms-secret" {
		t.Fatalf("open: %q %v", plain, err)
	}
	if plain, err := c.OpenString("plain"); err != nil || plain != "plain" {
		t.Fatalf("plain passthrough: %q %v", plain, err)
	}
	if _, err := c.OpenString(PrefixVault + "vault:v1:abc"); err == nil {
		t.Fatal("kms codec must reject vault ciphertext")
	}
	if _, err := Build(Options{KeySource: "aws-kms", AWSKMSKeyID: "alias/x"}, envMap(map[string]string{})); err == nil {
		t.Fatal("missing AWS creds/region should fail")
	}
}

func TestAWSSigV4HeaderIsDeterministicFormat(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://kms.us-east-1.amazonaws.com/", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "TrentService.Encrypt")
	signAWSV4(req, []byte(`{}`), "us-east-1", "kms", "AKID", "SECRET", "", mustTime(t))
	auth := req.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKID/") || !strings.Contains(auth, "/us-east-1/kms/aws4_request") {
		t.Fatalf("unexpected auth header: %s", auth)
	}
	if req.Header.Get("X-Amz-Date") == "" {
		t.Fatal("missing X-Amz-Date")
	}
}

func mustTime(t *testing.T) time.Time {
	t.Helper()
	return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
}

func TestKeyRingRotation(t *testing.T) {
	oldKey := make([]byte, 32)
	newKey := make([]byte, 32)
	_, _ = rand.Read(oldKey)
	_, _ = rand.Read(newKey)
	oldB64 := base64.StdEncoding.EncodeToString(oldKey)
	newB64 := base64.StdEncoding.EncodeToString(newKey)
	oldCodec, err := Build(Options{KeySource: "local"}, envMap(map[string]string{"AIRU_MASTER_KEY": oldB64}))
	if err != nil {
		t.Fatal(err)
	}
	oldSealed, err := oldCodec.SealString("rotate-me")
	if err != nil {
		t.Fatal(err)
	}
	ring, err := Build(Options{KeySource: "local"},
		envMap(map[string]string{"AIRU_MASTER_KEY": newB64, "AIRU_MASTER_KEY_PREVIOUS": oldB64}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ring.Mode(), "ring:") {
		t.Fatalf("expected ring codec, got %s", ring.Mode())
	}
	if plain, err := ring.OpenString(oldSealed); err != nil || plain != "rotate-me" {
		t.Fatalf("ring should decrypt old ciphertext: %q %v", plain, err)
	}
	newSealed, err := ring.SealString("new-secret")
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := ring.OpenString(newSealed); err != nil || plain != "new-secret" {
		t.Fatalf("ring should decrypt new ciphertext: %q %v", plain, err)
	}
	if _, err := oldCodec.OpenString(newSealed); err == nil {
		t.Fatal("old key must not decrypt ciphertext sealed by new key")
	}
	// Previous key file support.
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.key")
	if err := os.WriteFile(oldPath, []byte(oldB64+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ring2, err := Build(Options{KeySource: "local", PreviousKeyFiles: []string{oldPath}},
		envMap(map[string]string{"AIRU_MASTER_KEY": newB64}))
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := ring2.OpenString(oldSealed); err != nil || plain != "rotate-me" {
		t.Fatalf("previousKeyFiles ring failed: %q %v", plain, err)
	}
}
