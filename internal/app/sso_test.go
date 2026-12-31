package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func TestTrustedHeaderSSOGo(t *testing.T) {
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{},
		"models":    []any{},
		"sso": map[string]any{
			"enabled": true, "trustedProxies": []any{"127.0.0.1/32"},
			"adminGroups": []any{"admins"}, "superuserGroups": []any{"ops"}, "defaultRole": "viewer",
		},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	roleOf := func(headers map[string]string) string {
		h := map[string]string{}
		for k, v := range headers {
			h[k] = v
		}
		st, _, b := doHTTP(t, http.MethodGet, base+"/api/auth/session", h, nil)
		if st != 200 {
			t.Fatalf("session failed: %d %s", st, b)
		}
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		if m, ok := out["identity"].(map[string]any); ok {
			r, _ := m["role"].(string)
			return r
		}
		if m, ok := out["session"].(map[string]any); ok {
			r, _ := m["role"].(string)
			return r
		}
		if r, ok := out["role"].(string); ok {
			return r
		}
		return string(b)
	}
	if r := roleOf(map[string]string{"X-Auth-Request-User": "alice", "X-Auth-Request-Groups": "users,admins"}); r != "admin" {
		t.Fatalf("admin group mapping wrong: %q", r)
	}
	if r := roleOf(map[string]string{"X-Auth-Request-User": "root", "X-Auth-Request-Groups": "ops"}); r != "superuser" {
		t.Fatalf("superuser group mapping wrong: %q", r)
	}
	if r := roleOf(map[string]string{"X-Auth-Request-User": "bob"}); r != "viewer" {
		t.Fatalf("default role wrong: %q", r)
	}
	// untrusted peer range must ignore spoofed headers
	raw2 := cloneMap(raw)
	raw2["sso"] = map[string]any{"enabled": true, "trustedProxies": []any{"10.0.0.0/8"}, "adminGroups": []any{"admins"}}
	_, base2, cleanup2 := startFeatureGateway(t, raw2, Options{})
	defer cleanup2()
	st, _, b := doHTTP(t, http.MethodGet, base2+"/api/auth/session", map[string]string{"X-Auth-Request-User": "alice", "X-Auth-Request-Groups": "admins"}, nil)
	if st != 200 || strings.Contains(string(b), `"role":"admin"`) {
		t.Fatalf("untrusted SSO header should be ignored: %d %s", st, b)
	}
	// validation requires trustedProxies when enabled
	if _, err := config.NormalizeConfig(map[string]any{"sso": map[string]any{"enabled": true}}); err == nil {
		t.Fatalf("sso enabled without trustedProxies should be rejected")
	}
}
