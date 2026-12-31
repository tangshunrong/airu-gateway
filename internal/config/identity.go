package config

import (
	"fmt"
	"net/url"
	"strings"
)

// LocalUserConfig defines an optional static local user (password is sealed at rest when encryption is enabled).
type LocalUserConfig struct {
	Username    string   `json:"username"`
	Password    string   `json:"password,omitempty"`
	Role        string   `json:"role"` // viewer | admin | superuser
	Permissions []string `json:"permissions,omitempty"`
	Org         string   `json:"org,omitempty"`
	Disabled    bool     `json:"disabled"`
}

// OIDCConfig configures native OpenID Connect authorization-code login (PKCE) with JWT validation.
type OIDCConfig struct {
	Enabled            bool     `json:"enabled"`
	Issuer             string   `json:"issuer"`
	ClientID           string   `json:"clientId"`
	ClientSecret       string   `json:"clientSecret,omitempty"`
	RedirectURL        string   `json:"redirectUrl"`
	Scopes             []string `json:"scopes"`
	UsernameClaim      string   `json:"usernameClaim"`
	EmailClaim         string   `json:"emailClaim"`
	GroupsClaim        string   `json:"groupsClaim"`
	OrgClaim           string   `json:"orgClaim"`
	AdminGroups        []string `json:"adminGroups"`
	OrgAdminGroups     []string `json:"orgAdminGroups,omitempty"`
	SuperuserGroups    []string `json:"superuserGroups"`
	DefaultRole        string   `json:"defaultRole"`
	AllowedDomains     []string `json:"allowedDomains,omitempty"`
	TimeoutMs          float64  `json:"timeoutMs"`
	TLSCAFile          string   `json:"tlsCaFile,omitempty"`
	InsecureSkipVerify bool     `json:"insecureSkipVerify"`
}

// LDAPConfig configures LDAP/Active Directory login (service bind + user search + user bind, LDAPS/StartTLS).
type LDAPConfig struct {
	Enabled            bool     `json:"enabled"`
	URL                string   `json:"url"` // ldap://host:389 or ldaps://host:636
	StartTLS           bool     `json:"startTls"`
	BindDN             string   `json:"bindDn"`
	BindPassword       string   `json:"bindPassword,omitempty"`
	BaseDN             string   `json:"baseDn"`
	UserFilter         string   `json:"userFilter"`
	GroupAttribute     string   `json:"groupAttribute"`
	OrgAttribute       string   `json:"orgAttribute,omitempty"`
	AdminGroups        []string `json:"adminGroups"`
	OrgAdminGroups     []string `json:"orgAdminGroups,omitempty"`
	SuperuserGroups    []string `json:"superuserGroups"`
	DefaultRole        string   `json:"defaultRole"`
	TimeoutMs          float64  `json:"timeoutMs"`
	TLSCAFile          string   `json:"tlsCaFile,omitempty"`
	InsecureSkipVerify bool     `json:"insecureSkipVerify"`
}

// JWTAuthConfig enables stateless JWT/OIDC bearer authentication for inference endpoints (/v1/*).
type JWTAuthConfig struct {
	Enabled            bool     `json:"enabled"`
	Issuer             string   `json:"issuer"`
	Audience           string   `json:"audience"`
	JWKSURL            string   `json:"jwksUrl"`
	HMACSecret         string   `json:"hmacSecret,omitempty"`
	Algorithms         []string `json:"algorithms,omitempty"`
	UserClaim          string   `json:"userClaim"`
	GroupsClaim        string   `json:"groupsClaim"`
	AllowedGroups      []string `json:"allowedGroups,omitempty"`
	ModelsClaim        string   `json:"modelsClaim"`
	AllowedModels      []string `json:"allowedModels,omitempty"`
	TeamClaim          string   `json:"teamClaim"`
	DefaultTeam        string   `json:"defaultTeam"`
	OrgClaim           string   `json:"orgClaim"`
	JWKSRefreshSec     float64  `json:"jwksRefreshSec"`
	TimeoutMs          float64  `json:"timeoutMs"`
	TLSCAFile          string   `json:"tlsCaFile,omitempty"`
	InsecureSkipVerify bool     `json:"insecureSkipVerify"`
}

