package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func TestViewerConfigRedactsAllSecrets(t *testing.T) {
	raw := map[string]any{
		"upstreams": []any{map[string]any{
			"id": "u1", "name": "U1", "baseUrl": "http://127.0.0.1:1", "apiKey": "sec-up-api",
			"headers": map[string]any{"Authorization": "sec-up-hdr"},
			"query":   map[string]any{"api-key": "sec-up-query"},
			"oauth": map[string]any{
				"enabled": false, "tokenUrl": "https://idp.example.com/token", "clientId": "cid",
				"clientSecret": "sec-up-oauth", "extraParams": map[string]any{"aud": "sec-up-extra"},
			},
			"awsSigV4": map[string]any{
				"enabled": false, "region": "us-east-1", "service": "bedrock",
				"accessKey": "sec-up-ak", "secretKey": "sec-up-sk", "sessionToken": "sec-up-tok",
			},
			"monitor": map[string]any{"vllmMode": "off"},
		}},
		"models": []any{map[string]any{"name": "m", "upstreams": []any{"u1"}}},
		"billing": map[string]any{"webhook": map[string]any{
			"enabled": false, "url": "https://billing.example.com/hook", "secret": "sec-webhook",
			"headers": map[string]any{"Authorization": "sec-webhook-hdr"},
		}},
		"distributed": map[string]any{"enabled": false, "backend": "redis", "redisAddr": "127.0.0.1:6379", "redisPassword": "sec-redis"},
		"oidc":        map[string]any{"enabled": false, "issuer": "https://idp.example.com", "clientId": "cid", "clientSecret": "sec-oidc"},
		"ldap":        map[string]any{"enabled": false, "url": "ldap://ldap.example.com:389", "bindDn": "cn=svc,dc=example,dc=com", "bindPassword": "sec-ldap"},
		"jwtAuth":     map[string]any{"enabled": false, "hmacSecret": "sec-jwt"},
		"cache": map[string]any{
			"enabled": false, "redisPassword": "sec-cache-redis", "redisTlsCaFile": "/etc/ca.pem",
			"semantic": map[string]any{
				"enabled": false, "embeddingApiKey": "sec-embed",
				"embeddingProviders": []any{map[string]any{"mode": "http", "url": "https://embed.example.com/v1/embeddings", "apiKey": "sec-provider-key"}},
				"rerank": map[string]any{
					"enabled": false, "url": "https://rerank.example.com/rerank", "apiKey": "sec-rerank-key",
					"headers": map[string]any{"Authorization": "sec-rerank-hdr"},
				},
			},
		},
		"guardrails": map[string]any{"moderation": map[string]any{
			"enabled": false, "url": "https://mod.example.com/v1/moderations", "apiKey": "sec-mod",
			"headers": map[string]any{"Authorization": "sec-mod-hdr"},
		}},
		"hooks": map[string]any{
			"enabled":      false,
			"preRequest":   map[string]any{"url": "https://hook.example.com/pre", "headers": map[string]any{"Authorization": "sec-hook-pre"}},
			"postResponse": map[string]any{"url": "https://hook.example.com/post", "headers": map[string]any{"Authorization": "sec-hook-post"}},
		},
		"observability": map[string]any{
			"tracing": map[string]any{"enabled": false, "otlpEndpoint": "https://otel.example.com", "headers": map[string]any{"Authorization": "sec-trace"}},
			"audit": map[string]any{"enabled": false, "ship": map[string]any{
				"enabled": false, "type": "webhook", "url": "https://siem.example.com/hook", "headers": map[string]any{"Authorization": "sec-ship"},
			}},
		},
		"auth": map[string]any{
			"adminUser": "admin", "adminPassword": "SecAdmin@12345", "superUser": "superuser", "superPassword": "SecSuper@12345",
			"users": []any{map[string]any{"username": "localuser", "password": "SecLocal@12345", "role": "viewer"}},
		},
	}
	cfg, err := config.NormalizeConfig(raw)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	viewerBytes, _ := json.Marshal(buildConfigForRole(cfg, RoleViewer))
	viewer := string(viewerBytes)
	secrets := []string{
		"sec-up-api", "sec-up-hdr", "sec-up-query", "sec-up-oauth", "sec-up-extra", "sec-up-ak", "sec-up-sk", "sec-up-tok",
		"sec-webhook", "sec-webhook-hdr", "sec-redis", "sec-oidc", "sec-ldap", "sec-jwt", "sec-cache-redis", "sec-embed",
		"sec-mod", "sec-mod-hdr", "sec-hook-pre", "sec-hook-post", "sec-trace", "sec-ship", "sec-provider-key", "sec-rerank-key", "sec-rerank-hdr", "SecAdmin@12345", "SecSuper@12345", "SecLocal@12345",
	}
	for _, sec := range secrets {
		if strings.Contains(viewer, sec) {
			t.Errorf("viewer config view leaked secret %q", sec)
		}
	}
	if !strings.Contains(viewer, `"id":"u1"`) {
		t.Fatalf("viewer view should keep non-secret structure: %s", viewer)
	}
	superBytes, _ := json.Marshal(buildConfigForRole(cfg, RoleSuperuser))
	if !strings.Contains(string(superBytes), "sec-up-api") {
		t.Fatalf("superuser view should retain real secrets for editing")
	}
}

