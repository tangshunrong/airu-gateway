package app

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

// ApplyMFAPolicy updates mandatory MFA enrollment policy (hot-applicable).
func (a *AuthManager) ApplyMFAPolicy(policy config.MFAPolicyConfig) {
	if a == nil {
		return
	}
	if len(policy.Roles) == 0 {
		policy = config.DefaultMFAPolicy()
	}
	a.mu.Lock()
	a.mfaPolicy = policy
	a.mu.Unlock()
}

func (a *AuthManager) roleEnforcedLocked(role string) bool {
	if !a.mfaPolicy.Enforce {
		return false
	}
	for _, r := range a.mfaPolicy.Roles {
		if r == role {
			return true
		}
	}
	return false
}

// mfaRequiredLocked reports whether the account must enroll MFA before using normal APIs. Caller holds a.mu.
func (a *AuthManager) mfaRequiredLocked(username, role string) bool {
	if !a.roleEnforcedLocked(role) {
		return false
	}
	acc := a.findLocalSessionAccountLocked(username)
	if acc == nil || acc.external || acc.mfaEnabled {
		return false
	}
	return true
}

// SetSessionMeta attaches client IP / user-agent metadata to a freshly issued session.
func (a *AuthManager) SetSessionMeta(token, ip, ua string) {
	if a == nil || token == "" {
		return
	}
	if len(ua) > 256 {
		ua = ua[:256]
	}
	a.mu.Lock()
	hash := hashAuthToken(token)
	if rec := a.sessions[hash]; rec != nil {
		rec.ip = strings.TrimSpace(ip)
		rec.userAgent = strings.TrimSpace(ua)
		if a.shared != nil {
			a.putSharedSessionLocked(a.shared, hash, rec)
		}
	}
	a.mu.Unlock()
}

// SessionIDForToken returns the session id (jti) associated with a raw token, if known locally.
func (a *AuthManager) SessionIDForToken(token string) string {
	if a == nil || token == "" {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if rec := a.sessions[hashAuthToken(token)]; rec != nil {
		return rec.jti
	}
	return ""
}

// ListSessions returns active sessions belonging to the identity's username (newest first).
func (a *AuthManager) ListSessions(identity AuthIdentity) []map[string]any {
	if a == nil || identity.Username == "" {
		return []map[string]any{}
	}
	now := time.Now().UnixMilli()
	curHash := ""
	if identity.Token != "" {
		curHash = hashAuthToken(identity.Token)
	}
	type item struct {
		rec     *sessionRecord
		current bool
	}
	items := []item{}
	a.mu.Lock()
	ds := a.shared
	seen := map[string]bool{}
	for key, rec := range a.sessions {
		if rec == nil || rec.expiresAt <= now {
			if rec != nil && rec.expiresAt <= now {
				delete(a.sessions, key)
			}
			continue
		}
		if rec.username != identity.Username {
			continue
		}
		if rec.jti != "" {
			if exp, revoked := a.revokedJTI[rec.jti]; revoked && exp > now {
				delete(a.sessions, key)
				continue
			}
		}
		seen[key] = true
		items = append(items, item{rec: rec, current: key == curHash})
	}
	if ds != nil {
		for hash, rec := range sharedUserSessions(ds, identity.Username) {
			if rec == nil || seen[hash] || rec.username != identity.Username {
				continue
			}
			if rec.jti != "" {
				if exp, revoked := a.revokedJTI[rec.jti]; revoked && exp > now {
					sharedDeleteSession(ds, hash, rec)
					continue
				}
			}
			a.sessions[hash] = rec
			items = append(items, item{rec: rec, current: hash == curHash})
		}
	}
	a.mu.Unlock()
	sort.Slice(items, func(i, j int) bool { return items[i].rec.createdAt > items[j].rec.createdAt })
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		rec := it.rec
		out = append(out, map[string]any{
			"id": rec.jti, "createdAt": rec.createdAt, "expiresAt": rec.expiresAt, "via": rec.via,
			"ip": rec.ip, "userAgent": rec.userAgent, "current": it.current, "org": rec.org,
			"mfaEnrollRequired": rec.mfaEnrollRequired,
		})
	}
	return out
}

// SessionRevocation describes a revoked session (for cluster broadcast when signed).
type SessionRevocation struct {
	ID        string `json:"id"`
	JTI       string `json:"jti"`
	ExpiresAt int64  `json:"expiresAt"`
	Signed    bool   `json:"signed"`
	Current   bool   `json:"current"`
}

