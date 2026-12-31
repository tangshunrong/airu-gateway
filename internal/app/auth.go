package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/secretbox"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

const (
	DefaultAdminUser         = "admin"
	DefaultAdminPassword     = "Admin@123456"
	DefaultSuperUser         = "superadmin"
	DefaultSuperPassword     = "SuperAdmin@123456"
	DefaultSessionTTLMs      = int64(24 * 60 * 60 * 1000)
	PasswordMinLen           = config.PasswordMinLen
	PasswordMaxLen           = config.PasswordMaxLen
	PasswordPBKDF2Iterations = 600000
	PasswordStateVersion     = 1
	AuthStateFile            = "auth-state.json"
	RoleViewer               = "viewer"
	RoleAdmin                = "admin"
	RoleSuperuser            = "superuser"
)

// 这些顶层配置仅超级用户可读取/修改（管理员与服务端均强制保护）
var superuserOnlyConfigKeys = []string{"vip", "lowPriorityIps", "ipBlock", "rateLimit", "mfaPolicy"}

type authAccount struct {
	username    string
	password    string // 仅初始/环境变量密码，修改后清空并只保留哈希
	role        string
	salt        string
	hash        string
	iterations  int64
	isDefault   bool
	updatedAt   int64
	builtin     bool
	local       bool // local custom user (persisted in auth-state.json localUsers or config auth.users)
	fromConfig  bool // static local user from config.json auth.users (re-applied on config reload)
	external    bool // OIDC/LDAP identity session (not persisted)
	disabled    bool
	permissions []string
	org         string
	mfaEnabled  bool
	mfaSecret   string
	mfaRecovery []string // SHA-256 hashes of one-time recovery codes
	mfaLastStep int64
}

type sessionRecord struct {
	username          string
	role              string
	permissions       []string
	org               string
	via               string
	createdAt         int64
	expiresAt         int64
	jti               string
	signed            bool
	ip                string
	userAgent         string
	mfaEnrollRequired bool
}

type authStoredUser struct {
	Username    string   `json:"username"`
	Salt        string   `json:"salt"`
	Iterations  int64    `json:"iterations"`
	Hash        string   `json:"hash"`
	UpdatedAt   int64    `json:"updatedAt"`
	Role        string   `json:"role,omitempty"`
	Disabled    bool     `json:"disabled,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	Org         string   `json:"org,omitempty"`
	MFAEnabled  bool     `json:"mfaEnabled,omitempty"`
	MFASecret   string   `json:"mfaSecret,omitempty"`
	MFARecovery []string `json:"mfaRecovery,omitempty"`
}

type authStoredInvite struct {
	ID          string   `json:"id"`
	TokenHash   string   `json:"tokenHash"`
	Role        string   `json:"role"`
	Org         string   `json:"org,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	CreatedBy   string   `json:"createdBy,omitempty"`
	CreatedAt   int64    `json:"createdAt"`
	ExpiresAt   int64    `json:"expiresAt"`
}

type authInvite struct {
	ID          string
	TokenHash   string
	Role        string
	Org         string
	Permissions []string
	CreatedBy   string
	CreatedAt   int64
	ExpiresAt   int64
}

type authStateFile struct {
	Version    int                         `json:"version"`
	Users      map[string]authStoredUser   `json:"users"`
	LocalUsers map[string]authStoredUser   `json:"localUsers,omitempty"`
	Invites    map[string]authStoredInvite `json:"invites,omitempty"`
}

// AuthManager 用户登录与三级权限：viewer（公开只读）/ admin（基础配置）/ superuser（VIP 等高级策略）。
// 兼容旧 --admin-token：匹配的令牌按 superuser 处理。
// 修改后的密码使用 PBKDF2-HMAC-SHA256 加盐保存到 <dataDir>/auth-state.json。
type AuthManager struct {
	mu            sync.RWMutex
	disabled      bool
	adminToken    string
	adminUser     string
	adminPassword string
	superUser     string
	superPassword string
	// 命令行/环境变量显式指定的凭据：优先于 config.json 的 auth 与内置默认值
	explicitAdminUser     string
	explicitAdminPassword string
	explicitSuperUser     string
	explicitSuperPassword string
	sessionTTLMs          int64
	statePath             string
	accounts              []authAccount
	sessions              map[string]*sessionRecord
	shared                *DistributedStore
	ssoCfg                config.SSOConfig
	// When clusterSecret is configured, login issues stateless HMAC-signed session tokens that
	// any replica sharing the same secret accepts (no shared session store required).
	clusterSecret []byte
	revokedJTI    map[string]int64
	mfaPending    map[string]string
	invites       map[string]*authInvite
	mfaIssuer     string
	mfaPolicy     config.MFAPolicyConfig
}

const signedTokenPrefix = "airu1."

type signedSessionPayload struct {
	U   string   `json:"u"`
	R   string   `json:"r"`
	Exp int64    `json:"exp"`
	JTI string   `json:"jti"`
	FP  string   `json:"fp"`
	P   []string `json:"p,omitempty"`
	O   string   `json:"o,omitempty"`
	Ext bool     `json:"x,omitempty"`
	MF  bool     `json:"mf,omitempty"`
}

func accountFingerprint(acc *authAccount) string {
	if acc == nil {
		return ""
	}
	var raw string
	if acc.hash != "" && acc.salt != "" {
		raw = "h:" + acc.hash + ":" + acc.salt
	} else {
		raw = "p:" + acc.password
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:8])
}

func signSessionToken(secret []byte, payload signedSessionPayload) string {
	body, _ := json.Marshal(payload)
	bodyB64 := base64.RawURLEncoding.EncodeToString(body)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(bodyB64))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signedTokenPrefix + bodyB64 + "." + sig
}

func parseSignedSessionToken(secret []byte, token string) (*signedSessionPayload, bool) {
	if len(secret) == 0 || !strings.HasPrefix(token, signedTokenPrefix) {
		return nil, false
	}
	rest := strings.TrimPrefix(token, signedTokenPrefix)
	idx := strings.LastIndex(rest, ".")
	if idx <= 0 {
		return nil, false
	}
	bodyB64, sigB64 := rest[:idx], rest[idx+1:]
	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return nil, false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(bodyB64))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return nil, false
	}
	body, err := base64.RawURLEncoding.DecodeString(bodyB64)
	if err != nil {
		return nil, false
	}
	var p signedSessionPayload
	if err := json.Unmarshal(body, &p); err != nil || p.R == "" || p.U == "" || p.Exp <= 0 || p.JTI == "" {
		return nil, false
	}
	return &p, true
}