func TestTenantConfigRedactsAndPreservesUpstreamSecrets(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{
			"id": "u-acme", "name": "Acme", "baseUrl": up.URL, "org": "acme",
			"apiKey": "acme-api-secret", "headers": map[string]any{"X-Secret": "acme-hdr-secret"},
			"query": map[string]any{"api-key": "acme-query-secret"},
			"oauth": map[string]any{
				"enabled": false, "tokenUrl": "https://idp.example.com/token", "clientId": "cid",
				"clientSecret": "acme-oauth-secret", "extraParams": map[string]any{"aud": "acme-extra-secret"},
			},
			"monitor": map[string]any{"vllmMode": "off"},
		}},
		"models":        []any{map[string]any{"name": "acme-m", "upstreams": []any{"u-acme"}, "org": "acme"}},
		"organizations": []any{map[string]any{"name": "acme"}},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	// Anonymous /api/config must not expose any secret.
	if _, _, b := doHTTP(t, http.MethodGet, base+"/api/config", nil, nil); strings.Contains(string(b), "acme-") {
		for _, sec := range []string{"acme-api-secret", "acme-hdr-secret", "acme-query-secret", "acme-oauth-secret", "acme-extra-secret"} {
			if strings.Contains(string(b), sec) {
				t.Fatalf("public /api/config leaked %s", sec)
			}
		}
	}
	_, super, _ := loginAPI(t, base, DefaultSuperUser, DefaultSuperPassword, "")
	superH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + super["token"].(string)}
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/users", superH, map[string]any{
		"username": "acme-tenant", "password": "Tenant@12345", "role": "org_admin", "org": "acme",
	})
	if st != 200 {
		t.Fatalf("create tenant admin: %d %s", st, b)
	}
	_, tlogin, _ := loginAPI(t, base, "acme-tenant", "Tenant@12345", "")
	th := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + tlogin["token"].(string)}
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/tenant/config", th, nil)
	if st != 200 {
		t.Fatalf("tenant GET: %d %s", st, b)
	}
	for _, sec := range []string{"acme-api-secret", "acme-hdr-secret", "acme-query-secret", "acme-oauth-secret", "acme-extra-secret"} {
		if strings.Contains(string(b), sec) {
			t.Fatalf("tenant config GET leaked %s: %s", sec, b)
		}
	}
	// Resubmit the redacted tenant view (round-trip): server-side secrets must be preserved.
	var tv map[string]any
	if err := json.Unmarshal(b, &tv); err != nil {
		t.Fatal(err)
	}
	tcfg := tv["config"].(map[string]any)
	upView := tcfg["upstreams"].([]any)[0].(map[string]any)
	if upView["query"].(map[string]any)["api-key"] != "" || upView["oauth"].(map[string]any)["clientSecret"] != "" {
		t.Fatalf("tenant view should blank query/oauth secrets: %+v", upView)
	}
	st, _, b = doHTTP(t, http.MethodPut, base+"/api/tenant/config", th, map[string]any{
		"models": tcfg["models"], "upstreams": tcfg["upstreams"],
	})
	if st != 200 {
		t.Fatalf("tenant PUT round-trip: %d %s", st, b)
	}
	cfg := g.Config()
	var saved *config.Upstream
	for i := range cfg.Upstreams {
		if cfg.Upstreams[i].ID == "u-acme" {
			saved = &cfg.Upstreams[i]
		}
	}
	if saved == nil {
		t.Fatal("saved acme upstream missing")
	}
	if saved.APIKey != "acme-api-secret" || saved.Headers["X-Secret"] != "acme-hdr-secret" || saved.Query["api-key"] != "acme-query-secret" {
		t.Fatalf("tenant round-trip lost upstream credentials: %+v", saved)
	}
	if saved.OAuth == nil || saved.OAuth.ClientSecret != "acme-oauth-secret" || saved.OAuth.ExtraParams["aud"] != "acme-extra-secret" {
		t.Fatalf("tenant round-trip lost oauth secrets: %+v", saved.OAuth)
	}
}

