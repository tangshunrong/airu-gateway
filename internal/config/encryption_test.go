package config

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tangshunrong/airu-gateway/internal/secretbox"
)

const encryptedTestConfig = `{
  "auth": {"adminUser": "admin", "adminPassword": "AdminPass!234", "superUser": "super", "superPassword": "SuperPass!234"},
  "upstreams": [{
    "id": "u1", "name": "U1", "baseUrl": "https://llm.example.com",
    "apiKey": "sk-upstream-secret-1",
    "headers": {"X-Api-Key": "header-secret-1"},
    "query": {"api-key": "query-secret-1"},
    "oauth": {"enabled": true, "tokenUrl": "https://id.example.com/token", "clientId": "cid", "clientSecret": "oauth-secret-1", "extraParams": {"client_secret": "oauth-extra-1"}},
    "awsSigV4": {"enabled": true, "region": "us-east-1", "service": "bedrock", "accessKey": "AKIAEXAMPLE1", "secretKey": "aws-secret-1", "sessionToken": "aws-session-1"},
    "monitor": {"vllmMode": "off"}
  }],
  "models": [{"name": "m1", "upstreams": ["u1"]}],
  "datasources": [
    {"id": "ds1", "name": "DS1", "url": "http://127.0.0.1:9090/metrics", "auth": "bearer", "token": "ds-token-secret-1"},
    {"id": "ds2", "name": "DS2", "url": "http://127.0.0.1:9091/metrics", "auth": "basic", "username": "prom", "password": "ds-pass-secret-1"}
  ],
  "hooks": {"enabled": true, "preRequest": {"enabled": true, "url": "https://hook.example.com/pre", "headers": {"Authorization": "Bearer hook-secret-1"}}},
  "cache": {"enabled": true, "redisPassword": "redis-pass-1"},
  "vip": {"enabled": true, "tokens": ["vip-token-1"]},
  "observability": {
    "tracing": {"headers": {"Authorization": "Bearer trace-secret-1"}},
    "audit": {"ship": {"enabled": false, "type": "webhook", "url": "https://audit.example.com/hook", "headers": {"Authorization": "Bearer ship-secret-1"}}}
  }
}`

func testMasterKey(t *testing.T) string {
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
	return base64.StdEncoding.EncodeToString(key)
}

