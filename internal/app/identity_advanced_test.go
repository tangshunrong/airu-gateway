package app

import (
	"bytes"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func configLDAPForTest(rawURL string) config.LDAPConfig {
	return config.LDAPConfig{
		Enabled: true, URL: rawURL, BindDN: "cn=service,dc=example,dc=com", BindPassword: "svc-pass",
		BaseDN: "ou=users,dc=example,dc=com", UserFilter: "(|(uid={username})(mail={username}))",
		GroupAttribute: "memberOf", OrgAttribute: "org", AdminGroups: []string{"airu-admins"},
		DefaultRole: "viewer", TimeoutMs: 3000,
	}
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func signTestHS256(secret string, claims map[string]any) string {
	header := b64url([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, _ := json.Marshal(claims)
	input := header + "." + b64url(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(input))
	return input + "." + b64url(mac.Sum(nil))
}

func TestMFATOTPAndRecoveryCodes(t *testing.T) {
	dir := t.TempDir()
	am := NewAuthManager(Options{DataDir: dir})
	login := am.Login("admin", DefaultAdminPassword)
	if login == nil {
		t.Fatal("initial login failed")
	}
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+login.Token)
	id := am.Authenticate(req)
	if id.Via != "session" || id.Role != RoleAdmin {
		t.Fatalf("unexpected identity: %+v", id)
	}
	secret, uri, err := am.BeginMFASetup(id)
	if err != nil || secret == "" || !strings.HasPrefix(uri, "otpauth://totp/") {
		t.Fatalf("begin setup: %q %q %v", secret, uri, err)
	}
	step := time.Now().UnixMilli() / mfaPeriodMs
	code, err := totpCodeAt(secret, step)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := am.EnableMFA(id, "000000"); err == nil {
		t.Fatal("wrong code must not enable MFA")
	}
	recovery, err := am.EnableMFA(id, code)
	if err != nil || len(recovery) != 8 {
		t.Fatalf("enable MFA: codes=%v err=%v", recovery, err)
	}
	// Password alone now requires MFA; wrong code fails.
	if res, mfa := am.LoginDetailed("admin", DefaultAdminPassword, ""); res != nil || !mfa {
		t.Fatalf("expected mfaRequired, res=%v mfa=%v", res, mfa)
	}
	if res, mfa := am.LoginDetailed("admin", DefaultAdminPassword, "123456"); res != nil || mfa {
		t.Fatal("wrong TOTP code must fail")
	}
	// Fresh TOTP for next step.
	code2, _ := totpCodeAt(secret, time.Now().UnixMilli()/mfaPeriodMs)
	if res, mfa := am.LoginDetailed("admin", DefaultAdminPassword, code2); res == nil || mfa {
		t.Fatalf("TOTP login failed: %v %v", res, mfa)
	}
	// Recovery code works once.
	if res, mfa := am.LoginDetailed("admin", DefaultAdminPassword, recovery[0]); res == nil || mfa {
		t.Fatalf("recovery login failed: %v %v", res, mfa)
	}
	if res, mfa := am.LoginDetailed("admin", DefaultAdminPassword, recovery[0]); res != nil || mfa {
		t.Fatal("recovery code must be single-use")
	}
	// Disable with password + TOTP, persisted state reloads cleanly.
	login2, _ := am.LoginDetailed("admin", DefaultAdminPassword, recovery[1])
	req.Header.Set("Authorization", "Bearer "+login2.Token)
	id2 := am.Authenticate(req)
	code3, _ := totpCodeAt(secret, time.Now().UnixMilli()/mfaPeriodMs)
	if err := am.DisableMFA(id2, DefaultAdminPassword, code3); err != nil {
		t.Fatalf("disable MFA: %v", err)
	}
	am2 := NewAuthManager(Options{DataDir: dir})
	if res, _ := am2.LoginDetailed("admin", DefaultAdminPassword, ""); res == nil {
		t.Fatal("login without MFA after disable should work")
	}
}

func TestLocalUsersAndPermissions(t *testing.T) {
	dir := t.TempDir()
	am := NewAuthManager(Options{DataDir: dir})
	u, err := am.CreateLocalUser(LocalUserInput{Username: "tenant-admin", Password: "Tenant@12345", Role: RoleOrgAdmin, Org: "acme"})
	if err != nil {
		t.Fatalf("create org admin: %v", err)
	}
	if u.Role != RoleOrgAdmin || u.Org != "acme" || u.MFAEnabled {
		t.Fatalf("unexpected user view: %+v", u)
	}
	if _, err := am.CreateLocalUser(LocalUserInput{Username: "tenant-admin", Password: "Tenant@12345", Role: RoleViewer}); err == nil {
		t.Fatal("duplicate username must fail")
	}
	if _, err := am.CreateLocalUser(LocalUserInput{Username: "weak", Password: "short", Role: RoleViewer}); err == nil {
		t.Fatal("weak password must fail")
	}
	if _, err := am.CreateLocalUser(LocalUserInput{Username: "v", Password: "Viewer@12345", Role: "bogus"}); err == nil {
		t.Fatal("invalid role must fail")
	}
	if _, err := am.CreateLocalUser(LocalUserInput{Username: "v2", Password: "Viewer@12345", Role: RoleViewer, Permissions: []string{"bogus:perm"}}); err == nil {
		t.Fatal("unknown permission must fail")
	}
	// Role org_admin has tenant permissions but not global config write / user management / super.
	idOrg := AuthIdentity{Role: RoleOrgAdmin, Username: "tenant-admin", Org: "acme", Via: "session", Authenticated: true}
	if !identityHasPerm(idOrg, PermKeys) || !identityHasPerm(idOrg, PermBilling) {
		t.Fatal("org_admin should manage keys/billing")
	}
	if identityHasPerm(idOrg, PermConfigWrite) || identityHasPerm(idOrg, PermUsers) || identityHasPerm(idOrg, PermSuper) {
		t.Fatal("org_admin must not hold global admin permissions")
	}
	// Custom viewer with keys:manage gets that permission additively.
	if _, err := am.CreateLocalUser(LocalUserInput{Username: "key-ops", Password: "KeyOps@12345", Role: RoleViewer, Permissions: []string{PermKeys}}); err != nil {
		t.Fatal(err)
	}
	res := am.Login("key-ops", "KeyOps@12345")
	if res == nil || res.Role != RoleViewer {
		t.Fatalf("local login failed: %+v", res)
	}
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+res.Token)
	kid := am.Authenticate(req)
	if !identityHasPerm(kid, PermKeys) || !identityHasPerm(kid, PermConfigRead) || identityHasPerm(kid, PermConfigWrite) {
		t.Fatalf("custom perms wrong: %+v", effectivePermissions(kid))
	}
	// Persisted across restart.
	am2 := NewAuthManager(Options{DataDir: dir})
	if res2 := am2.Login("tenant-admin", "Tenant@12345"); res2 == nil || res2.Role != RoleOrgAdmin {
		t.Fatal("local user not persisted")
	}
	if len(am2.ListUsers()) < 4 {
		t.Fatalf("expected builtins + local users, got %+v", am2.ListUsers())
	}
	if err := am2.DeleteLocalUser("key-ops"); err != nil {
		t.Fatalf("delete local user: %v", err)
	}
	if am2.Login("key-ops", "KeyOps@12345") != nil {
		t.Fatal("deleted user must not login")
	}
	if err := am2.DeleteLocalUser("admin"); err == nil {
		t.Fatal("built-in accounts cannot be deleted")
	}
}

func loginAPI(t *testing.T, base, username, password, mfa string) (int, map[string]any, http.Header) {
	t.Helper()
	body := map[string]any{"username": username, "password": password}
	if mfa != "" {
		body["mfaCode"] = mfa
	}
	st, hdr, b := doHTTP(t, http.MethodPost, base+"/api/auth/login", map[string]string{"Content-Type": "application/json"}, body)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return st, out, hdr
}

func TestUsersAndTenantIsolationAPI(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"organizations": []any{
			map[string]any{"name": "acme", "dailyBudgetUsd": 100, "monthlyBudgetUsd": 1000},
			map[string]any{"name": "beta", "dailyBudgetUsd": 100, "monthlyBudgetUsd": 1000},
		},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	st, super, _ := loginAPI(t, base, DefaultSuperUser, DefaultSuperPassword, "")
	if st != 200 || super["token"] == "" {
		t.Fatalf("super login failed: %d %+v", st, super)
	}
	superH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + super["token"].(string)}
	// Create two org admins through the users API.
	for _, org := range []string{"acme", "beta"} {
		st, _, b := doHTTP(t, http.MethodPost, base+"/api/users", superH, map[string]any{
			"username": org + "-admin", "password": "Tenant@12345", "role": "org_admin", "org": org,
		})
		if st != 200 {
			t.Fatalf("create %s admin: %d %s", org, st, b)
		}
	}
	// Non-super admin cannot list users.
	_, adminLogin, _ := loginAPI(t, base, "admin", DefaultAdminPassword, "")
	adminH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + adminLogin["token"].(string)}
	if st, _, _ := doHTTP(t, http.MethodGet, base+"/api/users", adminH, nil); st != 403 && st != 401 {
		t.Fatalf("built-in admin should not manage users, got %d", st)
	}
	_, acmeLogin, _ := loginAPI(t, base, "acme-admin", "Tenant@12345", "")
	if acmeLogin["role"] != RoleOrgAdmin {
		t.Fatalf("acme login wrong: %+v", acmeLogin)
	}
	acmeH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + acmeLogin["token"].(string)}
	// org_admin cannot modify global config.
	if st, _, _ := doHTTP(t, http.MethodPut, base+"/api/config", acmeH, map[string]any{"config": raw}); st != 401 && st != 403 {
		t.Fatalf("org_admin config update should be denied, got %d", st)
	}
	// Create a key as acme; org forced to acme even if request tries beta.
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys", acmeH, map[string]any{"name": "acme-key", "org": "beta", "models": []any{"m1"}})
	if st != 200 {
		t.Fatalf("acme create key: %d %s", st, b)
	}
	var created map[string]any
	_ = json.Unmarshal(b, &created)
	rec := created["record"].(map[string]any)
	if rec["org"] != "acme" {
		t.Fatalf("tenant org must be forced to acme, got %+v", rec)
	}
	keyID := rec["id"].(string)
	// Beta admin sees no acme keys and cannot revoke them.
	_, betaLogin, _ := loginAPI(t, base, "beta-admin", "Tenant@12345", "")
	betaH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + betaLogin["token"].(string)}
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/keys", betaH, nil)
	var list map[string]any
	_ = json.Unmarshal(b, &list)
	if st != 200 || len(list["keys"].([]any)) != 0 {
		t.Fatalf("beta should see no keys: %d %s", st, b)
	}
	if st, _, _ := doHTTP(t, http.MethodPost, base+"/api/keys/"+keyID+"/revoke", betaH, map[string]any{}); st != 404 {
		t.Fatalf("beta revoking acme key should 404, got %d", st)
	}
	// Acme admin can revoke own key.
	if st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys/"+keyID+"/revoke", acmeH, map[string]any{}); st != 200 {
		t.Fatalf("acme revoke own key: %d %s", st, b)
	}
	// Superuser can reset MFA for a user.
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/users/acme-admin/mfa/reset", superH, map[string]any{})
	if st != 200 {
		t.Fatalf("reset MFA: %d %s", st, b)
	}
	// Delete user via superuser.
	if st, _, b := doHTTP(t, http.MethodDelete, base+"/api/users/beta-admin", superH, nil); st != 200 {
		t.Fatalf("delete user: %d %s", st, b)
	}
}

