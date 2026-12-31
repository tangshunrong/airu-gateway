package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/jwtauth"
)

type oidcStatePayload struct {
	N string `json:"n"` // nonce
	V string `json:"v"` // PKCE code_verifier
	R string `json:"r"` // post-login redirect path
	U string `json:"u"` // redirect_uri used in authorization request
	E int64  `json:"e"` // expiry (unix seconds)
}

// OIDCClient implements native OIDC authorization-code + PKCE login.
type OIDCClient struct {
	cfg      config.OIDCConfig
	client   *http.Client
	stateKey []byte
	mu       sync.Mutex
	disc     *jwtauth.Discovery
	discAt   time.Time
	verifier *jwtauth.Verifier
	verAt    time.Time
}

func NewOIDCClient(cfg config.OIDCConfig, clusterSecret string) (*OIDCClient, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	client, err := jwtauth.HTTPClient(time.Duration(cfg.TimeoutMs)*time.Millisecond, cfg.InsecureSkipVerify, cfg.TLSCAFile)
	if err != nil {
		return nil, err
	}
	key := []byte(clusterSecret)
	if len(key) == 0 {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
	}
	return &OIDCClient{cfg: cfg, client: client, stateKey: key}, nil
}

func (o *OIDCClient) Config() config.OIDCConfig {
	if o == nil {
		return config.OIDCConfig{}
	}
	return o.cfg
}

func (o *OIDCClient) ensure(ctxLock bool) (*jwtauth.Discovery, *jwtauth.Verifier, error) {
	if ctxLock {
		o.mu.Lock()
		defer o.mu.Unlock()
	}
	needDisc := o.disc == nil || time.Since(o.discAt) > 10*time.Minute
	if needDisc {
		d, err := jwtauth.Discover(o.cfg.Issuer, o.client)
		if err != nil {
			return nil, nil, err
		}
		o.disc = d
		o.discAt = time.Now()
	}
	if o.verifier == nil || time.Since(o.verAt) > 10*time.Minute || needDisc {
		v, err := jwtauth.NewVerifier(jwtauth.Options{
			Issuer: o.cfg.Issuer, Audience: o.cfg.ClientID, JWKSURL: o.disc.JWKSURI, HTTPClient: o.client,
			Algorithms: []string{"RS256", "RS384", "RS512", "PS256", "ES256", "ES384", "ES512"},
		})
		if err != nil {
			return nil, nil, err
		}
		o.verifier = v
		o.verAt = time.Now()
	}
	return o.disc, o.verifier, nil
}

func (o *OIDCClient) signState(p oidcStatePayload) string {
	body, _ := json.Marshal(p)
	b64 := base64.RawURLEncoding.EncodeToString(body)
	mac := hmac.New(sha256.New, o.stateKey)
	mac.Write([]byte(b64))
	return b64 + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (o *OIDCClient) verifyState(state string) (*oidcStatePayload, error) {
	idx := strings.LastIndex(state, ".")
	if idx <= 0 {
		return nil, errors.New("state 格式无效")
	}
	b64, sigB64 := state[:idx], state[idx+1:]
	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return nil, errors.New("state 签名无效")
	}
	mac := hmac.New(sha256.New, o.stateKey)
	mac.Write([]byte(b64))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return nil, errors.New("state 签名校验失败")
	}
	body, err := base64.RawURLEncoding.DecodeString(b64)
	if err != nil {
		return nil, errors.New("state 编码无效")
	}
	var p oidcStatePayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, errors.New("state 内容无效")
	}
	if p.E < time.Now().Unix() {
		return nil, errors.New("登录状态已过期，请重新发起登录")
	}
	return &p, nil
}

func sanitizeLocalRedirect(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") || strings.ContainsAny(v, "\r\n") {
		return "/"
	}
	return v
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if p := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); p != "" {
		return strings.ToLower(p)
	}
	return "http"
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expiresAt int64) {
	if w == nil || token == "" {
		return
	}
	maxAge := int((expiresAt - time.Now().UnixMilli()) / 1000)
	if maxAge < 1 {
		maxAge = 60
	}
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: requestScheme(r) == "https", MaxAge: maxAge,
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	if w == nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookieName, Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: requestScheme(r) == "https", MaxAge: -1,
	})
}

func (o *OIDCClient) redirectURI(r *http.Request) string {
	if strings.TrimSpace(o.cfg.RedirectURL) != "" {
		return strings.TrimSpace(o.cfg.RedirectURL)
	}
	return requestScheme(r) + "://" + r.Host + "/api/auth/oidc/callback"
}

