package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/util"
)

type auditOrgCtxKey struct{}

func withAuditOrg(r *http.Request, org string) *http.Request {
	if r == nil {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), auditOrgCtxKey{}, org))
}

func auditOrgFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if v, ok := r.Context().Value(auditOrgCtxKey{}).(string); ok {
		return v
	}
	return ""
}

func auditEventOrg(g *Gateway, r *http.Request, org, actor, role, action, target, detail string, ok bool) {
	if g == nil || g.Audit == nil {
		return
	}
	ip := ""
	if r != nil {
		ip = util.GetClientIP(r.RemoteAddr, r.Header)
	}
	g.Audit.AddOrg(actor, role, org, ip, action, target, detail, ok)
}

func auditEvent(g *Gateway, r *http.Request, actor, role, action, target, detail string, ok bool) {
	auditEventOrg(g, r, auditOrgFromRequest(r), actor, role, action, target, detail, ok)
}

func auditActor(g *Gateway, r *http.Request) (string, string) {
	if g == nil || g.Auth == nil {
		return "", ""
	}
	id := g.Auth.Authenticate(r)
	return id.Username, id.Role
}

// serveMetrics serves the configured Prometheus metrics path. Returns true when handled.
func (g *Gateway) serveMetrics(w http.ResponseWriter, r *http.Request, pathname, method string) bool {
	cfg := g.Config()
	if cfg == nil || !cfg.Observability.MetricsEnabled {
		return false
	}
	if pathname != cfg.Observability.MetricsPath {
		return false
	}
	if method != http.MethodGet && method != http.MethodHead {
		sendJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method Not Allowed"})
		return true
	}
	if cfg.Observability.MetricsRequireAuth {
		id := AuthIdentity{Role: RoleViewer}
		if g.Auth != nil {
			id = g.Auth.Authenticate(r)
		}
		if id.Role != RoleAdmin && id.Role != RoleSuperuser {
			sendJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "需要管理员令牌/登录访问 /metrics"})
			return true
		}
	}
	body := ""
	if g.Metrics != nil {
		body = g.Metrics.Render(g.buildSnapshot(), cfg)
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
	return true
}

