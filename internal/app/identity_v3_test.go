package app

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func signRS256Test(t *testing.T, priv *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	header := b64url([]byte(`{"alg":"RS256","kid":"` + kid + `","typ":"JWT"}`))
	payload, _ := json.Marshal(claims)
	input := header + "." + b64url(payload)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + b64url(sig)
}

func TestInferenceJWTJWKSRotationMetrics(t *testing.T) {
	priv1, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	priv2, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	curPriv := priv1
	curKid := "k1"
	jwksHits := 0
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		priv, kid := curPriv, curKid
		jwksHits++
		mu.Unlock()
		n := b64url(priv.PublicKey.N.Bytes())
		e := b64url(big.NewInt(int64(priv.PublicKey.E)).Bytes())
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{
			map[string]any{"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256", "n": n, "e": e},
		}})
	}))
	defer jwksSrv.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			"enabled": true, "issuer": "https://issuer.example", "audience": "airu",
			"jwksUrl": jwksSrv.URL, "jwksRefreshSec": 30, "algorithms": []any{"RS256"},
		},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	jrt := g.JWTAuthRuntime()
	if jrt == nil {
		t.Fatal("jwt runtime not initialized")
	}
	waitUntil(t, func() bool {
		st := jrt.Stats()
		return st.KeyCount == 1 && st.FetchSuccess >= 1
	}, 3*time.Second, "initial JWKS background fetch")
	now := time.Now().Unix()
	chat := func(token string) (int, string) {
		st, _, b := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token},
			map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		return st, string(b)
	}
	valid := signRS256Test(t, priv1, "k1", map[string]any{"sub": "alice", "iss": "https://issuer.example", "aud": "airu", "exp": now + 300})
	if st, b := chat(valid); st != 200 {
		t.Fatalf("valid JWKS token failed: %d %s", st, b)
	}
	badAud := signRS256Test(t, priv1, "k1", map[string]any{"sub": "alice", "iss": "https://issuer.example", "aud": "other", "exp": now + 300})
	if st, b := chat(badAud); st != 401 || !strings.Contains(b, "invalid_jwt") {
		t.Fatalf("wrong audience should 401 invalid_jwt: %d %s", st, b)
	}
	waitUntil(t, func() bool {
		st := jrt.Stats()
		return st.VerifySuccess >= 1 && st.VerifyFailure >= 1
	}, 2*time.Second, "JWT verify counters")
	snap := g.buildSnapshot()
	js, _ := snap["jwtAuth"].(map[string]any)
	if js == nil || js["keyCount"] != 1 || js["fetchSuccess"].(int64) < 1 {
		t.Fatalf("jwtAuth snapshot wrong: %+v", js)
	}
	metrics := g.Metrics.Render(snap, g.Config())
	for _, want := range []string{
		`airu_jwt_jwks_keys 1`,
		`airu_jwt_jwks_fetches_total{result="success"}`,
		`airu_jwt_jwks_last_success_timestamp_seconds`,
		`airu_jwt_verifications_total{result="success"}`,
		`airu_jwt_verifications_total{result="failure"}`,
	} {
		if !strings.Contains(metrics, want) {
			t.Fatalf("JWT metric %q missing:\n%s", want, metrics)
		}
	}
	// Key rotation: sign with a new kid/key; verifier must force-refresh JWKS on unknown kid.
	mu.Lock()
	curPriv = priv2
	curKid = "k2"
	mu.Unlock()
	rotated := signRS256Test(t, priv2, "k2", map[string]any{"sub": "alice", "iss": "https://issuer.example", "aud": "airu", "exp": now + 300})
	if st, b := chat(rotated); st != 200 {
		t.Fatalf("rotated JWKS token failed: %d %s", st, b)
	}
	st := jrt.Stats()
	if st.UnknownKidRefreshes < 1 || st.FetchSuccess < 2 || len(st.KeyIDs) != 1 || st.KeyIDs[0] != "k2" {
		t.Fatalf("rotation metrics wrong: %+v", st)
	}
	mu.Lock()
	hits := jwksHits
	mu.Unlock()
	if hits < 2 {
		t.Fatalf("expected background + rotation JWKS fetches, got %d", hits)
	}
}

