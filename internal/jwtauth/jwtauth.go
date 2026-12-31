// Package jwtauth provides a dependency-free OIDC/JWT verifier (discovery, JWKS, RS/PS/ES/HS algorithms).
package jwtauth

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Discovery holds the subset of OpenID Provider Metadata we use.
type Discovery struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
	EndSessionEndpoint    string `json:"end_session_endpoint"`
}

// Claims are validated JWT claims plus convenience accessors.
type Claims struct {
	Subject   string
	Issuer    string
	Audience  []string
	ExpiresAt int64
	IssuedAt  int64
	NotBefore int64
	Raw       map[string]any
}

// StringClaim returns a string claim by name.
func (c *Claims) StringClaim(name string) string {
	if c == nil || c.Raw == nil {
		return ""
	}
	s, _ := c.Raw[name].(string)
	return strings.TrimSpace(s)
}

// GroupsClaim extracts a group/role claim supporting string (space/comma separated) or string arrays.
func (c *Claims) GroupsClaim(name string) []string {
	if c == nil || c.Raw == nil || name == "" {
		return nil
	}
	return stringSlice(c.Raw[name])
}

func stringSlice(v any) []string {
	switch x := v.(type) {
	case string:
		return strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == ';' || r == ' ' })
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case []string:
		return append([]string(nil), x...)
	}
	return nil
}

// HTTPClient builds an HTTP client with optional custom CA and insecure TLS (for IdP/KMS endpoints).
func HTTPClient(timeout time.Duration, insecure bool, caFile string) (*http.Client, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecure} //nolint:gosec // explicit config option
	if strings.TrimSpace(caFile) != "" {
		pemData, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("读取 CA 文件失败：%v", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, errors.New("CA 文件中没有有效 PEM 证书")
		}
		tlsCfg.RootCAs = pool
	}
	return &http.Client{Timeout: timeout, Transport: &http.Transport{TLSClientConfig: tlsCfg}}, nil
}

// Discover fetches <issuer>/.well-known/openid-configuration.
func Discover(issuer string, client *http.Client) (*Discovery, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	if issuer == "" {
		return nil, errors.New("issuer 不能为空")
	}
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	url := issuer + "/.well-known/openid-configuration"
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("获取 OIDC Discovery 失败：%v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("OIDC Discovery 返回 HTTP %d", resp.StatusCode)
	}
	var d Discovery
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("OIDC Discovery 响应无效：%v", err)
	}
	if d.Issuer == "" {
		d.Issuer = issuer
	}
	if d.JWKSURI == "" {
		return nil, errors.New("OIDC Discovery 缺少 jwks_uri")
	}
	return &d, nil
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	K   string `json:"k"`
}

// Verifier verifies JWT access/ID tokens using JWKS or a static HMAC secret.
type Verifier struct {
	issuer      string
	audience    string
	jwksURL     string
	hmacSecret  []byte
	allowedAlgs map[string]bool
	client      *http.Client
	mu          sync.Mutex
	keys        []jwk
	fetchedAt   time.Time
	refreshSec  int64
	fetchTotal  int64
	fetchOK     int64
	fetchFail   int64
	cacheHits   int64
	cacheMisses int64
	unknownKid  int64
	verifyOK    int64
	verifyFail  int64
	lastAttempt int64
	lastSuccess int64
	lastError   string
}

// Stats is a snapshot of JWKS cache/rotation and verification counters.
type Stats struct {
	KeyCount            int      `json:"keyCount"`
	KeyIDs              []string `json:"keyIds"`
	FetchTotal          int64    `json:"fetchTotal"`
	FetchSuccess        int64    `json:"fetchSuccess"`
	FetchFailure        int64    `json:"fetchFailure"`
	CacheHits           int64    `json:"cacheHits"`
	CacheMisses         int64    `json:"cacheMisses"`
	UnknownKidRefreshes int64    `json:"unknownKidRefreshes"`
	VerifySuccess       int64    `json:"verifySuccess"`
	VerifyFailure       int64    `json:"verifyFailure"`
	LastAttemptAt       int64    `json:"lastAttemptAt"`
	LastSuccessAt       int64    `json:"lastSuccessAt"`
	LastError           string   `json:"lastError,omitempty"`
	RefreshSec          int64    `json:"refreshSec"`
	HasJWKS             bool     `json:"hasJwks"`
}