type AuthIdentity struct {
	Role                  string
	Username              string
	Authenticated         bool
	Via                   string
	Token                 string
	Permissions           []string
	Org                   string
	MFAEnrollmentRequired bool
}

func resolveAuthExplicit(cli, envName string) string {
	if strings.TrimSpace(cli) != "" {
		return cli
	}
	return os.Getenv(envName)
}

func NewAuthManager(opts Options) *AuthManager {
	explicitAdminUser := strings.TrimSpace(resolveAuthExplicit(opts.AdminUser, "AIRU_ADMIN_USER"))
	explicitAdminPassword := resolveAuthExplicit(opts.AdminPassword, "AIRU_ADMIN_PASSWORD")
	explicitSuperUser := strings.TrimSpace(resolveAuthExplicit(opts.SuperUser, "AIRU_SUPER_USER"))
	explicitSuperPassword := resolveAuthExplicit(opts.SuperPassword, "AIRU_SUPER_PASSWORD")
	adminUser := explicitAdminUser
	if adminUser == "" {
		adminUser = DefaultAdminUser
	}
	adminPassword := explicitAdminPassword
	if adminPassword == "" {
		adminPassword = DefaultAdminPassword
	}
	superUser := explicitSuperUser
	if superUser == "" {
		superUser = DefaultSuperUser
	}
	superPassword := explicitSuperPassword
	if superPassword == "" {
		superPassword = DefaultSuperPassword
	}
	ttl := DefaultSessionTTLMs
	if opts.SessionTTLMs > 0 {
		ttl = opts.SessionTTLMs
	} else if v := os.Getenv("AIRU_SESSION_TTL_MS"); v != "" {
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
			ttl = n
		}
	}
	if ttl < 60000 {
		ttl = 60000
	}
	if ttl > 30*24*60*60*1000 {
		ttl = 30 * 24 * 60 * 60 * 1000
	}
	statePath := ""
	if strings.TrimSpace(opts.DataDir) != "" {
		statePath = filepath.Join(opts.DataDir, AuthStateFile)
	}
	am := &AuthManager{
		disabled:              opts.AuthDisabled,
		adminToken:            opts.AdminToken,
		adminUser:             adminUser,
		adminPassword:         adminPassword,
		superUser:             superUser,
		superPassword:         superPassword,
		explicitAdminUser:     explicitAdminUser,
		explicitAdminPassword: explicitAdminPassword,
		explicitSuperUser:     explicitSuperUser,
		explicitSuperPassword: explicitSuperPassword,
		sessionTTLMs:          ttl,
		statePath:             statePath,
		accounts: []authAccount{
			{username: adminUser, password: adminPassword, role: RoleAdmin, isDefault: adminPassword == DefaultAdminPassword, builtin: true},
			{username: superUser, password: superPassword, role: RoleSuperuser, isDefault: superPassword == DefaultSuperPassword, builtin: true},
		},
		sessions:      map[string]*sessionRecord{},
		invites:       map[string]*authInvite{},
		clusterSecret: []byte(opts.ClusterSecret),
		revokedJTI:    map[string]int64{},
		mfaPending:    map[string]string{},
		mfaIssuer:     "Airu",
		mfaPolicy:     config.DefaultMFAPolicy(),
	}
	if len(am.clusterSecret) == 0 {
		if v := os.Getenv("AIRU_CLUSTER_SECRET"); v != "" {
			am.clusterSecret = []byte(v)
		}
	}
	if statePath != "" {
		am.loadState()
	}
	return am
}

func validStoredHash(u authStoredUser) bool {
	saltBytes, err1 := hex.DecodeString(u.Salt)
	hashBytes, err2 := hex.DecodeString(u.Hash)
	return err1 == nil && err2 == nil && len(saltBytes) >= 8 && len(hashBytes) >= 16 && u.Iterations >= 1000
}

func decodeStoredMFA(u authStoredUser) (bool, string, []string) {
	enabled := u.MFAEnabled
	secret := u.MFASecret
	if secret != "" {
		if plain, err := secretbox.OpenString(secret); err == nil {
			secret = plain
		} else {
			secret = "" // fail closed: enabled but unreadable secret cannot verify
		}
	}
	return enabled, secret, append([]string(nil), u.MFARecovery...)
}

func (a *AuthManager) applyStateLocked(st authStateFile) {
	if st.Users != nil {
		for i := range a.accounts {
			acc := &a.accounts[i]
			if !acc.builtin {
				continue
			}
			u, ok := st.Users[acc.role]
			if !ok {
				continue
			}
			if validStoredHash(u) {
				acc.salt = u.Salt
				acc.hash = u.Hash
				acc.iterations = u.Iterations
				acc.password = ""
				acc.isDefault = false
				acc.updatedAt = u.UpdatedAt
				if strings.TrimSpace(u.Username) != "" {
					acc.username = strings.TrimSpace(u.Username)
				}
			}
			if en, secret, rec := decodeStoredMFA(u); en || len(rec) > 0 {
				acc.mfaEnabled = en
				acc.mfaSecret = secret
				acc.mfaRecovery = rec
			}
		}
	}
	var builtins []authAccount
	var configLocals []authAccount
	for _, acc := range a.accounts {
		if acc.builtin {
			builtins = append(builtins, acc)
		} else if acc.fromConfig {
			configLocals = append(configLocals, acc)
		}
	}
	a.accounts = builtins
	seen := map[string]bool{}
	for _, acc := range builtins {
		seen[acc.username] = true
	}
	for key, u := range st.LocalUsers {
		if !validStoredHash(u) {
			continue
		}
		uname := strings.TrimSpace(u.Username)
		if uname == "" {
			uname = strings.TrimSpace(key)
		}
		if uname == "" || seen[uname] {
			continue
		}
		role := normalizeLocalRole(u.Role)
		acc := authAccount{
			username: uname, role: role, salt: u.Salt, iterations: u.Iterations, hash: u.Hash,
			updatedAt: u.UpdatedAt, local: true, disabled: u.Disabled,
			permissions: normalizePermissionList(u.Permissions), org: strings.TrimSpace(u.Org),
		}
		if en, secret, rec := decodeStoredMFA(u); en || len(rec) > 0 {
			acc.mfaEnabled = en
			acc.mfaSecret = secret
			acc.mfaRecovery = rec
		}
		seen[uname] = true
		a.accounts = append(a.accounts, acc)
	}
	for _, acc := range configLocals {
		if seen[acc.username] {
			continue
		}
		seen[acc.username] = true
		a.accounts = append(a.accounts, acc)
	}
	inv := map[string]*authInvite{}
	for id, iv := range st.Invites {
		if iv.ID == "" {
			iv.ID = id
		}
		if iv.ID == "" || iv.TokenHash == "" || iv.Role == "" || iv.ExpiresAt <= 0 {
			continue
		}
		inv[iv.ID] = &authInvite{
			ID: iv.ID, TokenHash: iv.TokenHash, Role: normalizeLocalRole(iv.Role), Org: strings.TrimSpace(iv.Org),
			Permissions: normalizePermissionList(iv.Permissions), CreatedBy: iv.CreatedBy, CreatedAt: iv.CreatedAt, ExpiresAt: iv.ExpiresAt,
		}
	}
	a.invites = inv
}

