package config

import (
	"strings"
	"testing"
)

func TestAuthConfigNormalizationAndPasswordStrength(t *testing.T) {
	if ok, _, _ := CheckPasswordStrength("Abcdef1!"); !ok {
		t.Fatalf("Abcdef1! should be strong")
	}
	if ok, errs, msg := CheckPasswordStrength("abcdef1!"); ok || len(errs) == 0 || !strings.Contains(msg, "大写字母") {
		t.Fatalf("weak password should mention missing upper: ok=%v errs=%v msg=%q", ok, errs, msg)
	}

	cfg, err := NormalizeConfig(map[string]any{
		"auth": map[string]any{
			"adminUser": " root ", "adminPassword": "Admin@Test123",
			"superUser": "sroot", "superPassword": "Super@Test123",
		},
	})
	if err != nil {
		t.Fatalf("valid auth normalize: %v", err)
	}
	if cfg.Auth == nil || cfg.Auth.AdminUser != "root" || cfg.Auth.AdminPassword != "Admin@Test123" ||
		cfg.Auth.SuperUser != "sroot" || cfg.Auth.SuperPassword != "Super@Test123" {
		t.Fatalf("unexpected auth config: %+v", cfg.Auth)
	}

	if _, err := NormalizeConfig(map[string]any{
		"auth": map[string]any{"adminPassword": "weak", "superPassword": "Super@Test123"},
	}); err == nil || !strings.Contains(err.Error(), "auth.adminPassword") || !strings.Contains(err.Error(), "密码强度不足") {
		t.Fatalf("weak auth.adminPassword should be rejected, got %v", err)
	}
	if _, err := NormalizeConfig(map[string]any{
		"auth": map[string]any{"superPassword": "Super@Test123\n"},
	}); err == nil || !strings.Contains(err.Error(), "auth.superPassword") {
		t.Fatalf("control char in auth.superPassword should be rejected, got %v", err)
	}
	if _, err := NormalizeConfig(map[string]any{"auth": "bad"}); err == nil || !strings.Contains(err.Error(), "auth 必须是 JSON 对象") {
		t.Fatalf("non-object auth should be rejected, got %v", err)
	}
	if _, err := NormalizeConfig(map[string]any{"auth": map[string]any{"adminUser": 123}}); err == nil || !strings.Contains(err.Error(), "auth.adminUser") {
		t.Fatalf("non-string auth.adminUser should be rejected, got %v", err)
	}
	emptyCfg, err := NormalizeConfig(map[string]any{"auth": map[string]any{}})
	if err != nil || emptyCfg.Auth != nil {
		t.Fatalf("empty auth block should normalize to nil: err=%v auth=%+v", err, emptyCfg.Auth)
	}
}