// Stats returns a copy of verifier cache/rotation metrics.
func (v *Verifier) Stats() Stats {
	if v == nil {
		return Stats{}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	ids := make([]string, 0, len(v.keys))
	for _, k := range v.keys {
		if k.Kid != "" {
			ids = append(ids, k.Kid)
		}
	}
	return Stats{
		KeyCount: len(v.keys), KeyIDs: ids, FetchTotal: v.fetchTotal, FetchSuccess: v.fetchOK, FetchFailure: v.fetchFail,
		CacheHits: v.cacheHits, CacheMisses: v.cacheMisses, UnknownKidRefreshes: v.unknownKid,
		VerifySuccess: v.verifyOK, VerifyFailure: v.verifyFail, LastAttemptAt: v.lastAttempt, LastSuccessAt: v.lastSuccess,
		LastError: v.lastError, RefreshSec: v.refreshSec, HasJWKS: v.jwksURL != "",
	}
}

// HasJWKS reports whether a remote JWKS URL is configured.
func (v *Verifier) HasJWKS() bool { return v != nil && v.jwksURL != "" }

// Refresh forces a JWKS fetch and updates cache metrics (returns the fetch error, if any).
func (v *Verifier) Refresh() error {
	if v == nil || v.jwksURL == "" {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.fetchLocked()
}

// fetchLocked performs a JWKS fetch. Caller must hold v.mu.
func (v *Verifier) fetchLocked() error {
	v.fetchTotal++
	v.lastAttempt = time.Now().UnixMilli()
	keys, err := fetchJWKS(v.client, v.jwksURL)
	if err != nil {
		v.fetchFail++
		v.lastError = err.Error()
		return err
	}
	v.keys = keys
	v.fetchedAt = time.Now()
	v.fetchOK++
	v.lastSuccess = time.Now().UnixMilli()
	v.lastError = ""
	return nil
}

// Options configures a Verifier.
type Options struct {
	Issuer     string
	Audience   string
	JWKSURL    string
	HMACSecret string
	Algorithms []string
	HTTPClient *http.Client
	RefreshSec int64
}

// NewVerifier creates a verifier. HMACSecret is intended for static HS256 deployments/tests;
// prefer asymmetric JWKS in production.
func NewVerifier(opts Options) (*Verifier, error) {
	v := &Verifier{
		issuer:      strings.TrimRight(strings.TrimSpace(opts.Issuer), "/"),
		audience:    strings.TrimSpace(opts.Audience),
		jwksURL:     strings.TrimSpace(opts.JWKSURL),
		hmacSecret:  []byte(opts.HMACSecret),
		client:      opts.HTTPClient,
		refreshSec:  opts.RefreshSec,
		allowedAlgs: map[string]bool{},
	}
	if v.client == nil {
		v.client = &http.Client{Timeout: 5 * time.Second}
	}
	if v.refreshSec <= 0 {
		v.refreshSec = 300
	}
	if len(opts.Algorithms) == 0 {
		if len(v.hmacSecret) > 0 && v.jwksURL == "" {
			opts.Algorithms = []string{"HS256"}
		} else {
			opts.Algorithms = []string{"RS256", "RS384", "RS512", "PS256", "ES256", "ES384", "ES512"}
		}
	}
	for _, a := range opts.Algorithms {
		a = strings.ToUpper(strings.TrimSpace(a))
		if a != "" {
			v.allowedAlgs[a] = true
		}
	}
	if v.jwksURL == "" && len(v.hmacSecret) == 0 {
		return nil, errors.New("JWT 校验需要 jwksUrl 或 hmacSecret")
	}
	return v, nil
}

func b64urlDecode(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func fetchJWKS(client *http.Client, url string) ([]jwk, error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("获取 JWKS 失败：%v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("JWKS 返回 HTTP %d", resp.StatusCode)
	}
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.Unmarshal(data, &set); err != nil {
		return nil, fmt.Errorf("JWKS 响应无效：%v", err)
	}
	if len(set.Keys) == 0 {
		return nil, errors.New("JWKS 中没有可用密钥")
	}
	return set.Keys, nil
}

func (v *Verifier) currentKeys(force bool) ([]jwk, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	fresh := time.Since(v.fetchedAt) < time.Duration(v.refreshSec)*time.Second
	if !force && len(v.keys) > 0 && fresh {
		v.cacheHits++
		return v.keys, nil
	}
	if v.jwksURL == "" {
		v.cacheHits++
		return nil, nil
	}
	v.cacheMisses++
	err := v.fetchLocked()
	if err != nil {
		if len(v.keys) > 0 {
			return v.keys, nil // serve stale keys on transient failure
		}
		return nil, err
	}
	if len(v.keys) == 0 {
		return nil, errors.New("JWKS 中没有可用密钥")
	}
	return v.keys, nil
}

func rsaPublicKey(n, e string) (*rsa.PublicKey, error) {
	nb, err := b64urlDecode(n)
	if err != nil {
		return nil, err
	}
	eb, err := b64urlDecode(e)
	if err != nil {
		return nil, err
	}
	eInt := new(big.Int).SetBytes(eb)
	if !eInt.IsInt64() || eInt.Int64() < 3 || eInt.Int64() > 1<<31-1 {
		return nil, errors.New("无效 RSA 公钥指数")
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(eInt.Int64())}, nil
}

func ecPublicKey(crv, x, y string) (*ecdsa.PublicKey, error) {
	var curve elliptic.Curve
	switch crv {
	case "P-256":
		curve = elliptic.P256()
	case "P-384":
		curve = elliptic.P384()
	case "P-521":
		curve = elliptic.P521()
	default:
		return nil, fmt.Errorf("不支持的 EC 曲线：%s", crv)
	}
	xb, err := b64urlDecode(x)
	if err != nil {
		return nil, err
	}
	yb, err := b64urlDecode(y)
	if err != nil {
		return nil, err
	}
	return &ecdsa.PublicKey{Curve: curve, X: new(big.Int).SetBytes(xb), Y: new(big.Int).SetBytes(yb)}, nil
}

func hashForAlg(alg string) (crypto.Hash, error) {
	switch alg {
	case "RS256", "PS256", "ES256", "HS256":
		return crypto.SHA256, nil
	case "RS384", "PS384", "ES384", "HS384":
		return crypto.SHA384, nil
	case "RS512", "PS512", "ES512", "HS512":
		return crypto.SHA512, nil
	}
	return 0, fmt.Errorf("不支持的 JWT 算法：%s", alg)
}

func digest(h crypto.Hash, data []byte) []byte {
	switch h {
	case crypto.SHA384:
		s := sha512.Sum384(data)
		return s[:]
	case crypto.SHA512:
		s := sha512.Sum512(data)
		return s[:]
	default:
		s := sha256.Sum256(data)
		return s[:]
	}
}

func (v *Verifier) verifyWithKeys(alg string, signingInput, sig []byte, kid string, keys []jwk) bool {
	h, err := hashForAlg(alg)
	if err != nil {
		return false
	}
	dig := digest(h, signingInput)
	switch {
	case strings.HasPrefix(alg, "HS"):
		secret := v.hmacSecret
		if len(secret) == 0 {
			for _, k := range keys {
				if k.Kty == "oct" && (kid == "" || k.Kid == kid) {
					if kb, err := b64urlDecode(k.K); err == nil {
						secret = kb
						break
					}
				}
			}
		}
		if len(secret) == 0 {
			return false
		}
		mac := hmac.New(h.New, secret)
		mac.Write(signingInput)
		return hmac.Equal(mac.Sum(nil), sig)
	case strings.HasPrefix(alg, "RS"), strings.HasPrefix(alg, "PS"):
		for _, k := range keys {
			if k.Kty != "RSA" || (kid != "" && k.Kid != kid) {
				continue
			}
			pub, err := rsaPublicKey(k.N, k.E)
			if err != nil {
				continue
			}
			if strings.HasPrefix(alg, "PS") {
				if rsa.VerifyPSS(pub, h, dig, sig, nil) == nil {
					return true
				}
			} else if rsa.VerifyPKCS1v15(pub, h, dig, sig) == nil {
				return true
			}
		}
		return false
	case strings.HasPrefix(alg, "ES"):
		for _, k := range keys {
			if k.Kty != "EC" || (kid != "" && k.Kid != kid) {
				continue
			}
			pub, err := ecPublicKey(k.Crv, k.X, k.Y)
			if err != nil {
				continue
			}
			size := (pub.Curve.Params().BitSize + 7) / 8
			if len(sig) != 2*size {
				continue
			}
			r := new(big.Int).SetBytes(sig[:size])
			s := new(big.Int).SetBytes(sig[size:])
			if ecdsa.Verify(pub, dig, r, s) {
				return true
			}
		}
		return false
	}
	return false
}

// Verify parses and validates a JWT (signature, alg allowlist, iss, aud, exp, nbf) and records metrics.
func (v *Verifier) Verify(token string) (*Claims, error) {
	c, err := v.verify(token)
	if v != nil {
		v.mu.Lock()
		if err == nil {
			v.verifyOK++
		} else {
			v.verifyFail++
		}
		v.mu.Unlock()
	}
	return c, err
}

// Verify parses and validates a JWT (signature, alg allowlist, iss, aud, exp, nbf).
func (v *Verifier) verify(token string) (*Claims, error) {
	if v == nil {
		return nil, errors.New("JWT 校验器未初始化")
	}
	token = strings.TrimSpace(token)
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("JWT 格式无效")
	}
	headerBytes, err := b64urlDecode(parts[0])
	if err != nil {
		return nil, errors.New("JWT header 无效")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Typ string `json:"typ"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, errors.New("JWT header 无效")
	}
	alg := strings.ToUpper(strings.TrimSpace(header.Alg))
	if alg == "" || alg == "NONE" || !v.allowedAlgs[alg] {
		return nil, fmt.Errorf("JWT 算法不被允许：%s", header.Alg)
	}
	sig, err := b64urlDecode(parts[2])
	if err != nil {
		return nil, errors.New("JWT 签名编码无效")
	}
	signingInput := []byte(parts[0] + "." + parts[1])
	keys, err := v.currentKeys(false)
	if err != nil {
		return nil, err
	}
	if !v.verifyWithKeys(alg, signingInput, sig, header.Kid, keys) {
		// Unknown kid or key rotation: force refresh once then retry.
		if v != nil {
			v.mu.Lock()
			v.unknownKid++
			v.mu.Unlock()
		}
		if keys2, ferr := v.currentKeys(true); ferr == nil {
			if !v.verifyWithKeys(alg, signingInput, sig, header.Kid, keys2) {
				return nil, errors.New("JWT 签名校验失败")
			}
		} else {
			return nil, errors.New("JWT 签名校验失败")
		}
	}
	payloadBytes, err := b64urlDecode(parts[1])
	if err != nil {
		return nil, errors.New("JWT payload 无效")
	}
	dec := json.NewDecoder(bytes.NewReader(payloadBytes))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		return nil, errors.New("JWT payload 无效")
	}
	now := time.Now().Unix()
	exp := claimInt64(raw["exp"])
	if exp <= 0 || exp <= now {
		return nil, errors.New("JWT 已过期或缺少 exp")
	}
	if nbf := claimInt64(raw["nbf"]); nbf > 0 && nbf > now+30 {
		return nil, errors.New("JWT 尚未生效（nbf）")
	}
	iss, _ := raw["iss"].(string)
	if v.issuer != "" && strings.TrimRight(strings.TrimSpace(iss), "/") != v.issuer {
		return nil, fmt.Errorf("JWT issuer 不匹配：%s", iss)
	}
	aud := stringSlice(raw["aud"])
	if v.audience != "" {
		matched := false
		for _, a := range aud {
			if a == v.audience {
				matched = true
				break
			}
		}
		if !matched {
			return nil, errors.New("JWT audience 不匹配")
		}
	}
	sub, _ := raw["sub"].(string)
	return &Claims{
		Subject: strings.TrimSpace(sub), Issuer: iss, Audience: aud,
		ExpiresAt: exp, IssuedAt: claimInt64(raw["iat"]), NotBefore: claimInt64(raw["nbf"]), Raw: raw,
	}, nil
}

func claimInt64(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		n, _ := x.Int64()
		return n
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	}
	return 0
}
