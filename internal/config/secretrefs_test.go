package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretReferenceResolution(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "upstream.key")
	if err := os.WriteFile(secretFile, []byte("file-secret-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IG_TEST_UPSTREAM_KEY", "env-secret-456")
	raw := `{
	  "upstreams": [{
	    "id": "u1", "name": "U1", "baseUrl": "https://u1.example.com",
	    "apiKey": "${ENV:IG_TEST_UPSTREAM_KEY}",
	    "headers": {"X-File-Secret": "${FILE:upstream.key}", "X-Default": "${ENV:IG_TEST_UNSET_VAR:-fallback-value}"},
	    "monitor": {"vllmMode": "off"}
	  }],
	  "models": [{"name": "m1", "upstreams": ["u1"]}]
	}`
	cfg, err := ParseConfigJSONWithBase([]byte(raw), dir)
	if err != nil {
		t.Fatalf("parse with refs failed: %v", err)
	}
	u := cfg.Upstreams[0]
	if u.APIKey != "env-secret-456" {
		t.Fatalf("env ref not resolved: %q", u.APIKey)
	}
	if u.Headers["X-File-Secret"] != "file-secret-123" {
		t.Fatalf("file ref not resolved: %q", u.Headers["X-File-Secret"])
	}
	if u.Headers["X-Default"] != "fallback-value" {
		t.Fatalf("default ref not resolved: %q", u.Headers["X-Default"])
	}
	// Missing env/file references fail closed.
	badEnv := strings.Replace(raw, "${ENV:IG_TEST_UPSTREAM_KEY}", "${ENV:IG_TEST_DOES_NOT_EXIST}", 1)
	if _, err := ParseConfigJSONWithBase([]byte(badEnv), dir); err == nil {
		t.Fatal("missing env ref should fail")
	}
	badFile := strings.Replace(raw, "${FILE:upstream.key}", "${FILE:missing.key}", 1)
	if _, err := ParseConfigJSONWithBase([]byte(badFile), dir); err == nil {
		t.Fatal("missing file ref should fail")
	}
}