func (a *AuthManager) loadState() {
	if a == nil || a.statePath == "" {
		return
	}
	data, err := os.ReadFile(a.statePath)
	if err != nil {
		return
	}
	var st authStateFile
	if err := json.Unmarshal(data, &st); err != nil || st.Users == nil {
		return
	}
	a.applyStateLocked(st)
}

// ExportStateJSON returns the hashed auth-state file contents (empty if no password changes exist).
func (a *AuthManager) ExportStateJSON() []byte {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.statePath != "" {
		if b, err := os.ReadFile(a.statePath); err == nil {
			return b
		}
	}
	st, err := a.buildStateLocked()
	if err != nil {
		return nil
	}
	if len(st.Users) == 0 && len(st.LocalUsers) == 0 {
		return nil
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	return b
}

// ReplaceState applies replicated auth-state JSON atomically and reloads accounts.
func (a *AuthManager) ReplaceState(data []byte) error {
	if a == nil {
		return nil
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	var st authStateFile
	if err := json.Unmarshal(data, &st); err != nil || (st.Users == nil && st.LocalUsers == nil) {
		return fmt.Errorf("无效的 auth-state 数据")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.statePath != "" {
		tmp := a.statePath + ".tmp-cluster"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			return err
		}
		_ = os.Chmod(tmp, 0o600)
		if err := os.Rename(tmp, a.statePath); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		_ = os.Chmod(a.statePath, 0o600)
	}
	a.applyStateLocked(st)
	for key, s := range a.sessions {
		if s != nil && s.expiresAt <= time.Now().UnixMilli() {
			delete(a.sessions, key)
		}
	}
	return nil
}

// RevokeJTI revokes a signed session token id until its expiry (used by logout / cluster sync).
func (a *AuthManager) RevokeJTI(jti string, exp int64) {
	if a == nil || jti == "" {
		return
	}
	a.mu.Lock()
	if a.revokedJTI == nil {
		a.revokedJTI = map[string]int64{}
	}
	a.revokedJTI[jti] = exp
	if len(a.revokedJTI) > 5000 {
		now := time.Now().UnixMilli()
		for k, e := range a.revokedJTI {
			if e <= now {
				delete(a.revokedJTI, k)
			}
		}
	}
	a.mu.Unlock()
}

// RevokeSignedToken parses and revokes a signed session token; returns its jti/exp for cluster broadcast.
func (a *AuthManager) RevokeSignedToken(token string) (string, int64, bool) {
	if a == nil || len(a.clusterSecret) == 0 {
		return "", 0, false
	}
	p, ok := parseSignedSessionToken(a.clusterSecret, token)
	if !ok {
		return "", 0, false
	}
	a.RevokeJTI(p.JTI, p.Exp)
	return p.JTI, p.Exp, true
}

// ApplyConfigAuth 应用 config.json 中可选的 auth 默认账号密码。
// 优先级：命令行/环境变量 > config.json 的 auth > 内置默认密码；任何已在 auth-state.json
// 中保存过哈希（页面改过密码）的账号不受 config.json 影响。
func (a *AuthManager) ApplyConfigAuth(auth *config.AuthConfig) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var cfgAdminUser, cfgAdminPassword, cfgSuperUser, cfgSuperPassword string
	if auth != nil {
		cfgAdminUser = strings.TrimSpace(auth.AdminUser)
		cfgAdminPassword = auth.AdminPassword
		cfgSuperUser = strings.TrimSpace(auth.SuperUser)
		cfgSuperPassword = auth.SuperPassword
	}
	apply := func(role, explicitUser, explicitPw, cfgUser, cfgPw, defUser, defPw string, isAdmin bool) {
		var acc *authAccount
		for i := range a.accounts {
			if a.accounts[i].role == role {
				acc = &a.accounts[i]
				break
			}
		}
		if acc == nil || acc.hash != "" {
			return
		}
		if explicitUser == "" {
			u := defUser
			if cfgUser != "" {
				u = cfgUser
			}
			acc.username = u
			if isAdmin {
				a.adminUser = u
			} else {
				a.superUser = u
			}
		}
		if explicitPw == "" {
			pw := defPw
			if cfgPw != "" {
				pw = cfgPw
			}
			acc.password = pw
			acc.isDefault = pw == defPw
			if isAdmin {
				a.adminPassword = pw
			} else {
				a.superPassword = pw
			}
		}
	}
	apply(RoleAdmin, a.explicitAdminUser, a.explicitAdminPassword, cfgAdminUser, cfgAdminPassword, DefaultAdminUser, DefaultAdminPassword, true)
	apply(RoleSuperuser, a.explicitSuperUser, a.explicitSuperPassword, cfgSuperUser, cfgSuperPassword, DefaultSuperUser, DefaultSuperPassword, false)
	// Static local users from config auth.users: state-managed users with the same username take precedence.
	have := map[string]bool{}
	kept := make([]authAccount, 0, len(a.accounts)+4)
	for _, acc := range a.accounts {
		if acc.fromConfig {
			continue // drop previous config-defined users; re-add below if still configured
		}
		kept = append(kept, acc)
		have[acc.username] = true
	}
	a.accounts = kept
	if auth != nil {
		for _, u := range auth.Users {
			uname := strings.TrimSpace(u.Username)
			if uname == "" || have[uname] {
				continue
			}
			saltBytes := make([]byte, 16)
			if _, err := rand.Read(saltBytes); err != nil {
				continue
			}
			salt := hex.EncodeToString(saltBytes)
			iters := int64(PasswordPBKDF2Iterations)
			acc := authAccount{
				username: uname, role: normalizeLocalRole(u.Role), salt: salt, iterations: iters,
				hash: pbkdf2HashHex(u.Password, salt, iters), updatedAt: time.Now().UnixMilli(),
				local: true, fromConfig: true, disabled: u.Disabled,
				permissions: normalizePermissionList(u.Permissions), org: strings.TrimSpace(u.Org),
			}
			a.accounts = append(a.accounts, acc)
			have[uname] = true
		}
	}
}

func (a *AuthManager) buildStateLocked() (authStateFile, error) {
	st := authStateFile{Version: PasswordStateVersion, Users: map[string]authStoredUser{}, LocalUsers: map[string]authStoredUser{}}
	for i := range a.accounts {
		acc := &a.accounts[i]
		if acc.external {
			continue
		}
		sealedSecret := ""
		if acc.mfaSecret != "" {
			sv, err := secretbox.SealString(acc.mfaSecret)
			if err != nil {
				return st, fmt.Errorf("加密 MFA 密钥失败：%v", err)
			}
			sealedSecret = sv
		}
		rec := append([]string(nil), acc.mfaRecovery...)
		if acc.builtin {
			if !validStoredHash(authStoredUser{Salt: acc.salt, Hash: acc.hash, Iterations: acc.iterations}) && !acc.mfaEnabled {
				continue
			}
			st.Users[acc.role] = authStoredUser{
				Username: acc.username, Salt: acc.salt, Iterations: acc.iterations, Hash: acc.hash, UpdatedAt: acc.updatedAt,
				MFAEnabled: acc.mfaEnabled, MFASecret: sealedSecret, MFARecovery: rec,
			}
			continue
		}
		if !validStoredHash(authStoredUser{Salt: acc.salt, Hash: acc.hash, Iterations: acc.iterations}) {
			continue
		}
		st.LocalUsers[acc.username] = authStoredUser{
			Username: acc.username, Salt: acc.salt, Iterations: acc.iterations, Hash: acc.hash, UpdatedAt: acc.updatedAt,
			Role: acc.role, Disabled: acc.disabled, Permissions: append([]string(nil), acc.permissions...), Org: acc.org,
			MFAEnabled: acc.mfaEnabled, MFASecret: sealedSecret, MFARecovery: rec,
		}
	}
	if len(st.LocalUsers) == 0 {
		st.LocalUsers = nil
	}
	if len(a.invites) > 0 {
		st.Invites = map[string]authStoredInvite{}
		for id, iv := range a.invites {
			if iv == nil {
				continue
			}
			st.Invites[id] = authStoredInvite{
				ID: iv.ID, TokenHash: iv.TokenHash, Role: iv.Role, Org: iv.Org,
				Permissions: append([]string(nil), iv.Permissions...), CreatedBy: iv.CreatedBy, CreatedAt: iv.CreatedAt, ExpiresAt: iv.ExpiresAt,
			}
		}
	}
	return st, nil
}

func (a *AuthManager) saveState() error {
	if a == nil || a.statePath == "" {
		return nil
	}
	st, err := a.buildStateLocked()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(a.statePath), 0o750); err != nil {
		return err
	}
	tmp := a.statePath + ".tmp-" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, a.statePath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(a.statePath, 0o600)
	return nil
}

func hashAuthToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func randomHexBytesLocal(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return hex.EncodeToString([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))
	}
	return hex.EncodeToString(b)
}

func randomSessionToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// pbkdf2SHA256 实现 RFC 8018 PBKDF2-HMAC-SHA256。
func pbkdf2SHA256(password, salt []byte, iterations, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hashLen := prf.Size()
	numBlocks := (keyLen + hashLen - 1) / hashLen
	out := make([]byte, 0, numBlocks*hashLen)
	buf := make([]byte, 4)
	for block := 1; block <= numBlocks; block++ {
		prf.Reset()
		prf.Write(salt)
		binary.BigEndian.PutUint32(buf, uint32(block))
		prf.Write(buf)
		u := prf.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for n := 1; n < iterations; n++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(nil)
			for i := range t {
				t[i] ^= u[i]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

func pbkdf2HashHex(password, saltHex string, iterations int64) string {
	salt, _ := hex.DecodeString(saltHex)
	iters := iterations
	if iters < 1000 {
		iters = PasswordPBKDF2Iterations
	}
	return hex.EncodeToString(pbkdf2SHA256([]byte(password), salt, int(iters), 32))
}

func safeEqualHex(a, b string) bool {
	ba, err1 := hex.DecodeString(a)
	bb, err2 := hex.DecodeString(b)
	if err1 != nil || err2 != nil || len(ba) == 0 || len(ba) != len(bb) {
		return false
	}
	return subtle.ConstantTimeCompare(ba, bb) == 1
}

// CheckPasswordStrength 密码强度检测：长度 8-128，必须同时包含大写字母、小写字母、数字、特殊字符四个要素，禁止空白/控制字符。
func CheckPasswordStrength(password string) (bool, []string, string) {
	return config.CheckPasswordStrength(password)
}

func extractAuthToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if m := regexp.MustCompile(`(?i)^Bearer\s+(.+)$`).FindStringSubmatch(auth); m != nil {
		return strings.TrimSpace(m[1])
	}
	if t := strings.TrimSpace(r.Header.Get("X-Admin-Token")); t != "" {
		return t
	}
	if c, err := r.Cookie(SessionCookieName); err == nil {
		if t := strings.TrimSpace(c.Value); t != "" {
			return t
		}
	}
	if r.URL != nil {
		return strings.TrimSpace(r.URL.Query().Get("token"))
	}
	return ""
}

// ApplySSOConfig updates trusted reverse-proxy header SSO settings (hot-applicable).
func (a *AuthManager) ApplySSOConfig(cfg config.SSOConfig) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.ssoCfg = cfg
	a.mu.Unlock()
}

func ssoIPAllowed(peerIP string, rules []string) bool {
	ip := net.ParseIP(strings.TrimSpace(peerIP))
	if ip == nil {
		return false
	}
	for _, rule := range rules {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			continue
		}
		if _, cidr, err := net.ParseCIDR(rule); err == nil {
			if cidr.Contains(ip) {
				return true
			}
			continue
		}
		if r := net.ParseIP(rule); r != nil && r.Equal(ip) {
			return true
		}
	}
	return false
}

