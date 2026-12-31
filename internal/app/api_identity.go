package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tangshunrong/airu-gateway/internal/util"
)

// apiErrorCode derives a stable machine-readable error code from the HTTP
// status and message category so API clients can localize errors without
// depending on the human-readable error text.
func apiErrorCode(status int, msg string) string {
	switch {
	case strings.Contains(msg, "权限") || strings.Contains(msg, "只读") || strings.Contains(msg, "仅超级用户"):
		return "forbidden"
	case strings.Contains(msg, "需要登录") || strings.Contains(msg, "登录后"):
		return "unauthorized"
	case strings.Contains(msg, "未找到") || strings.Contains(msg, "不存在"):
		return "not_found"
	case strings.Contains(msg, "冲突") || strings.Contains(msg, "已存在") || strings.Contains(msg, "重复"):
		return "conflict"
	case strings.Contains(msg, "超时"):
		return "timeout"
	case strings.Contains(msg, "未启用") || strings.Contains(msg, "未初始化"):
		return "not_enabled"
	case strings.Contains(msg, "必须") || strings.Contains(msg, "无效") || strings.Contains(msg, "不能") ||
		strings.Contains(msg, "请填写") || strings.Contains(msg, "请选择") || strings.Contains(msg, "请指定") ||
		strings.Contains(msg, "格式") || strings.Contains(msg, "应为") || strings.Contains(msg, "缺少"):
		return "validation_error"
	}
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusRequestEntityTooLarge:
		return "payload_too_large"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusBadGateway:
		return "bad_gateway"
	case http.StatusServiceUnavailable:
		return "service_unavailable"
	case http.StatusGatewayTimeout:
		return "gateway_timeout"
	case http.StatusInternalServerError:
		return "internal_error"
	default:
		return "error"
	}
}

func sendAPIError(w http.ResponseWriter, status int, msg string) {
	sendJSON(w, status, map[string]any{"ok": false, "error": msg, "code": apiErrorCode(status, msg)})
}

// handleOIDCEndpoints serves the public OIDC login/callback routes (GET).
func (g *Gateway) handleOIDCEndpoints(w http.ResponseWriter, r *http.Request, pathname, method string) bool {
	if pathname != "/api/auth/oidc/login" && pathname != "/api/auth/oidc/callback" {
		return false
	}
	if method != http.MethodGet && method != http.MethodHead {
		sendAPIError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return true
	}
	client := g.OIDCClient()
	if client == nil {
		sendAPIError(w, http.StatusNotFound, "OIDC 登录未启用")
		return true
	}
	if pathname == "/api/auth/oidc/login" {
		target, err := client.StartLogin(r, r.URL.Query().Get("redirect"))
		if err != nil {
			sendAPIError(w, http.StatusBadGateway, "发起 OIDC 登录失败："+err.Error())
			return true
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, target, http.StatusFound)
		return true
	}
	// callback
	if e := strings.TrimSpace(r.URL.Query().Get("error")); e != "" {
		desc := strings.TrimSpace(r.URL.Query().Get("error_description"))
		auditEvent(g, r, "", "", "login", "oidc", "OIDC error="+e+" "+desc, false)
		sendAPIError(w, http.StatusUnauthorized, "OIDC 登录被拒绝："+e)
		return true
	}
	res, err := client.CompleteLogin(r, g.Auth, r.URL.Query().Get("code"), r.URL.Query().Get("state"))
	if err != nil {
		auditEvent(g, r, "", "", "login", "oidc", err.Error(), false)
		sendAPIError(w, http.StatusUnauthorized, "OIDC 登录失败："+err.Error())
		return true
	}
	if g.Auth != nil {
		g.Auth.SetSessionMeta(res.Token, util.GetClientIP(r.RemoteAddr, r.Header), r.UserAgent())
	}
	setSessionCookie(w, r, res.Token, res.Expires)
	auditEventOrg(g, r, res.Org, res.Username, res.Role, "login", res.Username, "oidc", true)
	if g.Logger != nil {
		g.Logger.Admin(fmt.Sprintf("[登录] 用户「%s」通过 OIDC 登录成功（%s）", res.Username, res.Role))
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, sanitizeLocalRedirect(res.Redirect), http.StatusFound)
	return true
}