func DefaultOIDC() OIDCConfig {
	return OIDCConfig{
		Enabled: false, Scopes: []string{"openid", "profile", "email"}, UsernameClaim: "preferred_username",
		EmailClaim: "email", GroupsClaim: "groups", OrgClaim: "org", DefaultRole: "viewer", TimeoutMs: 5000,
	}
}

func DefaultLDAP() LDAPConfig {
	return LDAPConfig{
		Enabled: false, UserFilter: "(uid={username})", GroupAttribute: "memberOf", DefaultRole: "viewer", TimeoutMs: 4000,
	}
}

func DefaultJWTAuth() JWTAuthConfig {
	return JWTAuthConfig{
		Enabled: false, UserClaim: "sub", GroupsClaim: "groups", ModelsClaim: "models", TeamClaim: "team", OrgClaim: "org",
		JWKSRefreshSec: 300, TimeoutMs: 5000,
	}
}

func normalizeStringSliceRaw(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s := strings.TrimSpace(toStr(item))
		if s != "" && !contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func normalizeOIDC(raw any) OIDCConfig {
	d := DefaultOIDC()
	src, _ := isMap(raw)
	if src == nil {
		return d
	}
	out := OIDCConfig{
		Enabled: d.Enabled, Issuer: strings.TrimSpace(toStr(src["issuer"])), ClientID: strings.TrimSpace(toStr(src["clientId"])),
		ClientSecret: toStr(src["clientSecret"]), RedirectURL: strings.TrimSpace(toStr(src["redirectUrl"])),
		Scopes: normalizeStringSliceRaw(src["scopes"]), UsernameClaim: strings.TrimSpace(toStr(src["usernameClaim"])),
		EmailClaim: strings.TrimSpace(toStr(src["emailClaim"])), GroupsClaim: strings.TrimSpace(toStr(src["groupsClaim"])),
		OrgClaim: strings.TrimSpace(toStr(src["orgClaim"])), AdminGroups: normalizeStringSliceRaw(src["adminGroups"]),
		OrgAdminGroups:  normalizeStringSliceRaw(src["orgAdminGroups"]),
		SuperuserGroups: normalizeStringSliceRaw(src["superuserGroups"]), DefaultRole: strings.ToLower(strings.TrimSpace(toStr(src["defaultRole"]))),
		AllowedDomains: normalizeStringSliceRaw(src["allowedDomains"]), TimeoutMs: numOr(src["timeoutMs"], d.TimeoutMs),
		TLSCAFile: strings.TrimSpace(toStr(src["tlsCaFile"])),
	}
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if v, ok := src["insecureSkipVerify"].(bool); ok {
		out.InsecureSkipVerify = v
	}
	if len(out.Scopes) == 0 {
		out.Scopes = d.Scopes
	}
	if out.UsernameClaim == "" {
		out.UsernameClaim = d.UsernameClaim
	}
	if out.EmailClaim == "" {
		out.EmailClaim = d.EmailClaim
	}
	if out.GroupsClaim == "" {
		out.GroupsClaim = d.GroupsClaim
	}
	if out.OrgClaim == "" {
		out.OrgClaim = d.OrgClaim
	}
	if out.DefaultRole == "" {
		out.DefaultRole = d.DefaultRole
	}
	if out.TimeoutMs <= 0 {
		out.TimeoutMs = d.TimeoutMs
	}
	out.Issuer = strings.TrimRight(out.Issuer, "/")
	return out
}

func normalizeLDAP(raw any) LDAPConfig {
	d := DefaultLDAP()
	src, _ := isMap(raw)
	if src == nil {
		return d
	}
	out := LDAPConfig{
		URL: strings.TrimSpace(toStr(src["url"])), StartTLS: false, BindDN: strings.TrimSpace(toStr(src["bindDn"])),
		BindPassword: toStr(src["bindPassword"]), BaseDN: strings.TrimSpace(toStr(src["baseDn"])),
		UserFilter: strings.TrimSpace(toStr(src["userFilter"])), GroupAttribute: strings.TrimSpace(toStr(src["groupAttribute"])),
		OrgAttribute: strings.TrimSpace(toStr(src["orgAttribute"])),
		AdminGroups:  normalizeStringSliceRaw(src["adminGroups"]), OrgAdminGroups: normalizeStringSliceRaw(src["orgAdminGroups"]),
		SuperuserGroups: normalizeStringSliceRaw(src["superuserGroups"]),
		DefaultRole:     strings.ToLower(strings.TrimSpace(toStr(src["defaultRole"]))), TimeoutMs: numOr(src["timeoutMs"], d.TimeoutMs),
		TLSCAFile: strings.TrimSpace(toStr(src["tlsCaFile"])),
	}
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if v, ok := src["startTls"].(bool); ok {
		out.StartTLS = v
	}
	if v, ok := src["insecureSkipVerify"].(bool); ok {
		out.InsecureSkipVerify = v
	}
	if out.UserFilter == "" {
		out.UserFilter = d.UserFilter
	}
	if out.GroupAttribute == "" {
		out.GroupAttribute = d.GroupAttribute
	}
	if out.DefaultRole == "" {
		out.DefaultRole = d.DefaultRole
	}
	if out.TimeoutMs <= 0 {
		out.TimeoutMs = d.TimeoutMs
	}
	return out
}

func normalizeJWTAuth(raw any) JWTAuthConfig {
	d := DefaultJWTAuth()
	src, _ := isMap(raw)
	if src == nil {
		return d
	}
	out := JWTAuthConfig{
		Issuer: strings.TrimSpace(toStr(src["issuer"])), Audience: strings.TrimSpace(toStr(src["audience"])),
		JWKSURL: strings.TrimSpace(toStr(src["jwksUrl"])), HMACSecret: toStr(src["hmacSecret"]),
		Algorithms: normalizeStringSliceRaw(src["algorithms"]), UserClaim: strings.TrimSpace(toStr(src["userClaim"])),
		GroupsClaim: strings.TrimSpace(toStr(src["groupsClaim"])), AllowedGroups: normalizeStringSliceRaw(src["allowedGroups"]),
		ModelsClaim: strings.TrimSpace(toStr(src["modelsClaim"])), AllowedModels: normalizeStringSliceRaw(src["allowedModels"]),
		TeamClaim: strings.TrimSpace(toStr(src["teamClaim"])), DefaultTeam: strings.TrimSpace(toStr(src["defaultTeam"])),
		OrgClaim: strings.TrimSpace(toStr(src["orgClaim"])), JWKSRefreshSec: numOr(src["jwksRefreshSec"], d.JWKSRefreshSec),
		TimeoutMs: numOr(src["timeoutMs"], d.TimeoutMs),
		TLSCAFile: strings.TrimSpace(toStr(src["tlsCaFile"])),
	}
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if v, ok := src["insecureSkipVerify"].(bool); ok {
		out.InsecureSkipVerify = v
	}
	if out.UserClaim == "" {
		out.UserClaim = d.UserClaim
	}
	if out.GroupsClaim == "" {
		out.GroupsClaim = d.GroupsClaim
	}
	if out.ModelsClaim == "" {
		out.ModelsClaim = d.ModelsClaim
	}
	if out.TeamClaim == "" {
		out.TeamClaim = d.TeamClaim
	}
	if out.OrgClaim == "" {
		out.OrgClaim = d.OrgClaim
	}
	if out.TimeoutMs <= 0 {
		out.TimeoutMs = d.TimeoutMs
	}
	if out.JWKSRefreshSec <= 0 {
		out.JWKSRefreshSec = d.JWKSRefreshSec
	}
	out.Issuer = strings.TrimRight(out.Issuer, "/")
	return out
}

func validateHTTPURL(field, raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Sprintf("%s 必须是有效的 http(s) URL", field)
	}
	return ""
}