func TestResolveKeyOrgAndDistributedOrgConcurrencyRollback(t *testing.T) {
	cfg := &config.Config{Teams: []config.TeamConfig{{Name: "team-a", Org: "acme"}}}
	if got := resolveKeyOrg(cfg, APIKeyRecord{Team: "team-a"}); got != "acme" {
		t.Fatalf("team-derived org = %q, want acme", got)
	}
	if got := resolveKeyOrg(cfg, APIKeyRecord{Team: "team-a", Org: "beta"}); got != "beta" {
		t.Fatalf("explicit org should win, got %q", got)
	}

	addr, _, _, closeRedis := startKVREDIS(t)
	defer closeRedis()
	ds, err := NewDistributedStore(config.DistributedConfig{
		Enabled: true, Backend: "redis", RedisAddr: addr, KeyPrefix: "airu:orgconc:", FailOpen: false, TimeoutMs: 1000, LeaseTtlSec: 3600,
	})
	if err != nil {
		t.Fatalf("distributed store: %v", err)
	}
	defer ds.Close()
	g := &Gateway{}
	g.distributed = ds
	now := time.Now().UnixMilli()
	ws := rateWindowStart(now, 60000)
	// maxConcurrency=1: second request is rejected and must not leak the Redis concurrency slot.
	l1, rerr := g.admitOrgDistributed(ds, "acme", 10, now, 60000, ws, 10, 0, 10, 0, 10, 0, 0, 0, 1, 0, 0, 0, 0)
	if rerr != nil || l1 == nil {
		t.Fatalf("first org concurrency admit failed: %+v", rerr)
	}
	if l2, rerr := g.admitOrgDistributed(ds, "acme", 10, now, 60000, ws, 10, 0, 10, 0, 10, 0, 0, 0, 1, 0, 0, 0, 0); rerr == nil || l2 != nil || rerr.Code != "org_concurrency_exceeded" {
		t.Fatalf("second concurrent admit should be rejected, got %+v %+v", l2, rerr)
	}
	g.releaseOrgRate(l1, 0, now)
	l3, rerr := g.admitOrgDistributed(ds, "acme", 10, now, 60000, ws, 10, 0, 10, 0, 10, 0, 0, 0, 1, 0, 0, 0, 0)
	if rerr != nil || l3 == nil {
		t.Fatalf("slot should be reusable after release, got %+v", rerr)
	}
	// Double release must be idempotent (no negative/leaked active count).
	g.releaseOrgRate(l3, 0, now)
	g.releaseOrgRate(l3, 0, now)
	l4, rerr := g.admitOrgDistributed(ds, "acme", 10, now, 60000, ws, 10, 0, 10, 0, 10, 0, 0, 0, 1, 0, 0, 0, 0)
	if rerr != nil || l4 == nil {
		t.Fatalf("double release corrupted concurrency counter, got %+v", rerr)
	}
}