// handleMFAEndpoints serves authenticated MFA enrollment/disable/status routes.
func (g *Gateway) handleMFAEndpoints(w http.ResponseWriter, r *http.Request, pathname, method string, identity AuthIdentity) bool {
	if !strings.HasPrefix(pathname, "/api/auth/mfa/") {
		return false
	}
	if g.Auth == nil {
		sendAPIError(w, http.StatusServiceUnavailable, "认证模块未初始化")
		return true
	}
	switch {
	case pathname == "/api/auth/mfa/status" && method == http.MethodGet:
		enabled, pending := g.Auth.MFAStatus(identity)
		sendJSON(w, 200, map[string]any{"ok": true, "enabled": enabled, "pending": pending})
		return true
	case pathname == "/api/auth/mfa/setup" && method == http.MethodPost:
		secret, uri, err := g.Auth.BeginMFASetup(identity)
		if err != nil {
			sendAPIError(w, http.StatusBadRequest, err.Error())
			return true
		}
		auditEvent(g, r, identity.Username, identity.Role, "mfa_setup", identity.Username, "", true)
		sendJSON(w, 200, map[string]any{"ok": true, "secret": secret, "otpauthUrl": uri, "issuer": "Airu", "digits": 6, "period": 30})
		return true
	case pathname == "/api/auth/mfa/enable" && method == http.MethodPost:
		body, err := readJSONBody(r, 8*1024)
		if err != nil {
			he := err.(*apiHTTPError)
			sendAPIError(w, he.status, he.message)
			return true
		}
		code := ""
		if m, ok := body.(map[string]any); ok {
			code, _ = m["code"].(string)
			if code == "" {
				code, _ = m["mfaCode"].(string)
			}
		}
		codes, eerr := g.Auth.EnableMFA(identity, code)
		if eerr != nil {
			auditEvent(g, r, identity.Username, identity.Role, "mfa_enable", identity.Username, eerr.Error(), false)
			sendAPIError(w, http.StatusBadRequest, eerr.Error())
			return true
		}
		auditEvent(g, r, identity.Username, identity.Role, "mfa_enable", identity.Username, "", true)
		sendJSON(w, 200, map[string]any{"ok": true, "recoveryCodes": codes, "message": "MFA 已启用，请妥善保存恢复码（仅显示一次）"})
		return true
	case pathname == "/api/auth/mfa/disable" && method == http.MethodPost:
		body, err := readJSONBody(r, 8*1024)
		if err != nil {
			he := err.(*apiHTTPError)
			sendAPIError(w, he.status, he.message)
			return true
		}
		password, code := "", ""
		if m, ok := body.(map[string]any); ok {
			password, _ = m["password"].(string)
			code, _ = m["code"].(string)
			if code == "" {
				code, _ = m["mfaCode"].(string)
			}
		}
		if derr := g.Auth.DisableMFA(identity, password, code); derr != nil {
			auditEvent(g, r, identity.Username, identity.Role, "mfa_disable", identity.Username, derr.Error(), false)
			sendAPIError(w, http.StatusBadRequest, derr.Error())
			return true
		}
		auditEvent(g, r, identity.Username, identity.Role, "mfa_disable", identity.Username, "", true)
		sendJSON(w, 200, map[string]any{"ok": true, "message": "MFA 已关闭"})
		return true
	}
	sendAPIError(w, http.StatusNotFound, "Not Found")
	return true
}

