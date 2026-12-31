package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTenantModelIsolationOrgRateAuditAndTenantConfig(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"apiKeys": map[string]any{"requireForInference": true},
		"upstreams": []any{
			map[string]any{"id": "u-global", "name": "Global", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u-acme", "name": "Acme", "baseUrl": up.URL, "org": "acme", "monitor": map[string]any{"vllmMode": "off"}},
			map[string]any{"id": "u-beta", "name": "Beta", "baseUrl": up.URL, "org": "beta", "monitor": map[string]any{"vllmMode": "off"}},
		},
		"models": []any{
			map[string]any{"name": "global-m", "upstreams": []any{"u-global"}},
			map[string]any{"name": "acme-m", "upstreams": []any{"u-acme"}, "org": "acme"},
			map[string]any{"name": "beta-m", "upstreams": []any{"u-beta"}, "org": "beta"},
		},
		"organizations": []any{
			map[string]any{"name": "acme", "dailyBudgetUsd": 100},
			map[string]any{"name": "beta", "dailyBudgetUsd": 100},
		},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	_, super, _ := loginAPI(t, base, DefaultSuperUser, DefaultSuperPassword, "")
	superH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + super["token"].(string)}
	_, admin, _ := loginAPI(t, base, DefaultAdminUser, DefaultAdminPassword, "")
	adminH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + admin["token"].(string)}

	createKey := func(h map[string]string, name, org string, models []any) string {
		st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys", h, map[string]any{"name": name, "org": org, "models": models})
		if st != 200 {
			t.Fatalf("create key %s: %d %s", name, st, b)
		}
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return out["key"].(string)
	}
	acmeKey := createKey(adminH, "acme-key", "acme", []any{"global-m", "acme-m"})
	betaKey := createKey(adminH, "beta-key", "beta", []any{"global-m", "beta-m"})
	globalKey := createKey(adminH, "global-key", "", []any{"global-m", "acme-m", "beta-m"})

	listedIDs := func(token string) map[string]bool {
		st, _, b := doHTTP(t, http.MethodGet, base+"/v1/models", map[string]string{"Authorization": "Bearer " + token}, nil)
		if st != 200 {
			t.Fatalf("/v1/models %s: %d %s", token, st, b)
		}
		var out struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		_ = json.Unmarshal(b, &out)
		ids := map[string]bool{}
		for _, d := range out.Data {
			ids[d.ID] = true
		}
		return ids
	}
	idsAcme := listedIDs(acmeKey)
	if !idsAcme["global-m"] || !idsAcme["acme-m"] || idsAcme["beta-m"] {
		t.Fatalf("acme /v1/models visibility wrong: %+v", idsAcme)
	}
	idsBeta := listedIDs(betaKey)
	if !idsBeta["global-m"] || !idsBeta["beta-m"] || idsBeta["acme-m"] {
		t.Fatalf("beta /v1/models visibility wrong: %+v", idsBeta)
	}
	idsGlobal := listedIDs(globalKey)
	if !idsGlobal["global-m"] || idsGlobal["acme-m"] || idsGlobal["beta-m"] {
		t.Fatalf("global key /v1/models visibility wrong: %+v", idsGlobal)
	}
	chat := func(token, model string) (int, string) {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token},
			map[string]any{"model": model, "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		return st, string(b)
	}
	if st, b := chat(acmeKey, "acme-m"); st != 200 {
		t.Fatalf("acme own model failed: %d %s", st, b)
	}
	if st, b := chat(acmeKey, "beta-m"); st != 404 || !strings.Contains(b, "model_not_found") {
		t.Fatalf("acme accessing beta model should 404: %d %s", st, b)
	}
	if st, b := chat(globalKey, "acme-m"); st != 404 {
		t.Fatalf("global key accessing org model should 404: %d %s", st, b)
	}
	if st, b := chat(betaKey, "beta-m"); st != 200 {
		t.Fatalf("beta own model failed: %d %s", st, b)
	}

	// Create org_admin users and verify tenant config API.
	for _, org := range []string{"acme", "beta"} {
		st, _, b := doHTTP(t, http.MethodPost, base+"/api/users", superH, map[string]any{
			"username": org + "-tenant", "password": "Tenant@12345", "role": "org_admin", "org": org,
		})
		if st != 200 {
			t.Fatalf("create %s tenant admin: %d %s", org, st, b)
		}
	}
	_, acmeLogin, _ := loginAPI(t, base, "acme-tenant", "Tenant@12345", "")
	acmeH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + acmeLogin["token"].(string)}
	_, betaLogin, _ := loginAPI(t, base, "beta-tenant", "Tenant@12345", "")
	betaH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + betaLogin["token"].(string)}

	st, _, b := doHTTP(t, http.MethodGet, base+"/api/tenant/config", acmeH, nil)
	if st != 200 {
		t.Fatalf("tenant GET: %d %s", st, b)
	}
	var tv map[string]any
	_ = json.Unmarshal(b, &tv)
	tcfg := tv["config"].(map[string]any)
	if len(tcfg["models"].([]any)) != 1 || len(tcfg["upstreams"].([]any)) != 1 {
		t.Fatalf("tenant config should only contain acme resources: %s", b)
	}
	acmeModel := tcfg["models"].([]any)[0].(map[string]any)
	acmeUp := tcfg["upstreams"].([]any)[0].(map[string]any)
	if acmeModel["name"] != "acme-m" || acmeUp["id"] != "u-acme" {
		t.Fatalf("tenant config resources wrong: %s", b)
	}
	// Add acme-m2 referencing u-acme and set org rateLimit rpm=2.
	m2 := map[string]any{}
	for k, v := range acmeModel {
		m2[k] = v
	}
	m2["name"] = "acme-m2"
	upCopy := map[string]any{}
	for k, v := range acmeUp {
		upCopy[k] = v
	}
	putTenant := map[string]any{
		"models": []any{acmeModel, m2}, "upstreams": []any{upCopy},
		"rateLimit": map[string]any{"rpm": 2},
	}
	st, _, b = doHTTP(t, http.MethodPut, base+"/api/tenant/config", acmeH, putTenant)
	if st != 200 {
		t.Fatalf("tenant PUT: %d %s", st, b)
	}
	if !strings.Contains(string(b), "acme-m2") {
		t.Fatalf("tenant PUT response missing new model: %s", b)
	}
	// Cross-tenant / global collisions are rejected.
	badUp := map[string]any{"id": "u-global", "name": "hijack", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}
	if st, _, _ := doHTTP(t, http.MethodPut, base+"/api/tenant/config", acmeH, map[string]any{"upstreams": []any{badUp}}); st != 400 {
		t.Fatalf("tenant overwriting global upstream should fail, got %d", st)
	}
	badModel := map[string]any{"name": "global-m", "upstreams": []any{"u-acme"}}
	if st, _, _ := doHTTP(t, http.MethodPut, base+"/api/tenant/config", acmeH, map[string]any{"models": []any{badModel}}); st != 400 {
		t.Fatalf("tenant model colliding with global model should fail, got %d", st)
	}
	crossModel := map[string]any{"name": "acme-cross", "upstreams": []any{"u-beta"}}
	if st, _, _ := doHTTP(t, http.MethodPut, base+"/api/tenant/config", acmeH, map[string]any{"models": []any{acmeModel, crossModel}}); st != 400 {
		t.Fatalf("tenant referencing other org upstream should fail, got %d", st)
	}
	// Org aggregate rate limit (rpm=2) applies across requests of the same org.
	if st, b := chat(acmeKey, "acme-m"); st != 200 {
		t.Fatalf("org rate req1 failed: %d %s", st, b)
	}
	if st, b := chat(acmeKey, "acme-m"); st != 200 {
		t.Fatalf("org rate req2 failed: %d %s", st, b)
	}
	if st, b := chat(acmeKey, "acme-m"); st != 429 || !strings.Contains(b, "org_rpm_exceeded") {
		t.Fatalf("org rpm limit should reject 3rd request: %d %s", st, b)
	}
	// beta key unaffected by acme org limit.
	if st, b := chat(betaKey, "beta-m"); st != 200 {
		t.Fatalf("beta should be unaffected by acme org limit: %d %s", st, b)
	}
	// Tenant admin creating a key keeps org scoping and writes an org-tagged audit entry.
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/keys", acmeH, map[string]any{"name": "acme-tenant-key"})
	if st != 200 || !strings.Contains(string(b), `"org":"acme"`) {
		t.Fatalf("tenant key create: %d %s", st, b)
	}
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/keys", betaH, map[string]any{"name": "beta-tenant-key"})
	if st != 200 {
		t.Fatalf("beta key create: %d %s", st, b)
	}

	// Audit API org filtering.
	auditOrg := func(h map[string]string, query string) []map[string]any {
		st, _, b := doHTTP(t, http.MethodGet, base+"/api/audit?limit=200"+query, h, nil)
		if st != 200 {
			t.Fatalf("audit query: %d %s", st, b)
		}
		var out struct {
			Entries []map[string]any `json:"entries"`
		}
		_ = json.Unmarshal(b, &out)
		return out.Entries
	}
	acmeEntries := auditOrg(acmeH, "&org=beta")
	if len(acmeEntries) == 0 {
		t.Fatal("expected acme audit entries")
	}
	for _, e := range acmeEntries {
		if e["org"] != "acme" {
			t.Fatalf("tenant audit leaked non-acme entry: %+v", e)
		}
	}
	betaEntries := auditOrg(superH, "&org=beta")
	if len(betaEntries) == 0 {
		t.Fatal("expected beta audit entries for superuser filter")
	}
	for _, e := range betaEntries {
		if e["org"] != "beta" {
			t.Fatalf("superuser org filter wrong: %+v", e)
		}
	}
	allEntries := auditOrg(superH, "")
	if len(allEntries) == 0 {
		t.Fatal("expected global audit entries")
	}
	st, _, vb := doHTTP(t, http.MethodGet, base+"/api/audit/verify", superH, nil)
	if st != 200 || !strings.Contains(string(vb), `"ok":true`) {
		t.Fatalf("audit hash chain invalid after org entries: %d %s", st, vb)
	}
}