func TestOIDCLoginFlow(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	n := b64url(priv.PublicKey.N.Bytes())
	e := b64url(big.NewInt(int64(priv.PublicKey.E)).Bytes())
	var issuer string
	var tokenCalls int
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
			"token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{
			map[string]any{"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256", "n": n, "e": e},
		}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		tokenCalls++
		_ = r.ParseForm()
		code := r.Form.Get("code")
		if !strings.HasPrefix(code, "code-") || r.Form.Get("code_verifier") == "" {
			http.Error(w, "bad code/verifier", 400)
			return
		}
		nonce := strings.TrimPrefix(code, "code-")
		claims := map[string]any{
			"iss": issuer, "aud": "gateway-client", "sub": "sub-123", "exp": time.Now().Add(5 * time.Minute).Unix(),
			"iat": time.Now().Unix(), "nonce": nonce, "preferred_username": "oidc-user", "email": "oidc-user@acme.example",
			"groups": []string{"airu-admins"}, "org": "acme", "permissions": []string{"billing:read"},
		}
		header := b64url([]byte(`{"alg":"RS256","kid":"k1","typ":"JWT"}`))
		payload, _ := json.Marshal(claims)
		input := header + "." + b64url(payload)
		sum := sha256.Sum256([]byte(input))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, sum[:])
		_ = json.NewEncoder(w).Encode(map[string]any{"id_token": input + "." + b64url(sig), "access_token": "at"})
	})
	provider := httptest.NewServer(mux)
	defer provider.Close()
	issuer = provider.URL

	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{},
		"models":    []any{},
		"oidc": map[string]any{
			"enabled": true, "issuer": issuer, "clientId": "gateway-client", "clientSecret": "client-secret",
			"adminGroups": []any{"airu-admins"}, "allowedDomains": []any{"acme.example"},
		},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	noFollow := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(base + "/api/auth/oidc/login?redirect=/dashboard")
	if err != nil {
		t.Fatalf("oidc login: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("oidc login status %d", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(loc.String(), provider.URL+"/authorize") {
		t.Fatalf("unexpected authorize redirect: %s", loc.String())
	}
	state := loc.Query().Get("state")
	nonce := loc.Query().Get("nonce")
	if state == "" || nonce == "" || loc.Query().Get("code_challenge") == "" || loc.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("missing PKCE/state params: %s", loc.String())
	}
	cbResp, err := noFollow.Get(base + "/api/auth/oidc/callback?code=code-" + url.QueryEscape(nonce) + "&state=" + url.QueryEscape(state))
	if err != nil {
		t.Fatalf("oidc callback: %v", err)
	}
	cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusFound || cbResp.Header.Get("Location") != "/dashboard" {
		b, _ := io.ReadAll(cbResp.Body)
		t.Fatalf("callback wrong: %d location=%q body=%s", cbResp.StatusCode, cbResp.Header.Get("Location"), b)
	}
	cookies := cbResp.Cookies()
	if len(cookies) == 0 || cookies[0].Name != SessionCookieName {
		t.Fatalf("expected session cookie, got %+v", cookies)
	}
	req, _ := http.NewRequest(http.MethodGet, base+"/api/auth/session", nil)
	req.AddCookie(cookies[0])
	sessResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var sess map[string]any
	_ = json.NewDecoder(sessResp.Body).Decode(&sess)
	sessResp.Body.Close()
	if sess["authenticated"] != true || sess["username"] != "oidc-user" || sess["role"] != RoleAdmin || sess["org"] != "acme" {
		t.Fatalf("unexpected OIDC session: %+v", sess)
	}
	if tokenCalls != 1 {
		t.Fatalf("token endpoint calls = %d", tokenCalls)
	}
	// Tampered state must fail.
	bad, _ := noFollow.Get(base + "/api/auth/oidc/callback?code=x&state=" + url.QueryEscape(state+"x"))
	if bad.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tampered state should 401, got %d", bad.StatusCode)
	}
	bad.Body.Close()
}

