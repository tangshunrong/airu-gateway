package jwtauth

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func signHS256(t *testing.T, secret string, claims map[string]any) string {
	t.Helper()
	header := b64([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, _ := json.Marshal(claims)
	input := header + "." + b64(payload)
	mac := hmacSHA256Test([]byte(secret), input)
	return input + "." + b64(mac)
}

func hmacSHA256Test(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func TestVerifierHS256(t *testing.T) {
	now := time.Now().Unix()
	claims := map[string]any{
		"sub": "user-1", "iss": "https://idp.example.com", "aud": "airu",
		"exp": now + 300, "nbf": now - 10, "scope": "chat", "roles": []any{"admin", "dev"},
	}
	tok := signHS256(t, "supersecret", claims)
	v, err := NewVerifier(Options{Issuer: "https://idp.example.com", Audience: "airu", HMACSecret: "supersecret"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := v.Verify(tok)
	if err != nil {
		t.Fatalf("verify failed: %v", err)
	}
	if c.Subject != "user-1" || c.StringClaim("scope") != "chat" {
		t.Fatalf("claims wrong: %+v", c)
	}
	if groups := c.GroupsClaim("roles"); len(groups) != 2 || groups[0] != "admin" {
		t.Fatalf("groups wrong: %+v", groups)
	}
	// Wrong secret / tampered payload / wrong audience / issuer / expired.
	vWrong, _ := NewVerifier(Options{Issuer: "https://idp.example.com", Audience: "airu", HMACSecret: "other"})
	if _, err := vWrong.Verify(tok); err == nil {
		t.Fatal("wrong secret must fail")
	}
	vAud, _ := NewVerifier(Options{Issuer: "https://idp.example.com", Audience: "other", HMACSecret: "supersecret"})
	if _, err := vAud.Verify(tok); err == nil {
		t.Fatal("wrong audience must fail")
	}
	vIss, _ := NewVerifier(Options{Issuer: "https://other.example.com", Audience: "airu", HMACSecret: "supersecret"})
	if _, err := vIss.Verify(tok); err == nil {
		t.Fatal("wrong issuer must fail")
	}
	expired := signHS256(t, "supersecret", map[string]any{"sub": "u", "iss": "https://idp.example.com", "aud": "airu", "exp": now - 1})
	if _, err := v.Verify(expired); err == nil {
		t.Fatal("expired token must fail")
	}
	parts := strings.Split(tok, ".")
	if _, err := v.Verify(parts[0] + "." + b64([]byte(`{"sub":"evil","exp":9999999999,"iss":"https://idp.example.com","aud":"airu"}`)) + "." + parts[2]); err == nil {
		t.Fatal("tampered token must fail")
	}
	if _, err := v.Verify("not-a-jwt"); err == nil {
		t.Fatal("garbage must fail")
	}
}

func TestVerifierRS256JWKS(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pub := &priv.PublicKey
	n := b64(pub.N.Bytes())
	e := b64(big.NewInt(int64(pub.E)).Bytes())
	var jwksHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwksHits++
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{
			map[string]any{"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256", "n": n, "e": e},
		}})
	}))
	defer srv.Close()
	v, err := NewVerifier(Options{Issuer: "https://issuer.example", Audience: "aud1", JWKSURL: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	sign := func(claims map[string]any) string {
		header := b64([]byte(`{"alg":"RS256","kid":"k1","typ":"JWT"}`))
		payload, _ := json.Marshal(claims)
		input := header + "." + b64(payload)
		sum := sha256.Sum256([]byte(input))
		sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		return input + "." + b64(sig)
	}
	tok := sign(map[string]any{"sub": "alice", "iss": "https://issuer.example", "aud": "aud1", "exp": time.Now().Add(time.Minute).Unix()})
	c, err := v.Verify(tok)
	if err != nil || c.Subject != "alice" {
		t.Fatalf("RS256 verify failed: %+v %v", c, err)
	}
	if jwksHits == 0 {
		t.Fatal("expected JWKS fetch")
	}
	// None algorithm must be rejected.
	noneTok := b64([]byte(`{"alg":"none"}`)) + "." + b64([]byte(`{"sub":"x","iss":"https://issuer.example","aud":"aud1","exp":9999999999}`)) + "."
	if _, err := v.Verify(noneTok); err == nil {
		t.Fatal("alg none must be rejected")
	}
}

func TestDiscover(t *testing.T) {
	var issuer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks",
		})
	}))
	defer srv.Close()
	issuer = srv.URL
	d, err := Discover(issuer+"/", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if d.JWKSURI != issuer+"/jwks" || d.AuthorizationEndpoint != issuer+"/authorize" {
		t.Fatalf("discovery wrong: %+v", d)
	}
}