// StartLogin builds the authorization redirect URL and returns a signed state token.
func (o *OIDCClient) StartLogin(r *http.Request, postRedirect string) (string, error) {
	if o == nil || !o.cfg.Enabled {
		return "", errors.New("OIDC 登录未启用")
	}
	disc, _, err := o.ensure(true)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(disc.AuthorizationEndpoint) == "" || strings.TrimSpace(disc.TokenEndpoint) == "" {
		return "", errors.New("OIDC Discovery 缺少 authorization_endpoint/token_endpoint")
	}
	nonceBytes := make([]byte, 24)
	verBytes := make([]byte, 32)
	if _, err := rand.Read(nonceBytes); err != nil {
		return "", err
	}
	if _, err := rand.Read(verBytes); err != nil {
		return "", err
	}
	nonce := base64.RawURLEncoding.EncodeToString(nonceBytes)
	verifier := base64.RawURLEncoding.EncodeToString(verBytes)
	uri := o.redirectURI(r)
	st := o.signState(oidcStatePayload{N: nonce, V: verifier, R: sanitizeLocalRedirect(postRedirect), U: uri, E: time.Now().Add(10 * time.Minute).Unix()})
	authURL, err := url.Parse(disc.AuthorizationEndpoint)
	if err != nil {
		return "", err
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", o.cfg.ClientID)
	q.Set("redirect_uri", uri)
	q.Set("scope", strings.Join(o.cfg.Scopes, " "))
	q.Set("state", st)
	q.Set("nonce", nonce)
	q.Set("code_challenge", pkceChallenge(verifier))
	q.Set("code_challenge_method", "S256")
	authURL.RawQuery = q.Encode()
	return authURL.String(), nil
}

// OIDCLoginResult contains the mapped identity from a successful callback.
type OIDCLoginResult struct {
	Username string
	Role     string
	Org      string
	Email    string
	Redirect string
	Token    string
	Expires  int64
}

func stringListClaim(m map[string]any, key string) []string {
	if m == nil || key == "" {
		return nil
	}
	v := m[key]
	switch x := v.(type) {
	case string:
		return strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == ';' || r == ' ' })
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	}
	return nil
}

func stringInFold(list []string, v string) bool {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(v)) {
			return true
		}
	}
	return false
}

// CompleteLogin exchanges the code, validates the ID token, maps claims and issues a session.
func (o *OIDCClient) CompleteLogin(r *http.Request, auth *AuthManager, code, state string) (*OIDCLoginResult, error) {
	if o == nil || !o.cfg.Enabled {
		return nil, errors.New("OIDC 登录未启用")
	}
	if strings.TrimSpace(code) == "" || strings.TrimSpace(state) == "" {
		return nil, errors.New("缺少 code 或 state")
	}
	st, err := o.verifyState(state)
	if err != nil {
		return nil, err
	}
	disc, verifier, err := o.ensure(true)
	if err != nil {
		return nil, err
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", st.U)
	form.Set("client_id", o.cfg.ClientID)
	if o.cfg.ClientSecret != "" {
		form.Set("client_secret", o.cfg.ClientSecret)
	}
	form.Set("code_verifier", st.V)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, disc.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := o.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("OIDC Token 请求失败：%v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("OIDC Token 端点返回 HTTP %d：%s", resp.StatusCode, msg)
	}
	var tok struct {
		IDToken     string `json:"id_token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, fmt.Errorf("OIDC Token 响应无效：%v", err)
	}
	if tok.IDToken == "" {
		return nil, errors.New("OIDC Token 响应缺少 id_token")
	}
	claims, err := verifier.Verify(tok.IDToken)
	if err != nil {
		return nil, fmt.Errorf("OIDC id_token 校验失败：%v", err)
	}
	if nonce := claims.StringClaim("nonce"); nonce == "" || nonce != st.N {
		return nil, errors.New("OIDC nonce 校验失败")
	}
	username := claims.StringClaim(o.cfg.UsernameClaim)
	if username == "" {
		username = claims.StringClaim("preferred_username")
	}
	if username == "" {
		username = claims.StringClaim("email")
	}
	if username == "" {
		username = claims.Subject
	}
	if username == "" || len([]rune(username)) > 128 || strings.ContainsAny(username, "\r\n\t ") {
		return nil, errors.New("OIDC 用户身份无效")
	}
	email := claims.StringClaim(o.cfg.EmailClaim)
	if len(o.cfg.AllowedDomains) > 0 {
		domain := ""
		if at := strings.LastIndex(email, "@"); at >= 0 {
			domain = strings.ToLower(email[at+1:])
		}
		allowed := false
		for _, d := range o.cfg.AllowedDomains {
			if strings.EqualFold(strings.TrimSpace(d), domain) && domain != "" {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, errors.New("该邮箱域名不在允许登录的范围内")
		}
	}
	groups := claims.GroupsClaim(o.cfg.GroupsClaim)
	role := o.cfg.DefaultRole
	if role != RoleAdmin {
		role = RoleViewer
	}
	for _, g := range groups {
		if stringInFold(o.cfg.SuperuserGroups, g) {
			role = RoleSuperuser
			break
		}
		if stringInFold(o.cfg.AdminGroups, g) && role != RoleSuperuser {
			role = RoleAdmin
		}
		if stringInFold(o.cfg.OrgAdminGroups, g) && role == RoleViewer {
			role = RoleOrgAdmin
		}
	}
	org := claims.StringClaim(o.cfg.OrgClaim)
	if len([]rune(org)) > 100 || strings.ContainsAny(org, "\r\n\t") {
		org = ""
	}
	perms := stringListClaim(claims.Raw, "permissions")
	if auth == nil {
		return nil, errors.New("认证模块未初始化")
	}
	sess := auth.IssueExternalSession(username, role, org, perms)
	if sess == nil {
		return nil, errors.New("创建会话失败")
	}
	return &OIDCLoginResult{Username: username, Role: role, Org: org, Email: email, Redirect: st.R, Token: sess.Token, Expires: sess.ExpiresAt}, nil
}