func TestLDAPAuthentication(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	userDN := "uid=alice,ou=users,dc=example,dc=com"
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveFakeLDAP(conn, userDN)
		}
	}()
	cfg := configLDAPForTest("ldap://" + ln.Addr().String())
	id, err := AuthenticateLDAP(cfg, "alice", "ldap-pass")
	if err != nil {
		t.Fatalf("LDAP auth failed: %v", err)
	}
	if id.Username != "alice" || id.Role != RoleAdmin || id.Org != "acme" || len(id.Groups) == 0 {
		t.Fatalf("unexpected LDAP identity: %+v", id)
	}
	if _, err := AuthenticateLDAP(cfg, "alice", "wrong"); err == nil {
		t.Fatal("wrong LDAP password must fail")
	}
	if _, err := AuthenticateLDAP(cfg, "nobody", "x"); err == nil {
		t.Fatal("unknown LDAP user must fail")
	}
}

// helpers for fake LDAP server

type testLDAPMsg struct {
	id    int
	opTag byte
	opVal []byte
}

func readTestLDAPMessage(conn net.Conn) (*testLDAPMsg, error) {
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		return nil, err
	}
	if hdr[0] != 0x30 {
		return nil, io.ErrUnexpectedEOF
	}
	l := int(hdr[1])
	if l&0x80 != 0 {
		n := l & 0x7f
		lb := make([]byte, n)
		if _, err := io.ReadFull(conn, lb); err != nil {
			return nil, err
		}
		l = 0
		for _, x := range lb {
			l = l<<8 | int(x)
		}
	}
	buf := make([]byte, l)
	if _, err := io.ReadFull(conn, buf); err != nil {
		return nil, err
	}
	tag, val, rest, err := berParse(buf)
	if err != nil || tag != 0x02 {
		return nil, io.ErrUnexpectedEOF
	}
	id := berIntValue(val)
	opTag, opVal, _, err := berParse(rest)
	if err != nil {
		return nil, err
	}
	return &testLDAPMsg{id: id, opTag: opTag, opVal: opVal}, nil
}