// RevokeSession revokes one session by ID for the identity's own account (or any account when allowAll).
func (a *AuthManager) RevokeSession(identity AuthIdentity, id string, allowAll bool) (SessionRevocation, bool) {
	if a == nil || id == "" {
		return SessionRevocation{}, false
	}
	curHash := ""
	if identity.Token != "" {
		curHash = hashAuthToken(identity.Token)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	revoke := func(hash string, rec *sessionRecord) SessionRevocation {
		if rec.jti != "" {
			if a.revokedJTI == nil {
				a.revokedJTI = map[string]int64{}
			}
			a.revokedJTI[rec.jti] = rec.expiresAt
		}
		if a.shared != nil {
			sharedDeleteSession(a.shared, hash, rec)
		}
		return SessionRevocation{ID: rec.jti, JTI: rec.jti, ExpiresAt: rec.expiresAt, Signed: rec.signed, Current: hash == curHash}
	}
	for key, rec := range a.sessions {
		if rec == nil || rec.jti != id {
			continue
		}
		if !allowAll && (identity.Username == "" || rec.username != identity.Username) {
			return SessionRevocation{}, false
		}
		delete(a.sessions, key)
		return revoke(key, rec), true
	}
	// Multi-replica: look up shared session index by jti.
	if a.shared != nil {
		if hash, rec, ok := sharedFindSessionByJTI(a.shared, id); ok && rec != nil {
			if !allowAll && (identity.Username == "" || rec.username != identity.Username) {
				return SessionRevocation{}, false
			}
			delete(a.sessions, hash)
			return revoke(hash, rec), true
		}
	}
	return SessionRevocation{}, false
}

// RevokeOtherSessions revokes all sessions of the identity's account except the current one.
func (a *AuthManager) RevokeOtherSessions(identity AuthIdentity) []SessionRevocation {
	if a == nil || identity.Username == "" {
		return nil
	}
	curHash := ""
	if identity.Token != "" {
		curHash = hashAuthToken(identity.Token)
	}
	now := time.Now().UnixMilli()
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []SessionRevocation
	seenJTI := map[string]bool{}
	revoke := func(key string, rec *sessionRecord) {
		if rec.expiresAt > now && rec.jti != "" {
			if a.revokedJTI == nil {
				a.revokedJTI = map[string]int64{}
			}
			a.revokedJTI[rec.jti] = rec.expiresAt
		}
		if a.shared != nil {
			sharedDeleteSession(a.shared, key, rec)
		}
		if rec.jti != "" {
			if seenJTI[rec.jti] {
				return
			}
			seenJTI[rec.jti] = true
		}
		out = append(out, SessionRevocation{ID: rec.jti, JTI: rec.jti, ExpiresAt: rec.expiresAt, Signed: rec.signed, Current: false})
	}
	for key, rec := range a.sessions {
		if rec == nil || rec.username != identity.Username || key == curHash {
			continue
		}
		delete(a.sessions, key)
		revoke(key, rec)
	}
	if a.shared != nil {
		for hash, rec := range sharedUserSessions(a.shared, identity.Username) {
			if rec == nil || hash == curHash || rec.username != identity.Username {
				continue
			}
			delete(a.sessions, hash)
			revoke(hash, rec)
		}
	}
	return out
}

// MFA policy helpers for MFA endpoints.
func (a *AuthManager) mfaDisableForbiddenLocked(acc *authAccount) error {
	if acc != nil && a.roleEnforcedLocked(acc.role) {
		return errors.New("当前 MFA 策略要求该角色必须启用 MFA，不能关闭")
	}
	return nil
}

// handleSessionEndpoints serves self-service session management endpoints.
func (g *Gateway) handleSessionEndpoints(w http.ResponseWriter, r *http.Request, pathname, method string, identity AuthIdentity) bool {
	if !strings.HasPrefix(pathname, "/api/auth/sessions") {
		return false
	}
	if g.Auth == nil {
		sendAPIError(w, http.StatusServiceUnavailable, "认证模块未初始化")
		return true
	}
	if !identity.Authenticated || identity.Username == "" {
		sendAPIError(w, http.StatusUnauthorized, "请先登录")
		return true
	}
	if pathname == "/api/auth/sessions" && method == http.MethodGet {
		sendJSON(w, 200, map[string]any{"ok": true, "sessions": g.Auth.ListSessions(identity), "current": g.Auth.SessionIDForToken(identity.Token)})
		return true
	}
	if pathname == "/api/auth/sessions/revoke-others" && method == http.MethodPost {
		revs := g.Auth.RevokeOtherSessions(identity)
		for _, rev := range revs {
			if rev.Signed && g.Cluster != nil {
				g.Cluster.BroadcastRevocationJTI(rev.JTI, rev.ExpiresAt)
			}
		}
		auditEvent(g, r, identity.Username, identity.Role, "session_revoke_others", identity.Username, "", true)
		sendJSON(w, 200, map[string]any{"ok": true, "revoked": len(revs), "message": "已注销其他会话"})
		return true
	}
	if strings.HasPrefix(pathname, "/api/auth/sessions/") && (method == http.MethodDelete || method == http.MethodPost) {
		id := strings.TrimPrefix(pathname, "/api/auth/sessions/")
		id = strings.TrimSuffix(id, "/revoke")
		id = strings.Trim(id, "/")
		if id == "" || strings.Contains(id, "/") {
			sendAPIError(w, http.StatusNotFound, "会话不存在")
			return true
		}
		allowAll := identityHasPerm(identity, PermUsers)
		rev, ok := g.Auth.RevokeSession(identity, id, allowAll)
		if !ok {
			sendAPIError(w, http.StatusNotFound, "会话不存在或无权操作")
			return true
		}
		if rev.Signed && g.Cluster != nil {
			g.Cluster.BroadcastRevocationJTI(rev.JTI, rev.ExpiresAt)
		}
		if rev.Current {
			clearSessionCookie(w, r)
		}
		auditEvent(g, r, identity.Username, identity.Role, "session_revoke", id, fmt.Sprintf("current=%v", rev.Current), true)
		sendJSON(w, 200, map[string]any{"ok": true, "current": rev.Current, "message": "会话已注销"})
		return true
	}
	sendAPIError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
	return true
}