func TestTenantConfigUpdatesOrgBudgetsAndRateLimit(t *testing.T) {
	raw := map[string]any{
		"logging": map[string]any{"stdout": false, "flushIntervalMs": 50},
		"organizations": []any{
			map[string]any{"name": "acme", "dailyBudgetUsd": 10, "monthlyBudgetUsd": 100, "rateLimit": map[string]any{"rpm": 50}},
			map[string]any{"name": "beta", "dailyBudgetUsd": 20, "monthlyBudgetUsd": 200, "rateLimit": map[string]any{"rpm": 60}},
		},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	st, super, _ := loginAPI(t, base, DefaultSuperUser, DefaultSuperPassword, "")
	if st != 200 {
		t.Fatalf("super login: %d", st)
	}
	superH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + super["token"].(string)}
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/users", superH, map[string]any{"username": "orgboss", "password": "OrgBoss@12345", "role": "org_admin", "org": "acme"})
	if st != 200 && st != 201 {
		t.Fatalf("create org_admin: %d %s", st, b)
	}
	st, orgLogin, _ := loginAPI(t, base, "orgboss", "OrgBoss@12345", "")
	if st != 200 {
		t.Fatalf("org_admin login: %d", st)
	}
	orgH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + orgLogin["token"].(string)}
	payload := map[string]any{
		"organization": map[string]any{
			"dailyBudgetUsd": 12.5, "monthlyBudgetUsd": 250,
			"rateLimit": map[string]any{"rpm": 120, "tpm": 50000, "concurrency": 8, "dailyRequests": 0, "dailyTokens": 0, "monthlyRequests": 0, "monthlyTokens": 0},
		},
	}
	st, _, b = doHTTP(t, http.MethodPut, base+"/api/tenant/config", orgH, payload)
	if st != 200 {
		t.Fatalf("tenant update: %d %s", st, b)
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	cfgMap, _ := out["config"].(map[string]any)
	orgInfo, _ := cfgMap["organization"].(map[string]any)
	if orgInfo["dailyBudgetUsd"] != 12.5 || orgInfo["monthlyBudgetUsd"] != 250.0 {
		t.Fatalf("tenant response budgets not updated: %+v", orgInfo)
	}
	// Verify persisted globally and only acme changed; beta stays intact.
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/config", superH, nil)
	if st != 200 {
		t.Fatalf("get config: %d", st)
	}
	var full map[string]any
	_ = json.Unmarshal(b, &full)
	orgs, _ := full["config"].(map[string]any)["organizations"].([]any)
	for _, it := range orgs {
		m, _ := it.(map[string]any)
		if m["name"] == "acme" {
			if m["dailyBudgetUsd"] != 12.5 || m["monthlyBudgetUsd"] != 250.0 {
				t.Fatalf("persisted acme budgets wrong: %+v", m)
			}
			rl, _ := m["rateLimit"].(map[string]any)
			if rl["rpm"] != 120.0 || rl["concurrency"] != 8.0 {
				t.Fatalf("persisted acme rateLimit wrong: %+v", rl)
			}
		}
		if m["name"] == "beta" {
			if m["dailyBudgetUsd"] != 20.0 || m["monthlyBudgetUsd"] != 200.0 {
				t.Fatalf("beta org must stay unchanged: %+v", m)
			}
		}
	}
	// Negative budget must be rejected.
	bad := map[string]any{"organization": map[string]any{"dailyBudgetUsd": -1}}
	st, _, b = doHTTP(t, http.MethodPut, base+"/api/tenant/config", orgH, bad)
	if st != 400 {
		t.Fatalf("negative budget should return 400, got %d %s", st, b)
	}
}