func (g *Gateway) handleAPIKeys(w http.ResponseWriter, r *http.Request, pathname, method string, identity AuthIdentity, cfgRequire, cfgForward bool) {
	if g.APIKeys == nil {
		sendJSON(w, 500, map[string]any{"ok": false, "error": "API Key 模块未初始化"})
		return
	}
	tenantOrg := strings.TrimSpace(identity.Org)
	inTenant := func(rec APIKeyRecord) bool { return tenantOrg == "" || rec.Org == tenantOrg }
	if pathname == "/api/keys" {
		switch method {
		case http.MethodGet:
			all := g.APIKeys.List()
			keys := make([]APIKeyRecord, 0, len(all))
			now := time.Now().UnixMilli()
			var active, revoked, expired int
			for _, k := range all {
				if !inTenant(k) {
					continue
				}
				keys = append(keys, k)
				if k.RevokedAt != 0 {
					revoked++
				} else if k.ExpiresAt != 0 && k.ExpiresAt <= now {
					expired++
				} else {
					active++
				}
			}
			sendJSON(w, 200, map[string]any{
				"ok": true, "keys": keys, "requireForInference": cfgRequire, "forwardClientKey": cfgForward,
				"stats":             map[string]any{"active": active, "revoked": revoked, "expired": expired, "total": len(keys)},
				"expiryWarningDays": 7,
				"timeSchedule":      g.timeScheduleStatus(),
			})
			return
		case http.MethodPost:
			body, err := readJSONBody(r, 64*1024)
			if err != nil {
				he := err.(*apiHTTPError)
				sendJSON(w, he.status, map[string]any{"ok": false, "error": he.message})
				return
			}
			m, _ := body.(map[string]any)
			name, note := "", ""
			if m != nil {
				name, _ = m["name"].(string)
				note, _ = m["note"].(string)
			}
			var expiresAt int64
			if m != nil {
				if v, ok := metricNum(m["expiresAt"]); ok && v > 0 {
					expiresAt = int64(v)
				}
			}
			opts := APIKeyCreateOptions{Name: name, Note: note, ExpiresAt: expiresAt, CreatedBy: identity.Username}
			if m != nil {
				if team, ok := m["team"].(string); ok {
					opts.Team = team
				}
				if org, ok := m["org"].(string); ok && tenantOrg == "" {
					opts.Org = org
				}
				if rawModels, ok := m["models"].([]any); ok {
					for _, mv := range rawModels {
						if ms, ok := mv.(string); ok {
							opts.Models = append(opts.Models, ms)
						}
					}
				}
				if rawModels, ok := m["offPeakModels"].([]any); ok {
					for _, mv := range rawModels {
						if ms, ok := mv.(string); ok {
							opts.OffPeakModels = append(opts.OffPeakModels, ms)
						}
					}
				}
				if rlMap, ok := m["rateLimit"].(map[string]any); ok {
					rl, perr := parseAPIKeyRateLimit(rlMap)
					if perr != nil {
						sendJSON(w, 400, map[string]any{"ok": false, "error": perr.Error()})
						return
					}
					opts.RateLimit = rl
				}
				if cm, ok := m["upstreamCredentials"].(map[string]any); ok {
					creds := map[string]string{}
					for k, v := range cm {
						creds[k] = fmt.Sprint(v)
					}
					opts.UpstreamCredentials = creds
				}
			}
			if tenantOrg != "" {
				opts.Org = tenantOrg
			}
			if opts.Org == "" && opts.Team != "" {
				if cfg := g.Config(); cfg != nil {
					for _, tm := range cfg.Teams {
						if tm.Name == opts.Team && tm.Org != "" {
							opts.Org = tm.Org
							break
						}
					}
				}
			}
			rec, secret, cerr := g.APIKeys.CreateWithOptions(opts)
			if cerr != nil {
				auditEvent(g, r, identity.Username, identity.Role, "api_key_create", strings.TrimSpace(name), cerr.Error(), false)
				sendJSON(w, 400, map[string]any{"ok": false, "error": cerr.Error()})
				return
			}
			auditEvent(g, r, identity.Username, identity.Role, "api_key_create", rec.ID, "name="+rec.Name, true)
			g.broadcastClusterStateMaybe()
			sendJSON(w, 200, map[string]any{"ok": true, "key": secret, "record": rec, "message": "API Key 已创建，请立即保存（明文只显示一次）"})
			return
		default:
			sendJSON(w, 405, map[string]any{"ok": false, "error": "Method Not Allowed"})
			return
		}
	}
	if pathname == "/api/keys/settings" {
		if method != http.MethodPost {
			sendJSON(w, 405, map[string]any{"ok": false, "error": "Method Not Allowed"})
			return
		}
		body, err := readJSONBody(r, 16*1024)
		if err != nil {
			he := err.(*apiHTTPError)
			sendJSON(w, he.status, map[string]any{"ok": false, "error": he.message})
			return
		}
		m, _ := body.(map[string]any)
		if m == nil {
			sendJSON(w, 400, map[string]any{"ok": false, "error": "请求体必须是 JSON 对象"})
			return
		}
		if !identityHasPerm(identity, PermConfigWrite) {
			sendJSON(w, 403, map[string]any{"ok": false, "error": "修改 API Key 全局设置需要配置写权限（config:write）"})
			return
		}
		cur := g.Config()
		if cur == nil {
			sendJSON(w, 500, map[string]any{"ok": false, "error": "配置尚未加载"})
			return
		}
		require, _ := m["requireForInference"].(bool)
		forward, _ := m["forwardClientKey"].(bool)
		if _, has := m["requireForInference"]; !has {
			require = cur.APIKeys.RequireForInference
		}
		if _, has := m["forwardClientKey"]; !has {
			forward = cur.APIKeys.ForwardClientKey
		}
		b, _ := json.Marshal(cur)
		var raw map[string]any
		if err := json.Unmarshal(b, &raw); err != nil {
			sendJSON(w, 500, map[string]any{"ok": false, "error": "无法序列化当前配置：" + err.Error()})
			return
		}
		raw["apiKeys"] = map[string]any{"requireForInference": require, "forwardClientKey": forward}
		if cur.Auth != nil {
			ab, _ := json.Marshal(cur.Auth)
			var am map[string]any
			if err := json.Unmarshal(ab, &am); err == nil {
				raw["auth"] = am
			}
		}
		if _, err := g.UpdateConfig(raw); err != nil {
			auditEvent(g, r, identity.Username, identity.Role, "config_update", "apiKeys", err.Error(), false)
			sendJSON(w, 400, map[string]any{"ok": false, "error": "保存 API Key 设置失败：" + err.Error()})
			return
		}
		auditEvent(g, r, identity.Username, identity.Role, "config_update", "apiKeys", "requireForInference="+strconv.FormatBool(require)+" forwardClientKey="+strconv.FormatBool(forward), true)
		g.broadcastClusterStateMaybe()
		sendJSON(w, 200, map[string]any{"ok": true, "requireForInference": require, "forwardClientKey": forward, "message": "API Key 设置已保存并热生效"})
		return
	}
	if strings.HasPrefix(pathname, "/api/keys/") && method == http.MethodPut {
		id := strings.Trim(strings.TrimPrefix(pathname, "/api/keys/"), "/")
		if id == "" || strings.Contains(id, "/") || id == "settings" {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "API Key 不存在"})
			return
		}
		if cur, exists := g.APIKeys.Get(id); exists && !inTenant(cur) {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "API Key 不存在"})
			return
		}
		body, err := readJSONBody(r, 64*1024)
		if err != nil {
			he := err.(*apiHTTPError)
			sendJSON(w, he.status, map[string]any{"ok": false, "error": he.message})
			return
		}
		m, _ := body.(map[string]any)
		if m == nil {
			sendJSON(w, 400, map[string]any{"ok": false, "error": "请求体必须是 JSON 对象"})
			return
		}
		opts := APIKeyUpdateOptions{}
		if v, ok := m["name"].(string); ok {
			opts.Name = v
		}
		if v, ok := m["note"].(string); ok {
			opts.Note = v
		}
		if v, ok := m["team"].(string); ok {
			opts.Team = v
		}
		if v, exists := m["expiresAt"]; exists {
			if v == nil {
				opts.ExpiresAt = 0
			} else if n, ok := metricNum(v); ok && n >= 0 {
				opts.ExpiresAt = int64(n)
			}
		}
		opts.Models = jsonStringArray(m["models"])
		opts.OffPeakModels = jsonStringArray(m["offPeakModels"])
		rec, found, uerr := g.APIKeys.Update(id, opts)
		if uerr != nil {
			auditEvent(g, r, identity.Username, identity.Role, "api_key_update", id, uerr.Error(), false)
			sendJSON(w, 400, map[string]any{"ok": false, "error": uerr.Error()})
			return
		}
		if !found {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "API Key 不存在"})
			return
		}
		auditEvent(g, r, identity.Username, identity.Role, "api_key_update", rec.ID, fmt.Sprintf("name=%s models=%d offPeakModels=%d", rec.Name, len(rec.Models), len(rec.OffPeakModels)), true)
		g.broadcastClusterStateMaybe()
		sendJSON(w, 200, map[string]any{"ok": true, "record": rec, "message": "API Key 已更新并热生效"})
		return
	}
	if strings.HasPrefix(pathname, "/api/keys/") && strings.HasSuffix(pathname, "/rotate") {
		if method != http.MethodPost {
			sendJSON(w, 405, map[string]any{"ok": false, "error": "Method Not Allowed"})
			return
		}
		id := strings.Trim(strings.TrimSuffix(strings.TrimPrefix(pathname, "/api/keys/"), "/rotate"), "/")
		if id == "" || strings.Contains(id, "/") {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "API Key 不存在"})
			return
		}
		if cur, exists := g.APIKeys.Get(id); exists && !inTenant(cur) {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "API Key 不存在"})
			return
		}
		rec, secret, found, rerr := g.APIKeys.Rotate(id)
		if rerr != nil {
			auditEvent(g, r, identity.Username, identity.Role, "api_key_rotate", id, rerr.Error(), false)
			sendJSON(w, 400, map[string]any{"ok": false, "error": rerr.Error()})
			return
		}
		if !found {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "API Key 不存在"})
			return
		}
		auditEvent(g, r, identity.Username, identity.Role, "api_key_rotate", id, "name="+rec.Name, true)
		g.broadcastClusterStateMaybe()
		sendJSON(w, 200, map[string]any{"ok": true, "key": secret, "record": rec, "message": "API Key 已轮换，旧密钥立即失效，请保存新密钥"})
		return
	}
	if strings.HasPrefix(pathname, "/api/keys/") {
		if method != http.MethodPost && method != http.MethodDelete {
			sendJSON(w, 405, map[string]any{"ok": false, "error": "Method Not Allowed"})
			return
		}
		id := strings.TrimPrefix(pathname, "/api/keys/")
		id = strings.TrimSuffix(id, "/revoke")
		id = strings.Trim(id, "/")
		if id == "" || strings.Contains(id, "/") {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "API Key 不存在"})
			return
		}
		if cur, exists := g.APIKeys.Get(id); exists && !inTenant(cur) {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "API Key 不存在"})
			return
		}
		rec, found, rerr := g.APIKeys.Revoke(id)
		if rerr != nil {
			auditEvent(g, r, identity.Username, identity.Role, "api_key_revoke", id, rerr.Error(), false)
			sendJSON(w, 500, map[string]any{"ok": false, "error": rerr.Error()})
			return
		}
		if !found {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "API Key 不存在"})
			return
		}
		auditEvent(g, r, identity.Username, identity.Role, "api_key_revoke", id, "name="+rec.Name, true)
		g.broadcastClusterStateMaybe()
		sendJSON(w, 200, map[string]any{"ok": true, "record": rec, "message": "API Key 已撤销"})
		return
	}
	sendJSON(w, 404, map[string]any{"ok": false, "error": "Not Found"})
}