func TestModelDiscoveryDropsDisabledUpstreamAndOrgScopedNameResolution(t *testing.T) {
	globalHits, acmeHits := 0, 0
	globalUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"shared-model"}]}`))
		case "/v1/chat/completions":
			globalHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(chatJSON(200))
		default:
			http.NotFound(w, r)
		}
	}))
	defer globalUp.Close()
	acmeUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"org-only-model"}]}`))
		case "/v1/chat/completions":
			acmeHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(chatJSON(200))
		default:
			http.NotFound(w, r)
		}
	}))
	defer acmeUp.Close()
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{
			map[string]any{"id": "u-global", "name": "Global", "baseUrl": globalUp.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u-acme", "name": "Acme", "baseUrl": acmeUp.URL, "org": "acme", "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{
			map[string]any{"name": "shared-model", "upstreams": []any{"u-acme"}, "org": "acme"},
			map[string]any{"name": "global-only", "upstreams": []any{"u-global"}},
		},
		"organizations":  []any{map[string]any{"name": "acme"}},
		"modelDiscovery": map[string]any{"enabled": true, "intervalMs": 60000, "timeoutMs": 1000, "autoRoute": true, "exposeUnconfigured": true},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{AuthDisabled: true})
	defer cleanup()
	waitUntil(t, func() bool {
		_, _, b := doHTTP(t, http.MethodGet, base+"/v1/models", nil, nil)
		return strings.Contains(string(b), "shared-model") && strings.Contains(string(b), "global-only")
	}, 3*time.Second, "discovery populated")
	// Create beta key: acme's explicit shared-model route is invisible to beta, so discovery resolves it via global upstream.
	st, _, kb := doHTTP(t, http.MethodPost, base+"/api/keys", map[string]string{"Content-Type": "application/json"}, map[string]any{"name": "beta-key", "org": "beta", "models": []any{"shared-model"}})
	if st != 200 {
		t.Fatalf("create beta key: %d %s", st, kb)
	}
	var ko map[string]any
	_ = json.Unmarshal(kb, &ko)
	betaKey := ko["key"].(string)
	betaH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + betaKey}
	if _, _, b := doHTTP(t, http.MethodGet, base+"/v1/models", betaH, nil); !strings.Contains(string(b), "shared-model") {
		t.Fatalf("beta should see discovered shared-model via global upstream: %s", b)
	}
	if st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", betaH, map[string]any{"model": "shared-model", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}); st != 200 {
		t.Fatalf("beta discovered shared-model failed: %d %s", st, b)
	}
	if globalHits != 1 || acmeHits != 0 {
		t.Fatalf("beta should route to global upstream, got global=%d acme=%d", globalHits, acmeHits)
	}
	// Acme key sees its explicit route (not discovered) and routes to acme upstream.
	st, _, kb = doHTTP(t, http.MethodPost, base+"/api/keys", map[string]string{"Content-Type": "application/json"}, map[string]any{"name": "acme-key", "org": "acme", "models": []any{"shared-model"}})
	if st != 200 {
		t.Fatalf("create acme key: %d %s", st, kb)
	}
	_ = json.Unmarshal(kb, &ko)
	acmeH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + ko["key"].(string)}
	if st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", acmeH, map[string]any{"model": "shared-model", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}); st != 200 {
		t.Fatalf("acme explicit shared-model failed: %d %s", st, b)
	}
	if acmeHits != 1 || globalHits != 1 {
		t.Fatalf("acme should route to acme upstream, got global=%d acme=%d", globalHits, acmeHits)
	}

	// Disable all upstreams: stale discovered models must disappear immediately and not synthesize dead routes.
	raw["upstreams"] = []any{
		map[string]any{"id": "u-global", "name": "Global", "baseUrl": globalUp.URL, "enabled": false, "monitor": map[string]any{"vllmMode": "off"}},
		map[string]any{"id": "u-acme", "name": "Acme", "baseUrl": acmeUp.URL, "org": "acme", "enabled": false, "monitor": map[string]any{"vllmMode": "off"}},
	}
	if _, err := g.UpdateConfig(raw); err != nil {
		t.Fatalf("update config: %v", err)
	}
	if _, _, b := doHTTP(t, http.MethodGet, base+"/v1/models", nil, nil); strings.Contains(string(b), "shared-model") || strings.Contains(string(b), "org-only-model") {
		t.Fatalf("disabled upstreams still expose discovered models: %s", b)
	}
	if st, _, b := doHTTP(t, http.MethodGet, base+"/v1/models/org-only-model", nil, nil); st != 404 {
		t.Fatalf("stale discovered single model should 404: %d %s", st, b)
	}
	if st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, map[string]any{"model": "org-only-model", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}); st != 404 || strings.Contains(string(b), "no_upstream") {
		t.Fatalf("stale discovered auto-route should be model_not_found, got %d %s", st, b)
	}
}