func TestTenantConfigUpdatesTeams(t *testing.T) {
	raw := map[string]any{
		"logging":       map[string]any{"stdout": false, "flushIntervalMs": 50},
		"organizations": []any{map[string]any{"name": "acme"}, map[string]any{"name": "beta"}},
		"teams":         []any{map[string]any{"name": "global-team"}, map[string]any{"name": "beta-team", "org": "beta"}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	st, super, _ := loginAPI(t, base, DefaultSuperUser, DefaultSuperPassword, "")
	if st != 200 {
		t.Fatalf("super login: %d", st)
	}
	superH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + super["token"].(string)}
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/users", superH, map[string]any{"username": "acmeteam", "password": "TeamAdmin@123", "role": "org_admin", "org": "acme"})
	if st != 200 && st != 201 {
		t.Fatalf("create org_admin: %d %s", st, b)
	}
	st, orgLogin, _ := loginAPI(t, base, "acmeteam", "TeamAdmin@123", "")
	if st != 200 {
		t.Fatalf("org_admin login: %d", st)
	}
	orgH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + orgLogin["token"].(string)}
	payload := map[string]any{"teams": []any{
		map[string]any{"name": "acme-core", "dailyBudgetUsd": 5, "monthlyBudgetUsd": 50},
		map[string]any{"name": "acme-ml", "dailyBudgetUsd": 0, "monthlyBudgetUsd": 0},
	}}
	st, _, b = doHTTP(t, http.MethodPut, base+"/api/tenant/config", orgH, payload)
	if st != 200 {
		t.Fatalf("tenant teams update: %d %s", st, b)
	}
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/config", superH, nil)
	if st != 200 {
		t.Fatalf("get config: %d", st)
	}
	if !strings.Contains(string(b), `"name":"acme-core"`) || !strings.Contains(string(b), `"org":"acme"`) {
		t.Fatalf("tenant teams not persisted: %s", b)
	}
	if !strings.Contains(string(b), `"name":"global-team"`) || !strings.Contains(string(b), `"name":"beta-team"`) {
		t.Fatalf("non-org teams must be preserved: %s", b)
	}
	// Cross-org team name conflict must be rejected.
	bad := map[string]any{"teams": []any{map[string]any{"name": "beta-team"}}}
	st, _, b = doHTTP(t, http.MethodPut, base+"/api/tenant/config", orgH, bad)
	if st != 400 {
		t.Fatalf("conflicting team name should return 400, got %d %s", st, b)
	}
}