func (a *AuthManager) ssoIdentity(r *http.Request) (AuthIdentity, bool) {
	if a == nil || r == nil {
		return AuthIdentity{}, false
	}
	a.mu.RLock()
	sso := a.ssoCfg
	a.mu.RUnlock()
	if !sso.Enabled || len(sso.TrustedProxies) == 0 {
		return AuthIdentity{}, false
	}
	peerIP := util.SanitizeIP(r.RemoteAddr)
	if !ssoIPAllowed(peerIP, sso.TrustedProxies) {
		return AuthIdentity{}, false
	}
	user := strings.TrimSpace(r.Header.Get(sso.HeaderUser))
	if user == "" {
		return AuthIdentity{}, false
	}
	if len(user) > 128 || strings.ContainsAny(user, "\r\n") {
		return AuthIdentity{}, false
	}
	role := sso.DefaultRole
	if role != RoleAdmin && role != RoleSuperuser {
		role = RoleViewer
	}
	groupsRaw := r.Header.Get(sso.HeaderGroups)
	if groupsRaw != "" {
		groups := strings.FieldsFunc(groupsRaw, func(c rune) bool { return c == ',' || c == ';' || c == ' ' })
		has := func(list []string) bool {
			for _, g := range groups {
				for _, want := range list {
					if strings.TrimSpace(want) != "" && g == strings.TrimSpace(want) {
						return true
					}
				}
			}
			return false
		}
		if has(sso.SuperuserGroups) {
			role = RoleSuperuser
		} else if has(sso.AdminGroups) {
			role = RoleAdmin
		}
	}
	return AuthIdentity{Role: role, Username: user, Authenticated: true, Via: "sso"}, true
}

func (a *AuthManager) Authenticate(r *http.Request) AuthIdentity {
	if a == nil {
		return AuthIdentity{Role: RoleViewer, Via: "anonymous"}
	}
	if a.disabled {
		return AuthIdentity{Role: RoleSuperuser, Username: "auth-disabled", Authenticated: true, Via: "disabled"}
	}
	if id, ok := a.ssoIdentity(r); ok {
		return id
	}
	token := extractAuthToken(r)
	if token == "" {
		return AuthIdentity{Role: RoleViewer, Via: "anonymous"}
	}
	if a.adminToken != "" && util.SafeEqual(token, a.adminToken) {
		return AuthIdentity{Role: RoleSuperuser, Username: "admin-token", Authenticated: true, Via: "admin-token", Token: token}
	}
	now := time.Now().UnixMilli()
	if len(a.clusterSecret) > 0 && strings.HasPrefix(token, signedTokenPrefix) {
		p, ok := parseSignedSessionToken(a.clusterSecret, token)
		if ok && p.Exp > now {
			a.mu.RLock()
			revoked := false
			if exp, exists := a.revokedJTI[p.JTI]; exists && exp > now {
				revoked = true
			}
			matched := p.Ext
			perms := append([]string(nil), p.P...)
			org := p.O
			if !matched {
				for i := range a.accounts {
					acc := &a.accounts[i]
					if acc.role == p.R && acc.username == p.U && !acc.external && accountFingerprint(acc) == p.FP {
						matched = true
						if len(perms) == 0 {
							perms = append([]string(nil), acc.permissions...)
						}
						if org == "" {
							org = acc.org
						}
						break
					}
				}
			}
			mfaReq := false
			if matched && !p.Ext {
				mfaReq = a.mfaRequiredLocked(p.U, p.R)
			}
			a.mu.RUnlock()
			if !revoked && matched {
				via := "session"
				if p.Ext {
					via = "external"
				}
				return AuthIdentity{Role: p.R, Username: p.U, Authenticated: true, Via: via, Token: token, Permissions: perms, Org: org, MFAEnrollmentRequired: mfaReq}
			}
		}
		return AuthIdentity{Role: RoleViewer, Via: "invalid"}
	}
	key := hashAuthToken(token)
	a.mu.RLock()
	sess := a.sessions[key]
	sharedDS := a.shared
	mfaReq := false
	if sess != nil && sess.expiresAt > now {
		mfaReq = a.mfaRequiredLocked(sess.username, sess.role)
	}
	a.mu.RUnlock()
	if sess != nil && sess.expiresAt > now {
		// With shared sessions enabled, a local cache hit is re-validated against Redis so a revocation
		// performed on another replica takes effect immediately (fail-open on Redis errors).
		if sharedDS != nil {
			if alive, serr := sharedSessionAlive(sharedDS, key); serr == nil && !alive {
				a.mu.Lock()
				delete(a.sessions, key)
				a.mu.Unlock()
				sess = nil
			}
		}
		if sess != nil {
			via := sess.via
			if via == "" {
				via = "session"
			}
			return AuthIdentity{Role: sess.role, Username: sess.username, Authenticated: true, Via: via, Token: token,
				Permissions: append([]string(nil), sess.permissions...), Org: sess.org, MFAEnrollmentRequired: mfaReq}
		}
	}
	if sess != nil {
		a.mu.Lock()
		delete(a.sessions, key)
		a.mu.Unlock()
	}
	// Local miss: fall back to Redis-shared session metadata (multi-replica session sharing).
	if sharedDS != nil {
		if rec, ok := sharedGetSession(sharedDS, key); ok && rec.expiresAt > now {
			a.mu.Lock()
			revoked := false
			if rec.jti != "" {
				if exp, exists := a.revokedJTI[rec.jti]; exists && exp > now {
					revoked = true
				}
			}
			if !revoked {
				a.sessions[key] = rec
				mfaReq = a.mfaRequiredLocked(rec.username, rec.role)
			}
			a.mu.Unlock()
			if !revoked {
				via := rec.via
				if via == "" {
					via = "session"
				}
				return AuthIdentity{Role: rec.role, Username: rec.username, Authenticated: true, Via: via, Token: token,
					Permissions: append([]string(nil), rec.permissions...), Org: rec.org, MFAEnrollmentRequired: mfaReq}
			}
			sharedDeleteSession(sharedDS, key, rec)
		}
	}
	return AuthIdentity{Role: RoleViewer, Via: "invalid"}
}

type AuthLoginResult struct {
	Token                 string `json:"token"`
	Username              string `json:"username"`
	Role                  string `json:"role"`
	Org                   string `json:"org,omitempty"`
	RoleLabel             string `json:"roleLabel"`
	ExpiresAt             int64  `json:"expiresAt"`
	TTLMs                 int64  `json:"ttlMs"`
	MFAEnrollmentRequired bool   `json:"mfaEnrollmentRequired,omitempty"`
}

func (a *AuthManager) verifyPassword(acc *authAccount, password string) bool {
	if acc == nil {
		return false
	}
	if acc.hash != "" && acc.salt != "" && acc.iterations > 0 {
		derived := pbkdf2HashHex(password, acc.salt, acc.iterations)
		return safeEqualHex(derived, acc.hash)
	}
	return util.SafeEqual(password, acc.password)
}