func writeTestLDAPMessage(conn net.Conn, id int, op []byte) {
	body := append(berInt(0x02, id), op...)
	_, _ = conn.Write(berTLV(0x30, body))
}

func ldapResultOp(tag byte, code int) []byte {
	return berTLV(tag, append(append(berInt(0x0a, code), berStr(0x04, "")...), berStr(0x04, "")...))
}

func serveFakeLDAP(conn net.Conn, userDN string) {
	defer conn.Close()
	boundDN := ""
	for {
		msg, err := readTestLDAPMessage(conn)
		if err != nil {
			return
		}
		switch msg.opTag {
		case 0x60: // bind
			t1, t2, r, _ := berParse(msg.opVal)
			_ = t1
			_ = t2
			fields := [][]byte{}
			cur := msg.opVal
			for len(cur) > 0 {
				t, v, rr, err := berParse(cur)
				if err != nil {
					break
				}
				_ = t
				fields = append(fields, v)
				cur = rr
			}
			_ = r
			if len(fields) < 3 {
				writeTestLDAPMessage(conn, msg.id, ldapResultOp(0x61, 2))
				continue
			}
			dn := string(fields[1])
			pw := string(fields[2])
			code := 0
			switch {
			case dn == "cn=service,dc=example,dc=com" && pw == "svc-pass":
				boundDN = dn
			case dn == userDN && pw == "ldap-pass":
				boundDN = dn
			default:
				code = 49
			}
			writeTestLDAPMessage(conn, msg.id, ldapResultOp(0x61, code))
			_ = boundDN
		case 0x63: // search
			// Parse base DN and filter string roughly from BER value.
			_, base, rest, _ := berParse(msg.opVal)
			_ = base
			// Find equality filter strings inside rest; if username "alice" present return entry.
			if bytes.Contains(rest, []byte("alice")) {
				attrs := []byte{}
				addAttr := func(name string, vals ...string) {
					valsBER := []byte{}
					for _, v := range vals {
						valsBER = append(valsBER, berStr(0x04, v)...)
					}
					attrs = append(attrs, berTLV(0x30, append(berStr(0x04, name), berTLV(0x31, valsBER)...))...)
				}
				addAttr("memberOf", "cn=airu-admins,ou=groups,dc=example,dc=com")
				addAttr("org", "acme")
				entry := berTLV(0x64, append(berStr(0x04, userDN), berTLV(0x30, attrs)...))
				writeTestLDAPMessage(conn, msg.id, entry)
			}
			writeTestLDAPMessage(conn, msg.id, ldapResultOp(0x65, 0))
		default:
			writeTestLDAPMessage(conn, msg.id, ldapResultOp(0x65, 2))
		}
	}
}