func (g *Gateway) handleAuditAPI(w http.ResponseWriter, r *http.Request, search string, identity AuthIdentity) {
	if g.Audit == nil {
		sendJSON(w, 200, map[string]any{"ok": true, "entries": []any{}, "total": 0})
		return
	}
	q := r.URL.Query()
	limit := 200
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 {
		limit = v
	}
	action := strings.TrimSpace(q.Get("action"))
	actor := strings.TrimSpace(q.Get("actor"))
	var since, until int64
	if v, err := strconv.ParseInt(q.Get("since"), 10, 64); err == nil {
		since = v
	}
	if v, err := strconv.ParseInt(q.Get("until"), 10, 64); err == nil {
		until = v
	}
	orgFilter := strings.TrimSpace(r.URL.Query().Get("org"))
	if identity.Org != "" {
		orgFilter = identity.Org
	}
	entries, total := g.Audit.QueryFilter(limit, action, actor, since, until, orgFilter)
	sendJSON(w, 200, map[string]any{"ok": true, "entries": entries, "total": total})
}

func jsonStringArray(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func parseAPIKeyRateLimit(m map[string]any) (*APIKeyRateLimit, error) {
	rl := &APIKeyRateLimit{}
	pick := func(keys ...string) *float64 {
		for _, k := range keys {
			if v, ok := m[k]; ok {
				if n, ok2 := metricNum(v); ok2 {
					return &n
				}
			}
		}
		return nil
	}
	rl.Rpm = pick("rpm", "rpmPerKey")
	rl.Tpm = pick("tpm", "tpmPerKey")
	rl.Concurrency = pick("concurrency", "concurrencyPerKey")
	rl.DailyRequests = pick("dailyRequests", "dailyRequestsPerKey")
	rl.DailyTokens = pick("dailyTokens", "dailyTokensPerKey")
	rl.MonthlyRequests = pick("monthlyRequests", "monthlyRequestsPerKey")
	rl.MonthlyTokens = pick("monthlyTokens", "monthlyTokensPerKey")
	rl.BudgetUsd = pick("budgetUsd", "budget")
	rl.DailyBudgetUsd = pick("dailyBudgetUsd")
	rl.MonthlyBudgetUsd = pick("monthlyBudgetUsd")
	if rl.Rpm == nil && rl.Tpm == nil && rl.Concurrency == nil && rl.DailyRequests == nil && rl.DailyTokens == nil && rl.MonthlyRequests == nil && rl.MonthlyTokens == nil && rl.BudgetUsd == nil && rl.DailyBudgetUsd == nil && rl.MonthlyBudgetUsd == nil {
		return nil, nil
	}
	return normalizeAPIKeyRateLimit(rl)
}