func TestMFAPolicyEnforcementAndSessionManagement(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"mfaPolicy": map[string]any{"enforce": true, "roles": []any{"admin", "superuser"}},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	_, admin, _ := loginAPI(t, base, DefaultAdminUser, DefaultAdminPassword, "")
	token1, _ := admin["token"].(string)
	if token1 == "" || admin["mfaEnrollmentRequired"] != true {
		t.Fatalf("expected restricted session pending MFA enrollment: %+v", admin)
	}
	authH := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token1}
	// Normal APIs blocked until MFA enrolled; config overview/session still readable.
	if st, _, b := doHTTP(t, http.MethodGet, base+"/api/keys", authH, nil); st != 403 || !strings.Contains(string(b), "mfa_enrollment_required") {
		t.Fatalf("un-enrolled admin should be blocked: %d %s", st, b)
	}
	if st, _, _ := doHTTP(t, http.MethodGet, base+"/api/config", authH, nil); st != 200 {
		t.Fatalf("config GET should remain readable for UI during enrollment, got %d", st)
	}
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/auth/mfa/setup", authH, map[string]any{})
	if st != 200 {
		t.Fatalf("mfa setup: %d %s", st, b)
	}
	var setup map[string]any
	_ = json.Unmarshal(b, &setup)
	secret := setup["secret"].(string)
	code, err := totpCodeAt(secret, time.Now().UnixMilli()/mfaPeriodMs)
	if err != nil {
		t.Fatal(err)
	}
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/auth/mfa/enable", authH, map[string]any{"code": code})
	if st != 200 {
		t.Fatalf("mfa enable: %d %s", st, b)
	}
	var enabled map[string]any
	_ = json.Unmarshal(b, &enabled)
	codesAny := enabled["recoveryCodes"].([]any)
	if len(codesAny) != 8 {
		t.Fatalf("expected 8 recovery codes: %s", b)
	}
	recovery := make([]string, len(codesAny))
	for i, c := range codesAny {
		recovery[i] = c.(string)
	}
	if st, _, b := doHTTP(t, http.MethodGet, base+"/api/keys", authH, nil); st != 200 {
		t.Fatalf("after MFA enrollment normal APIs should work: %d %s", st, b)
	}
	// Password alone now requires MFA.
	if st, _, b := doHTTP(t, http.MethodPost, base+"/api/auth/login", map[string]string{"Content-Type": "application/json"},
		map[string]any{"username": DefaultAdminUser, "password": DefaultAdminPassword}); st != 401 || !strings.Contains(string(b), "mfa_required") {
		t.Fatalf("login without MFA code should require MFA: %d %s", st, b)
	}
	// Two more sessions via recovery codes.
	_, login2, _ := loginAPI(t, base, DefaultAdminUser, DefaultAdminPassword, recovery[0])
	_, login3, _ := loginAPI(t, base, DefaultAdminUser, DefaultAdminPassword, recovery[1])
	token2, _ := login2["token"].(string)
	token3, _ := login3["token"].(string)
	if token2 == "" || token3 == "" {
		t.Fatalf("recovery-code logins failed: %+v %+v", login2, login3)
	}
	// List sessions and revoke one of the other sessions.
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/auth/sessions", authH, nil)
	if st != 200 {
		t.Fatalf("list sessions: %d %s", st, b)
	}
	var sessResp map[string]any
	_ = json.Unmarshal(b, &sessResp)
	sessions := sessResp["sessions"].([]any)
	if len(sessions) < 3 {
		t.Fatalf("expected >=3 sessions, got %s", b)
	}
	otherID := ""
	currentID, _ := sessResp["current"].(string)
	for _, it := range sessions {
		sm := it.(map[string]any)
		if sm["current"] != true && sm["id"] != currentID && otherID == "" {
			otherID, _ = sm["id"].(string)
		}
	}
	if otherID == "" {
		t.Fatalf("no other session found: %s", b)
	}
	if st, _, b := doHTTP(t, http.MethodDelete, base+"/api/auth/sessions/"+otherID, authH, nil); st != 200 {
		t.Fatalf("revoke session: %d %s", st, b)
	}
	check := func(tok string) int {
		st, _, _ := doHTTP(t, http.MethodGet, base+"/api/keys", map[string]string{"Authorization": "Bearer " + tok}, nil)
		return st
	}
	revokedCount := 0
	if check(token2) != 200 {
		revokedCount++
	}
	if check(token3) != 200 {
		revokedCount++
	}
	if revokedCount != 1 || check(token1) != 200 {
		t.Fatalf("expected exactly one of token2/token3 revoked and token1 valid: revoked=%d t1=%d t2=%d t3=%d", revokedCount, check(token1), check(token2), check(token3))
	}
	if st, _, b := doHTTP(t, http.MethodPost, base+"/api/auth/sessions/revoke-others", authH, map[string]any{}); st != 200 || !strings.Contains(string(b), `"revoked":1`) {
		t.Fatalf("revoke others: %d %s", st, b)
	}
	if check(token2) == 200 && check(token3) == 200 {
		t.Fatal("revoke-others should invalidate remaining other session")
	}
	if check(token1) != 200 {
		t.Fatal("current session must remain valid after revoke-others")
	}
	// Mandatory MFA policy blocks disabling MFA.
	st, _, b = doHTTP(t, http.MethodPost, base+"/api/auth/mfa/disable", authH, map[string]any{"password": DefaultAdminPassword, "code": recovery[2]})
	if st != 400 || !strings.Contains(string(b), "策略") {
		t.Fatalf("disable MFA should be forbidden by policy: %d %s", st, b)
	}
	// Session info reflects enrollment complete.
	st, _, b = doHTTP(t, http.MethodGet, base+"/api/auth/session", authH, nil)
	if st != 200 || !strings.Contains(string(b), `"mfaEnrollmentRequired":false`) {
		t.Fatalf("session info wrong: %d %s", st, b)
	}
}