func validateIdentityConfigs(cfg *Config) []string {
	var errs []string
	o := cfg.OIDC
	if o.Enabled {
		if o.Issuer == "" {
			errs = append(errs, "oidc.enabled=true 时必须配置 oidc.issuer")
		} else if msg := validateHTTPURL("oidc.issuer", o.Issuer); msg != "" {
			errs = append(errs, msg)
		}
		if o.ClientID == "" {
			errs = append(errs, "oidc.enabled=true 时必须配置 oidc.clientId")
		}
		if o.RedirectURL != "" {
			if msg := validateHTTPURL("oidc.redirectUrl", o.RedirectURL); msg != "" {
				errs = append(errs, msg)
			}
		}
		if o.DefaultRole != "viewer" && o.DefaultRole != "admin" {
			errs = append(errs, "oidc.defaultRole 只能是 viewer 或 admin")
		}
		if o.TimeoutMs < 500 || o.TimeoutMs > 60000 {
			errs = append(errs, "oidc.timeoutMs 应在 500-60000 毫秒之间")
		}
	}
	l := cfg.LDAP
	if l.Enabled {
		if l.URL == "" {
			errs = append(errs, "ldap.enabled=true 时必须配置 ldap.url")
		} else {
			u, err := url.Parse(l.URL)
			if err != nil || (u.Scheme != "ldap" && u.Scheme != "ldaps") || u.Host == "" {
				errs = append(errs, "ldap.url 必须是 ldap:// 或 ldaps:// 地址")
			}
		}
		if l.BaseDN == "" {
			errs = append(errs, "ldap.enabled=true 时必须配置 ldap.baseDn")
		}
		if !strings.Contains(l.UserFilter, "{username}") {
			errs = append(errs, "ldap.userFilter 必须包含 {username} 占位符（如 (uid={username})）")
		}
		if l.DefaultRole != "viewer" && l.DefaultRole != "admin" {
			errs = append(errs, "ldap.defaultRole 只能是 viewer 或 admin")
		}
		if l.TimeoutMs < 500 || l.TimeoutMs > 60000 {
			errs = append(errs, "ldap.timeoutMs 应在 500-60000 毫秒之间")
		}
	}
	j := cfg.JWTAuth
	if j.Enabled {
		if j.JWKSURL == "" && j.HMACSecret == "" {
			errs = append(errs, "jwtAuth.enabled=true 时必须配置 jwtAuth.jwksUrl 或 jwtAuth.hmacSecret")
		}
		if j.JWKSURL != "" {
			if msg := validateHTTPURL("jwtAuth.jwksUrl", j.JWKSURL); msg != "" {
				errs = append(errs, msg)
			}
		}
		if j.Issuer != "" {
			if msg := validateHTTPURL("jwtAuth.issuer", j.Issuer); msg != "" {
				errs = append(errs, msg)
			}
		}
		if j.TimeoutMs < 500 || j.TimeoutMs > 60000 {
			errs = append(errs, "jwtAuth.timeoutMs 应在 500-60000 毫秒之间")
		}
	}
	if cfg.Auth != nil {
		seen := map[string]bool{}
		for _, u := range cfg.Auth.Users {
			if u.Username == "" || len([]rune(u.Username)) > 64 || strings.ContainsAny(u.Username, "\r\n\t ") {
				errs = append(errs, "auth.users 中存在无效用户名")
				continue
			}
			if seen[u.Username] {
				errs = append(errs, "auth.users 用户名重复："+u.Username)
			}
			seen[u.Username] = true
			if u.Role != "viewer" && u.Role != "admin" && u.Role != "org_admin" && u.Role != "superuser" {
				errs = append(errs, fmt.Sprintf("auth.users[%s] 角色无效（可选 viewer/admin/org_admin/superuser）", u.Username))
			}
			if u.Password != "" {
				if ok, _, msg := CheckPasswordStrength(u.Password); !ok {
					errs = append(errs, fmt.Sprintf("auth.users[%s] 密码%s", u.Username, msg))
				}
			}
		}
	}
	return errs
}