// handleUserEndpoints manages local users (requires users:manage).
func (g *Gateway) handleUserEndpoints(w http.ResponseWriter, r *http.Request, pathname, method string, identity AuthIdentity) bool {
	if pathname != "/api/users" && !strings.HasPrefix(pathname, "/api/users/") {
		return false
	}
	if !identityHasPerm(identity, PermUsers) {
		sendAPIError(w, http.StatusForbidden, "需要用户管理权限（超级用户）")
		return true
	}
	if g.Auth == nil {
		sendAPIError(w, http.StatusServiceUnavailable, "认证模块未初始化")
		return true
	}
	if pathname == "/api/users/invites" {
		switch method {
		case http.MethodGet:
			sendJSON(w, 200, map[string]any{"ok": true, "invites": g.Auth.ListInvites()})
			return true
		case http.MethodPost:
			raw, err := readJSONBody(r, 64*1024)
			if err != nil {
				he := err.(*apiHTTPError)
				sendAPIError(w, he.status, he.message)
				return true
			}
			b, _ := json.Marshal(raw)
			var in InviteInput
			if err := json.Unmarshal(b, &in); err != nil {
				sendAPIError(w, http.StatusBadRequest, "请求体无效："+err.Error())
				return true
			}
			view, token, cerr := g.Auth.CreateInvite(in, identity.Username)
			if cerr != nil {
				sendAPIError(w, http.StatusBadRequest, cerr.Error())
				return true
			}
			auditEvent(g, r, identity.Username, identity.Role, "user_invite", view.ID, "role="+view.Role+" org="+view.Org, true)
			sendJSON(w, 200, map[string]any{"ok": true, "invite": view, "token": token, "message": "邀请已创建"})
			return true
		default:
			sendAPIError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
			return true
		}
	}
	if strings.HasPrefix(pathname, "/api/users/invites/") {
		id := strings.Trim(strings.TrimPrefix(pathname, "/api/users/invites/"), "/")
		if id == "" || method != http.MethodDelete {
			sendAPIError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
			return true
		}
		if err := g.Auth.RevokeInvite(id); err != nil {
			sendAPIError(w, http.StatusBadRequest, err.Error())
			return true
		}
		auditEvent(g, r, identity.Username, identity.Role, "user_invite_revoke", id, "", true)
		sendJSON(w, 200, map[string]any{"ok": true, "message": "邀请已撤销"})
		return true
	}
	if pathname == "/api/users" {
		switch method {
		case http.MethodGet:
			sendJSON(w, 200, map[string]any{"ok": true, "users": g.Auth.ListUsers()})
			return true
		case http.MethodPost:
			raw, err := readJSONBody(r, 64*1024)
			if err != nil {
				he := err.(*apiHTTPError)
				sendAPIError(w, he.status, he.message)
				return true
			}
			b, _ := json.Marshal(raw)
			var in LocalUserInput
			if err := json.Unmarshal(b, &in); err != nil {
				sendAPIError(w, http.StatusBadRequest, "请求体无效："+err.Error())
				return true
			}
			view, cerr := g.Auth.CreateLocalUser(in)
			if cerr != nil {
				auditEvent(g, r, identity.Username, identity.Role, "user_create", in.Username, cerr.Error(), false)
				sendAPIError(w, http.StatusBadRequest, cerr.Error())
				return true
			}
			auditEvent(g, r, identity.Username, identity.Role, "user_create", view.Username, "role="+view.Role, true)
			sendJSON(w, 200, map[string]any{"ok": true, "user": view, "message": "用户已创建"})
			return true
		default:
			sendAPIError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
			return true
		}
	}
	rest := strings.TrimPrefix(pathname, "/api/users/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		sendAPIError(w, http.StatusNotFound, "用户不存在")
		return true
	}
	uname := parts[0]
	if len(parts) == 3 && parts[1] == "mfa" && parts[2] == "reset" && method == http.MethodPost {
		if err := g.Auth.ResetUserMFA(uname); err != nil {
			sendAPIError(w, http.StatusBadRequest, err.Error())
			return true
		}
		auditEvent(g, r, identity.Username, identity.Role, "user_mfa_reset", uname, "", true)
		sendJSON(w, 200, map[string]any{"ok": true, "message": "已重置该用户的 MFA"})
		return true
	}
	if len(parts) != 1 {
		sendAPIError(w, http.StatusNotFound, "Not Found")
		return true
	}
	switch method {
	case http.MethodPut, http.MethodPost:
		raw, err := readJSONBody(r, 64*1024)
		if err != nil {
			he := err.(*apiHTTPError)
			sendAPIError(w, he.status, he.message)
			return true
		}
		b, _ := json.Marshal(raw)
		var in LocalUserInput
		if err := json.Unmarshal(b, &in); err != nil {
			sendAPIError(w, http.StatusBadRequest, "请求体无效："+err.Error())
			return true
		}
		view, uerr := g.Auth.UpdateLocalUser(uname, in)
		if uerr != nil {
			auditEvent(g, r, identity.Username, identity.Role, "user_update", uname, uerr.Error(), false)
			sendAPIError(w, http.StatusBadRequest, uerr.Error())
			return true
		}
		auditEvent(g, r, identity.Username, identity.Role, "user_update", uname, "role="+view.Role, true)
		sendJSON(w, 200, map[string]any{"ok": true, "user": view, "message": "用户已更新"})
		return true
	case http.MethodDelete:
		if derr := g.Auth.DeleteLocalUser(uname); derr != nil {
			auditEvent(g, r, identity.Username, identity.Role, "user_delete", uname, derr.Error(), false)
			sendAPIError(w, http.StatusBadRequest, derr.Error())
			return true
		}
		auditEvent(g, r, identity.Username, identity.Role, "user_delete", uname, "", true)
		sendJSON(w, 200, map[string]any{"ok": true, "message": "用户已删除"})
		return true
	}
	sendAPIError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
	return true
}