func TestConfigEncryptionAtRestRoundTrip(t *testing.T) {
	masterB64 := testMasterKey(t)

	cfg, err := ParseConfigJSON([]byte(encryptedTestConfig))
	if err != nil {
		t.Fatalf("parse plaintext config: %v", err)
	}
	if cfg.Auth == nil || cfg.Auth.AdminPassword != "AdminPass!234" || cfg.Auth.SuperPassword != "SuperPass!234" {
		t.Fatalf("auth secrets not preserved: %+v", cfg.Auth)
	}
	u := cfg.Upstreams[0]
	if u.APIKey != "sk-upstream-secret-1" || u.Headers["X-Api-Key"] != "header-secret-1" || u.Query["api-key"] != "query-secret-1" {
		t.Fatalf("upstream secrets not preserved: %+v", u)
	}
	if u.OAuth == nil || u.OAuth.ClientSecret != "oauth-secret-1" || u.OAuth.ExtraParams["client_secret"] != "oauth-extra-1" {
		t.Fatalf("oauth secret not preserved: %+v", u.OAuth)
	}
	if u.AWSSigV4 == nil || u.AWSSigV4.SecretKey != "aws-secret-1" || u.AWSSigV4.AccessKey != "AKIAEXAMPLE1" || u.AWSSigV4.SessionToken != "aws-session-1" {
		t.Fatalf("aws secrets not preserved: %+v", u.AWSSigV4)
	}
	if len(cfg.Datasources) != 2 || cfg.Datasources[0].Token != "ds-token-secret-1" || cfg.Datasources[1].Password != "ds-pass-secret-1" {
		t.Fatalf("datasource secrets not preserved: %+v", cfg.Datasources)
	}
	if cfg.Hooks.PreRequest.Headers["Authorization"] != "Bearer hook-secret-1" {
		t.Fatalf("hook header not preserved: %+v", cfg.Hooks.PreRequest.Headers)
	}
	if cfg.Cache.RedisPassword != "redis-pass-1" || len(cfg.VIP.Tokens) != 1 || cfg.VIP.Tokens[0] != "vip-token-1" {
		t.Fatalf("cache/vip secrets not preserved: %+v %+v", cfg.Cache, cfg.VIP)
	}
	if cfg.Observability.Tracing.Headers["Authorization"] != "Bearer trace-secret-1" || cfg.Observability.Audit.Ship.Headers["Authorization"] != "Bearer ship-secret-1" {
		t.Fatalf("observability headers not preserved: %+v %+v", cfg.Observability.Tracing.Headers, cfg.Observability.Audit.Ship.Headers)
	}

	path := filepath.Join(t.TempDir(), "config.json")
	if err := SaveConfigAtomic(path, cfg); err != nil {
		t.Fatalf("save sealed config: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	onDisk := string(raw)
	for _, secret := range []string{"AdminPass!234", "SuperPass!234", "sk-upstream-secret-1", "header-secret-1", "oauth-secret-1", "AKIAEXAMPLE1", "aws-secret-1", "aws-session-1", "Bearer hook-secret-1", "ds-token-secret-1", "ds-pass-secret-1",
		"query-secret-1", "oauth-extra-1", "redis-pass-1", "vip-token-1", "Bearer trace-secret-1", "Bearer ship-secret-1"} {
		if strings.Contains(onDisk, secret) {
			t.Fatalf("secret %q leaked to disk in sealed config", secret)
		}
	}
	if !strings.Contains(onDisk, secretbox.PrefixLocal) {
		t.Fatal("sealed config should contain enc:v1: values")
	}
	// The in-memory config must remain plaintext (SaveConfigAtomic seals a copy).
	if cfg.Auth.AdminPassword != "AdminPass!234" || cfg.Upstreams[0].APIKey != "sk-upstream-secret-1" {
		t.Fatal("SaveConfigAtomic mutated in-memory plaintext secrets")
	}

	reloaded, err := ParseConfigJSON(raw)
	if err != nil {
		t.Fatalf("reload sealed config: %v", err)
	}
	if reloaded.Auth.AdminPassword != "AdminPass!234" || reloaded.Auth.SuperPassword != "SuperPass!234" ||
		reloaded.Upstreams[0].APIKey != "sk-upstream-secret-1" || reloaded.Upstreams[0].Headers["X-Api-Key"] != "header-secret-1" ||
		reloaded.Upstreams[0].OAuth.ClientSecret != "oauth-secret-1" || reloaded.Upstreams[0].AWSSigV4.SecretKey != "aws-secret-1" ||
		reloaded.Hooks.PreRequest.Headers["Authorization"] != "Bearer hook-secret-1" ||
		reloaded.Datasources[0].Token != "ds-token-secret-1" || reloaded.Datasources[1].Password != "ds-pass-secret-1" ||
		reloaded.Upstreams[0].Query["api-key"] != "query-secret-1" || reloaded.Upstreams[0].OAuth.ExtraParams["client_secret"] != "oauth-extra-1" ||
		reloaded.Cache.RedisPassword != "redis-pass-1" || len(reloaded.VIP.Tokens) != 1 || reloaded.VIP.Tokens[0] != "vip-token-1" ||
		reloaded.Observability.Tracing.Headers["Authorization"] != "Bearer trace-secret-1" ||
		reloaded.Observability.Audit.Ship.Headers["Authorization"] != "Bearer ship-secret-1" {
		t.Fatalf("reloaded secrets mismatch: %+v", reloaded.Upstreams[0])
	}

	// Disabling encryption while key material remains (decrypt-only): sealed file still loads and re-saves plaintext.
	key, _ := base64.StdEncoding.DecodeString(masterB64)
	underlying, _ := secretbox.NewLocalCodec(key)
	secretbox.SetCodec(secretbox.NewDecryptOnly(underlying))
	migrated, err := ParseConfigJSON(raw)
	if err != nil {
		t.Fatalf("decrypt-only load failed: %v", err)
	}
	if migrated.Auth.AdminPassword != "AdminPass!234" || migrated.Upstreams[0].APIKey != "sk-upstream-secret-1" {
		t.Fatal("decrypt-only load returned wrong secrets")
	}
	plainPath := filepath.Join(t.TempDir(), "config.json")
	if err := SaveConfigAtomic(plainPath, migrated); err != nil {
		t.Fatal(err)
	}
	plainRaw, _ := os.ReadFile(plainPath)
	if strings.Contains(string(plainRaw), secretbox.PrefixLocal) || !strings.Contains(string(plainRaw), "sk-upstream-secret-1") {
		t.Fatal("decrypt-only save should write plaintext without enc: prefixes")
	}
	// With no codec, the migrated plaintext loads normally.
	secretbox.SetCodec(nil)
	if _, err := ParseConfigJSON(plainRaw); err != nil {
		t.Fatalf("plaintext after migration should load without codec: %v", err)
	}
	// Without any codec, encrypted secrets must fail closed.
	if _, err := ParseConfigJSON(raw); err == nil {
		t.Fatal("parsing sealed config without codec should fail")
	}
}

func TestEngineEncryptionConfigValidation(t *testing.T) {
	base := map[string]any{"models": []any{}, "upstreams": []any{}}
	set := func(key string, val any) map[string]any {
		return map[string]any{"models": []any{}, "upstreams": []any{}, key: val}
	}
	_ = base
	if _, err := NormalizeConfig(set("encryption", map[string]any{"enabled": true, "keySource": "bogus"})); err == nil {
		t.Fatal("invalid keySource should be rejected")
	}
	cfg, err := NormalizeConfig(set("encryption", map[string]any{"enabled": true, "keySource": "aws-kms", "awsKmsKeyId": "alias/x"}))
	if err != nil {
		t.Fatalf("valid aws-kms config rejected: %v", err)
	}
	if cfg.Encryption.KeySource != "aws-kms" || cfg.Encryption.AWSKMSKeyID != "alias/x" {
		t.Fatalf("unexpected encryption config: %+v", cfg.Encryption)
	}
	if _, err := NormalizeConfig(set("encryption", map[string]any{"enabled": true, "vaultAddr": "not-a-url"})); err == nil {
		t.Fatal("invalid vaultAddr should be rejected")
	}
}

func TestAuditShipConfigValidation(t *testing.T) {
	mk := func(ship map[string]any) map[string]any {
		return map[string]any{"models": []any{}, "upstreams": []any{}, "observability": map[string]any{"audit": map[string]any{"ship": ship}}}
	}
	if _, err := NormalizeConfig(mk(map[string]any{"enabled": true, "type": "webhook", "url": "https://audit.example.com/hook"})); err != nil {
		t.Fatalf("valid webhook ship rejected: %v", err)
	}
	if _, err := NormalizeConfig(mk(map[string]any{"enabled": true, "type": "syslog", "url": "udp://127.0.0.1:514", "protocol": "udp"})); err != nil {
		t.Fatalf("valid syslog ship rejected: %v", err)
	}
	if _, err := NormalizeConfig(mk(map[string]any{"enabled": true, "type": "syslog", "url": "127.0.0.1:514", "protocol": "tcp"})); err != nil {
		t.Fatalf("valid syslog host:port rejected: %v", err)
	}
	for _, bad := range []map[string]any{
		{"enabled": true, "type": "kafka", "url": "https://x"},
		{"enabled": true, "type": "webhook", "url": "ftp://x"},
		{"enabled": true, "type": "syslog", "url": "nope"},
		{"enabled": true, "type": "syslog", "url": "udp://127.0.0.1:514", "protocol": "sctp"},
		{"enabled": true, "type": "webhook", "url": "https://x", "timeoutMs": 10},
	} {
		if _, err := NormalizeConfig(mk(bad)); err == nil {
			t.Fatalf("invalid audit ship config should be rejected: %+v", bad)
		}
	}
	cfg, err := NormalizeConfig(mk(map[string]any{"enabled": true, "type": "webhook", "url": "https://audit.example.com/hook", "headers": map[string]any{"X-Token": "abc"}}))
	if err != nil {
		t.Fatal(err)
	}
	ship := cfg.Observability.Audit.Ship
	if !ship.Enabled || ship.Type != "webhook" || ship.TimeoutMs != 2000 || ship.Headers["X-Token"] != "abc" {
		t.Fatalf("unexpected ship defaults: %+v", ship)
	}
}