func (a *AuthManager) newSessionLocked(acc *authAccount, now int64) *AuthLoginResult {
	expiresAt := now + a.sessionTTLMs
	perms := append([]string(nil), acc.permissions...)
	via := "session"
	if acc.external {
		via = "external"
	}
	mfaReq := a.mfaRequiredLocked(acc.username, acc.role)
	jti := randomHexBytesLocal(16)
	if len(a.sessions) > 2000 {
		for k, sess := range a.sessions {
			if sess == nil || sess.expiresAt <= now {
				delete(a.sessions, k)
			}
		}
	}
	if len(a.clusterSecret) > 0 {
		fp := ""
		if !acc.external {
			fp = accountFingerprint(acc)
		}
		token := signSessionToken(a.clusterSecret, signedSessionPayload{
			U: acc.username, R: acc.role, Exp: expiresAt, JTI: jti, FP: fp, P: perms, O: acc.org, Ext: acc.external, MF: mfaReq,
		})
		a.sessions[hashAuthToken(token)] = &sessionRecord{
			username: acc.username, role: acc.role, permissions: perms, org: acc.org, via: via,
			createdAt: now, expiresAt: expiresAt, jti: jti, signed: true, mfaEnrollRequired: mfaReq,
		}
		if a.shared != nil {
			a.putSharedSessionLocked(a.shared, hashAuthToken(token), a.sessions[hashAuthToken(token)])
		}
		return &AuthLoginResult{
			Token: token, Username: acc.username, Role: acc.role, Org: acc.org,
			RoleLabel: roleLabelZh(acc.role), ExpiresAt: expiresAt, TTLMs: a.sessionTTLMs, MFAEnrollmentRequired: mfaReq,
		}
	}
	token := randomSessionToken()
	if token == "" {
		return nil
	}
	a.sessions[hashAuthToken(token)] = &sessionRecord{
		username: acc.username, role: acc.role, permissions: perms, org: acc.org, via: via,
		createdAt: now, expiresAt: expiresAt, jti: jti, mfaEnrollRequired: mfaReq,
	}
	if a.shared != nil {
		a.putSharedSessionLocked(a.shared, hashAuthToken(token), a.sessions[hashAuthToken(token)])
	}
	return &AuthLoginResult{
		Token: token, Username: acc.username, Role: acc.role, Org: acc.org,
		RoleLabel: roleLabelZh(acc.role), ExpiresAt: expiresAt, TTLMs: a.sessionTTLMs, MFAEnrollmentRequired: mfaReq,
	}
}

// IssueExternalSession creates a session for an authenticated OIDC/LDAP user (not persisted as a local account).
func (a *AuthManager) IssueExternalSession(username, role, org string, permissions []string) *AuthLoginResult {
	if a == nil {
		return nil
	}
	role = normalizeLocalRole(role)
	acc := &authAccount{
		username: strings.TrimSpace(username), role: role, local: true, external: true,
		org: strings.TrimSpace(org), permissions: normalizePermissionList(permissions),
	}
	a.mu.Lock()
	res := a.newSessionLocked(acc, time.Now().UnixMilli())
	a.mu.Unlock()
	return res
}

func (a *AuthManager) Login(username, password string) *AuthLoginResult {
	res, _ := a.LoginDetailed(username, password, "")
	return res
}

// LoginDetailed authenticates a local/built-in account, enforcing TOTP/recovery MFA when enabled.
// The second return value is true when the password matched but a dynamic MFA code is required.
func (a *AuthManager) LoginDetailed(username, password, mfaCode string) (*AuthLoginResult, bool) {
	if a == nil || a.disabled {
		return nil, false
	}
	u := strings.TrimSpace(username)
	if u == "" || password == "" {
		return nil, false
	}
	a.mu.Lock()
	var matched *authAccount
	for i := range a.accounts {
		acc := &a.accounts[i]
		if acc.external || !util.SafeEqual(u, acc.username) {
			continue
		}
		if a.verifyPassword(acc, password) {
			matched = acc
			break
		}
	}
	if matched == nil || matched.disabled {
		a.mu.Unlock()
		return nil, false
	}
	if matched.mfaEnabled {
		code := strings.TrimSpace(mfaCode)
		if code == "" {
			a.mu.Unlock()
			return nil, true
		}
		if !a.verifyMFALocked(matched, code, time.Now().UnixMilli()) {
			a.mu.Unlock()
			return nil, false
		}
	}
	now := time.Now().UnixMilli()
	res := a.newSessionLocked(matched, now)
	a.mu.Unlock()
	return res, false
}

// PasswordChangeResult 修改密码结果。
type PasswordChangeResult struct {
	OK        bool
	Status    int
	Code      string
	Error     string
	Errors    []string
	Token     string
	Username  string
	Role      string
	RoleLabel string
	ExpiresAt int64
	TTLMs     int64
	Message   string
}