func TestInferenceJWTAuth(t *testing.T) {
	var gotAuth string
	var calls int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"apiKeys":   map[string]any{"requireForInference": true},
		"jwtAuth": map[string]any{
			"enabled": true, "issuer": "https://issuer.example", "audience": "airu", "hmacSecret": "jwt-secret",
			"allowedModels": []any{"m1"}, "teamClaim": "team", "orgClaim": "org",
		},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	chat := func(token string) (int, string, string) {
		h := map[string]string{"Content-Type": "application/json"}
		if token != "" {
			h["Authorization"] = "Bearer " + token
		}
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", h, map[string]any{
			"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		return st, string(b), gotAuth
	}
	if st, b, _ := chat(""); st != 401 || !strings.Contains(b, "missing_api_key") {
		t.Fatalf("missing key should 401: %d %s", st, b)
	}
	now := time.Now().Unix()
	valid := signTestHS256("jwt-secret", map[string]any{
		"sub": "jwt-user", "iss": "https://issuer.example", "aud": "airu", "exp": now + 300,
		"models": []any{"m1"}, "team": "team-a", "org": "acme",
	})
	if st, b, upAuth := chat(valid); st != 200 {
		t.Fatalf("valid JWT should succeed: %d %s", st, b)
	} else if strings.Contains(upAuth, valid) || strings.Contains(upAuth, "eyJ") {
		t.Fatalf("gateway JWT must not be forwarded upstream by default: %q", upAuth)
	}
	if calls != 1 {
		t.Fatalf("upstream calls = %d", calls)
	}
	notAllowed := signTestHS256("jwt-secret", map[string]any{
		"sub": "jwt-user", "iss": "https://issuer.example", "aud": "airu", "exp": now + 300, "models": []any{"other"},
	})
	if st, b, _ := chat(notAllowed); st != 403 || !strings.Contains(b, "model_not_allowed") {
		t.Fatalf("JWT model allowlist should 403: %d %s", st, b)
	}
	wrongAud := signTestHS256("jwt-secret", map[string]any{
		"sub": "jwt-user", "iss": "https://issuer.example", "aud": "wrong", "exp": now + 300,
	})
	if st, b, _ := chat(wrongAud); st != 401 || !strings.Contains(b, "invalid_jwt") {
		t.Fatalf("wrong audience should 401 invalid_jwt: %d %s", st, b)
	}
}