// ChangePassword 修改当前登录账号密码：校验旧密码 + 新密码四要素强度；保存哈希并使旧会话失效，返回新会话令牌。
func (a *AuthManager) ChangePassword(identity AuthIdentity, oldPassword, newPassword string) PasswordChangeResult {
	if a == nil || a.disabled {
		return PasswordChangeResult{Status: 400, Code: "password_change_unavailable", Error: "当前模式不支持修改密码"}
	}
	if identity.Via != "session" {
		return PasswordChangeResult{Status: 400, Code: "password_change_unavailable", Error: "当前登录方式不支持修改密码，请使用账号密码登录后修改"}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var acc *authAccount
	for i := range a.accounts {
		if !a.accounts[i].external && a.accounts[i].username == identity.Username {
			acc = &a.accounts[i]
			break
		}
	}
	if acc == nil {
		for i := range a.accounts {
			if a.accounts[i].builtin && a.accounts[i].role == identity.Role {
				acc = &a.accounts[i]
				break
			}
		}
	}
	if acc == nil {
		return PasswordChangeResult{Status: 400, Code: "account_not_found", Error: "账号不存在"}
	}
	if !a.verifyPassword(acc, oldPassword) {
		return PasswordChangeResult{Status: 400, Code: "wrong_password", Error: "当前密码不正确"}
	}
	okStrength, errs, msg := CheckPasswordStrength(newPassword)
	if !okStrength {
		return PasswordChangeResult{Status: 400, Code: "weak_password", Error: msg, Errors: errs}
	}
	if util.SafeEqual(newPassword, oldPassword) {
		return PasswordChangeResult{Status: 400, Code: "same_password", Error: "新密码不能与当前密码相同"}
	}
	prev := *acc
	saltBytes := make([]byte, 16)
	if _, err := rand.Read(saltBytes); err != nil {
		return PasswordChangeResult{Status: 500, Code: "password_save_failed", Error: "生成随机盐失败"}
	}
	salt := hex.EncodeToString(saltBytes)
	iterations := int64(PasswordPBKDF2Iterations)
	hash := pbkdf2HashHex(newPassword, salt, iterations)
	now := time.Now().UnixMilli()
	acc.password = ""
	acc.salt = salt
	acc.iterations = iterations
	acc.hash = hash
	acc.isDefault = false
	acc.updatedAt = now
	if err := a.saveState(); err != nil {
		*acc = prev
		return PasswordChangeResult{Status: 500, Code: "password_save_failed", Error: "密码保存失败：" + err.Error()}
	}
	for key, sess := range a.sessions {
		if sess != nil && sess.username == acc.username {
			delete(a.sessions, key)
		}
	}
	if a.shared != nil {
		sharedDeleteUserSessions(a.shared, acc.username)
	}
	session := a.newSessionLocked(acc, now)
	if session == nil {
		return PasswordChangeResult{Status: 500, Code: "session_failed", Error: "生成新会话失败"}
	}
	return PasswordChangeResult{
		OK: true, Token: session.Token, Username: session.Username, Role: session.Role,
		RoleLabel: session.RoleLabel, ExpiresAt: session.ExpiresAt, TTLMs: session.TTLMs, Message: "密码已修改",
	}
}

// ResetPasswordByRole sets a new password for the admin/superuser account and persists its PBKDF2 hash
// to auth-state.json. It is used by the CLI password-reset mode; existing sessions are invalidated.
func (a *AuthManager) ResetPasswordByRole(role, newPassword string) (string, error) {
	if a == nil {
		return "", errors.New("用户权限模块未初始化")
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "super" {
		role = RoleSuperuser
	}
	if role != RoleAdmin && role != RoleSuperuser {
		return "", fmt.Errorf("无效角色：%s（可选 admin / superuser）", role)
	}
	okStrength, errs, msg := CheckPasswordStrength(newPassword)
	if !okStrength {
		if len(errs) > 0 {
			return "", fmt.Errorf("%s", msg)
		}
		return "", errors.New("密码强度不足")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var acc *authAccount
	for i := range a.accounts {
		if a.accounts[i].builtin && a.accounts[i].role == role {
			acc = &a.accounts[i]
			break
		}
	}
	if acc == nil {
		return "", errors.New("账号不存在")
	}
	prev := *acc
	saltBytes := make([]byte, 16)
	if _, err := rand.Read(saltBytes); err != nil {
		return "", errors.New("生成随机盐失败")
	}
	salt := hex.EncodeToString(saltBytes)
	iterations := int64(PasswordPBKDF2Iterations)
	acc.password = ""
	acc.salt = salt
	acc.iterations = iterations
	acc.hash = pbkdf2HashHex(newPassword, salt, iterations)
	acc.isDefault = false
	acc.updatedAt = time.Now().UnixMilli()
	if err := a.saveState(); err != nil {
		*acc = prev
		return "", fmt.Errorf("保存 auth-state.json 失败：%v", err)
	}
	for key, sess := range a.sessions {
		if sess != nil && sess.username == acc.username {
			delete(a.sessions, key)
		}
	}
	if a.shared != nil {
		sharedDeleteUserSessions(a.shared, acc.username)
	}
	return acc.username, nil
}

// ResetPasswordRandomByRole generates a strong random password and resets the given role.
// The plaintext password is returned once to the caller (CLI) and never logged by the gateway.
func (a *AuthManager) ResetPasswordRandomByRole(role string) (username, password string, err error) {
	pw := generateStrongPassword(24)
	u, err := a.ResetPasswordByRole(role, pw)
	if err != nil {
		return "", "", err
	}
	return u, pw, nil
}

func (a *AuthManager) Logout(token string) bool {
	if a == nil || token == "" {
		return false
	}
	if len(a.clusterSecret) > 0 && strings.HasPrefix(token, signedTokenPrefix) {
		_, _, ok := a.RevokeSignedToken(token)
		key := hashAuthToken(token)
		a.mu.Lock()
		rec := a.sessions[key]
		delete(a.sessions, key)
		ds := a.shared
		a.mu.Unlock()
		if ds != nil {
			sharedDeleteSession(ds, key, rec)
		}
		return ok
	}
	key := hashAuthToken(token)
	a.mu.Lock()
	rec := a.sessions[key]
	_, ok := a.sessions[key]
	delete(a.sessions, key)
	ds := a.shared
	a.mu.Unlock()
	if ds != nil {
		sharedDeleteSession(ds, key, rec)
	}
	return ok
}

func (a *AuthManager) SessionInfo(id AuthIdentity) map[string]any {
	role := id.Role
	if role == "" {
		role = RoleViewer
	}
	auth := role == RoleAdmin || role == RoleSuperuser || id.Org != ""
	canEdit := identityHasPerm(id, PermConfigWrite)
	canSuper := identityHasPerm(id, PermSuper)
	permissions := effectivePermissions(id)
	return map[string]any{
		"ok": true, "authenticated": auth, "role": role, "username": id.Username,
		"roleLabel": roleLabelZh(role), "canEdit": canEdit, "canEditSuper": canSuper, "via": id.Via,
		"org": id.Org, "permissions": permissions, "mfaEnrollmentRequired": id.MFAEnrollmentRequired,
		"canChangePassword": id.Via == "session",
	}
}

func randomIntn(n int) int {
	if n <= 1 {
		return 0
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return int(time.Now().UnixNano() % int64(n))
	}
	v := int(b[0])<<24 | int(b[1])<<16 | int(b[2])<<8 | int(b[3])
	if v < 0 {
		v = -v
	}
	return v % n
}

func generateStrongPassword(length int) string {
	if length < 16 {
		length = 20
	}
	const upper = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	const lower = "abcdefghijkmnopqrstuvwxyz"
	const digit = "23456789"
	const special = "!@#%^*+=_-"
	const all = upper + lower + digit + special
	chars := []byte{upper[randomIntn(len(upper))], lower[randomIntn(len(lower))], digit[randomIntn(len(digit))], special[randomIntn(len(special))]}
	for len(chars) < length {
		chars = append(chars, all[randomIntn(len(all))])
	}
	for i := len(chars) - 1; i > 0; i-- {
		j := randomIntn(i + 1)
		chars[i], chars[j] = chars[j], chars[i]
	}
	return string(chars)
}

// BootstrapRandomPasswords generates strong random initial admin/superuser passwords and persists
// their PBKDF2 hashes to auth-state.json when no credentials were configured anywhere.
// It returns a role->plaintext map (only once) and created=true when bootstrap happened.
func (a *AuthManager) BootstrapRandomPasswords(cfgAuth *config.AuthConfig) (map[string]string, bool, error) {
	if a == nil || a.disabled {
		return nil, false, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.statePath != "" {
		if _, err := os.Stat(a.statePath); err == nil {
			return nil, false, nil
		}
	}
	if a.explicitAdminPassword != "" || a.explicitSuperPassword != "" {
		return nil, false, nil
	}
	if cfgAuth != nil && (cfgAuth.AdminPassword != "" || cfgAuth.SuperPassword != "") {
		return nil, false, nil
	}
	for i := range a.accounts {
		if a.accounts[i].builtin && a.accounts[i].hash != "" {
			return nil, false, nil
		}
	}
	prev := append([]authAccount(nil), a.accounts...)
	now := time.Now().UnixMilli()
	creds := map[string]string{}
	for i := range a.accounts {
		acc := &a.accounts[i]
		if !acc.builtin {
			continue
		}
		pw := generateStrongPassword(20)
		saltBytes := make([]byte, 16)
		if _, err := rand.Read(saltBytes); err != nil {
			a.accounts = prev
			return nil, false, err
		}
		salt := hex.EncodeToString(saltBytes)
		iterations := int64(PasswordPBKDF2Iterations)
		acc.password = ""
		acc.salt = salt
		acc.iterations = iterations
		acc.hash = pbkdf2HashHex(pw, salt, iterations)
		acc.isDefault = false
		acc.updatedAt = now
		creds[acc.role] = pw
	}
	if err := a.saveState(); err != nil {
		a.accounts = prev
		return nil, false, err
	}
	return creds, true, nil
}

func (a *AuthManager) UsingDefaultPasswords() bool {
	if a == nil {
		return false
	}
	for _, acc := range a.accounts {
		if acc.builtin && acc.isDefault {
			return true
		}
	}
	return false
}

func cloneConfigMap(cfg *config.Config) map[string]any {
	out := map[string]any{}
	if cfg == nil {
		return out
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return out
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	_ = dec.Decode(&out)
	return out
}

// buildConfigForRole 按角色生成可下发的配置视图：
//   - viewer：隐藏高级策略配置并对数据源/上游凭据脱敏；
//   - admin：隐藏高级策略配置（vip/lowPriorityIps/ipBlock/rateLimit），保留基础配置凭据；
//   - superuser：完整配置。
func buildConfigForRole(cfg *config.Config, role string) map[string]any {
	out := cloneConfigMap(cfg)
	if role != RoleSuperuser {
		for _, key := range superuserOnlyConfigKeys {
			delete(out, key)
		}
	}
	// config.json 的 auth 密码只保留在服务端配置文件，HTTP 接口下发时脱敏为空字符串
	if am, ok := out["auth"].(map[string]any); ok {
		if _, exists := am["adminPassword"]; exists {
			am["adminPassword"] = ""
		}
		if _, exists := am["superPassword"]; exists {
			am["superPassword"] = ""
		}
	}
	if role == RoleViewer || role == "" {
		clearMapValues := func(v any) {
			if mm, ok := v.(map[string]any); ok {
				for k := range mm {
					mm[k] = ""
				}
			}
		}
		if am, ok := out["auth"].(map[string]any); ok {
			if arr, ok := am["users"].([]any); ok {
				for _, it := range arr {
					if um, ok := it.(map[string]any); ok {
						um["password"] = ""
					}
				}
			}
		}
		if arr, ok := out["datasources"].([]any); ok {
			for _, it := range arr {
				if m, ok := it.(map[string]any); ok {
					m["token"] = ""
					m["username"] = ""
					m["password"] = ""
				}
			}
		}
		if arr, ok := out["upstreams"].([]any); ok {
			for _, it := range arr {
				if m, ok := it.(map[string]any); ok {
					m["apiKey"] = ""
					clearMapValues(m["headers"])
					clearMapValues(m["query"])
					if om, ok := m["oauth"].(map[string]any); ok {
						om["clientSecret"] = ""
						clearMapValues(om["extraParams"])
					}
					if am, ok := m["awsSigV4"].(map[string]any); ok {
						am["secretKey"] = ""
						am["accessKey"] = ""
						am["sessionToken"] = ""
					}
				}
			}
		}
		if bm, ok := out["billing"].(map[string]any); ok {
			if wm, ok := bm["webhook"].(map[string]any); ok {
				wm["secret"] = ""
				clearMapValues(wm["headers"])
			}
		}
		if dm, ok := out["distributed"].(map[string]any); ok {
			dm["redisPassword"] = ""
		}
		if om, ok := out["oidc"].(map[string]any); ok {
			om["clientSecret"] = ""
		}
		if lm, ok := out["ldap"].(map[string]any); ok {
			lm["bindPassword"] = ""
		}
		if jm, ok := out["jwtAuth"].(map[string]any); ok {
			jm["hmacSecret"] = ""
		}
		if cm, ok := out["cache"].(map[string]any); ok {
			cm["redisPassword"] = ""
			if sm, ok := cm["semantic"].(map[string]any); ok {
				sm["embeddingApiKey"] = ""
				if arr, ok := sm["embeddingProviders"].([]any); ok {
					for _, it := range arr {
						if pm, ok := it.(map[string]any); ok {
							pm["apiKey"] = ""
						}
					}
				}
				if rm, ok := sm["rerank"].(map[string]any); ok {
					rm["apiKey"] = ""
					clearMapValues(rm["headers"])
				}
			}
		}
		if gm, ok := out["guardrails"].(map[string]any); ok {
			if mm, ok := gm["moderation"].(map[string]any); ok {
				mm["apiKey"] = ""
				clearMapValues(mm["headers"])
			}
		}
		if hm, ok := out["hooks"].(map[string]any); ok {
			for _, key := range []string{"preRequest", "postResponse"} {
				if tm, ok := hm[key].(map[string]any); ok {
					clearMapValues(tm["headers"])
				}
			}
		}
		if obm, ok := out["observability"].(map[string]any); ok {
			if tm, ok := obm["tracing"].(map[string]any); ok {
				clearMapValues(tm["headers"])
			}
			if am, ok := obm["audit"].(map[string]any); ok {
				if sm, ok := am["ship"].(map[string]any); ok {
					clearMapValues(sm["headers"])
				}
			}
		}
	}
	return out
}

func canonicalJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
