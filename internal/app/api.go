package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/logger"
	"github.com/tangshunrong/airu-gateway/internal/prom"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

func loggerQueryOptions(level, typ, model, upstreamID, q, sinceID string, limit int) logger.QueryOptions {
	opts := logger.QueryOptions{Limit: limit, Level: level, Type: typ, Model: model, UpstreamID: upstreamID, Q: q}
	if sinceID != "" {
		if v, err := strconv.ParseFloat(sinceID, 64); err == nil {
			n := int64(v)
			opts.SinceID = &n
		}
	}
	return opts
}

func buildModelsResponse(g *Gateway, allowed []string, org string, keyFilter keyModelFilter) map[string]any {
	created := g.startedAt / 1000
	if created == 0 {
		created = time.Now().Unix()
	}
	data := make([]map[string]any, 0)
	g.mu.RLock()
	cfg := g.cfg
	g.mu.RUnlock()
	explicitNames := map[string]bool{}
	if cfg != nil {
		for _, m := range cfg.Models {
			if m.Org != "" && m.Org != org {
				// Org-specific routes are invisible to other orgs and must not shadow discovered names for them.
				continue
			}
			explicitNames[m.Name] = true
			for _, a := range m.Aliases {
				explicitNames[a] = true
			}
		}
		for _, m := range cfg.Models {
			if !m.Enabled {
				continue
			}
			if m.Org != "" && m.Org != org {
				continue
			}
			if !keyFilter.allowsRoute(m.Name, m.Aliases) {
				continue
			}
			canonicalAllowed := len(allowed) == 0 || contains(allowed, m.Name)
			aliasAllowed := false
			for _, a := range m.Aliases {
				if len(allowed) == 0 || contains(allowed, a) || canonicalAllowed {
					aliasAllowed = true
				}
			}
			if !canonicalAllowed && !aliasAllowed {
				continue
			}
			if canonicalAllowed {
				data = append(data, map[string]any{
					"id": m.Name, "object": "model", "created": created, "owned_by": "airu",
				})
			}
			for _, a := range m.Aliases {
				if len(allowed) == 0 || contains(allowed, a) || canonicalAllowed {
					data = append(data, map[string]any{
						"id": a, "object": "model", "created": created, "owned_by": "airu",
					})
				}
			}
		}
	}
	if cfg != nil && cfg.ModelDiscovery.Enabled && cfg.ModelDiscovery.ExposeUnconfigured && g.modelDisc != nil {
		for _, id := range g.modelDisc.DiscoveredModels(org) {
			if explicitNames[id] {
				continue
			}
			if len(allowed) > 0 && !contains(allowed, id) {
				continue
			}
			if !keyFilter.allowsNames(id) {
				continue
			}
			data = append(data, map[string]any{
				"id": id, "object": "model", "created": created, "owned_by": "airu-discovered",
			})
		}
	}
	return map[string]any{"object": "list", "data": data}
}

func buildPresets() map[string]any {
	return map[string]any{
		"queriesStandard": prom.DefaultQueries,
		"scheduler":       config.DefaultScheduler(),
		"datasourceDefaults": map[string]any{
			"timeoutMs": 3000, "auth": "none", "token": "", "username": "", "password": "",
			"insecure": false, "hostHeader": "", "hosts": map[string]any{}, "chipLabel": "id",
		},
		"queryKeys": prom.QueryKeys,
	}
}

func isAdminAuthorized(g *Gateway, r *http.Request) bool {
	if g == nil || g.Auth == nil {
		return g != nil && g.AdminToken == ""
	}
	id := g.Auth.Authenticate(r)
	return id.Role == RoleAdmin || id.Role == RoleSuperuser
}

type apiHTTPError struct {
	status  int
	message string
}

func (e *apiHTTPError) Error() string { return e.message }

func readJSONBody(r *http.Request, maxBytes int64) (any, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, &apiHTTPError{status: 400, message: "读取请求体失败"}
	}
	if int64(len(body)) > maxBytes {
		return nil, &apiHTTPError{status: 413, message: "请求体过大"}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, &apiHTTPError{status: 400, message: "请求体不是有效的 JSON"}
	}
	return v, nil
}

func readOptionalJSONBody(r *http.Request, maxBytes int64) (map[string]any, *apiHTTPError) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, &apiHTTPError{status: 400, message: "读取请求体失败"}
	}
	if int64(len(body)) > maxBytes {
		return nil, &apiHTTPError{status: 413, message: "请求体过大"}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, &apiHTTPError{status: 400, message: "请求体不是有效的 JSON"}
	}
	if m, ok := v.(map[string]any); ok {
		return m, nil
	}
	return map[string]any{}, nil
}

func safeAttachmentName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "report"
	}
	return b.String()
}

func sendTextAttachment(w http.ResponseWriter, contentType, filename, text string, bom bool) {
	data := []byte(text)
	if bom {
		data = append([]byte{0xEF, 0xBB, 0xBF}, data...)
	}
	safe := safeAttachmentName(filename)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", safe, url.PathEscape(filename)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	_, _ = w.Write(data)
}

func sendReportErr(g *Gateway, w http.ResponseWriter, err error) {
	if re, ok := err.(*ReportError); ok {
		sendJSON(w, re.Status, map[string]any{"ok": false, "error": re.Message, "code": re.Code})
		return
	}
	if g != nil && g.Logger != nil {
		g.Logger.Admin("[报表] 操作失败：" + err.Error())
	}
	sendJSON(w, 500, map[string]any{"ok": false, "error": "报表操作失败：" + err.Error()})
}

func (g *Gateway) handleReportAPI(w http.ResponseWriter, r *http.Request, pathname, method string, identity AuthIdentity) bool {
	if !strings.HasPrefix(pathname, "/api/reports/") {
		return false
	}
	rec := g.Recorder
	if rec == nil {
		sendJSON(w, 503, map[string]any{"ok": false, "error": "报表记录器未初始化"})
		return true
	}
	if method != http.MethodGet && method != http.MethodHead && !identityHasPerm(identity, PermReports) {
		sendJSON(w, 401, map[string]any{"ok": false, "error": "该报表操作需要报表管理权限（reports:manage）"})
		return true
	}
	now := time.Now().UnixMilli()
	if pathname == "/api/reports/status" && method == http.MethodGet {
		sendJSON(w, 200, rec.Status(now))
		return true
	}
	if pathname == "/api/reports/recordings/start" && method == http.MethodPost {
		body, berr := readOptionalJSONBody(r, 64*1024)
		if berr != nil {
			sendJSON(w, berr.status, map[string]any{"ok": false, "error": berr.message})
			return true
		}
		name, _ := body["name"].(string)
		note, _ := body["note"].(string)
		durationMin := numAny(body["durationMin"])
		meta, rerr := rec.StartSession(name, note, durationMin, false, "manual", "", 0, now)
		if rerr != nil {
			actor, arole := auditActor(g, r)
			auditEvent(g, r, actor, arole, "report_start", name, rerr.Error(), false)
			sendReportErr(g, w, rerr)
			return true
		}
		actor, arole := auditActor(g, r)
		target := name
		if v, ok := meta["id"].(string); ok && v != "" {
			target = v
		}
		auditEvent(g, r, actor, arole, "report_start", target, "name="+name, true)
		sendJSON(w, 200, map[string]any{"ok": true, "recording": meta, "status": rec.Status(now)})
		return true
	}
	if pathname == "/api/reports/recordings/stop" && method == http.MethodPost {
		body, berr := readOptionalJSONBody(r, 64*1024)
		if berr != nil {
			sendJSON(w, berr.status, map[string]any{"ok": false, "error": berr.message})
			return true
		}
		if id, _ := body["id"].(string); id != "" {
			rec.mu.Lock()
			activeID := rec.activeID
			rec.mu.Unlock()
			if activeID != "" && activeID != id {
				sendJSON(w, 409, map[string]any{"ok": false, "error": "指定的记录不在进行中", "code": "not_recording"})
				return true
			}
		}
		actor, arole := auditActor(g, r)
		meta, rep, rerr := rec.StopActive(now)
		if rerr != nil {
			auditEvent(g, r, actor, arole, "report_stop", "", rerr.Error(), false)
			sendReportErr(g, w, rerr)
			return true
		}
		target := ""
		if v, ok := meta["id"].(string); ok {
			target = v
		}
		auditEvent(g, r, actor, arole, "report_stop", target, "", true)
		sendJSON(w, 200, map[string]any{"ok": true, "report": rep, "session": meta, "status": rec.Status(now)})
		return true
	}
	if pathname == "/api/reports/history" && method == http.MethodPost {
		body, berr := readOptionalJSONBody(r, 64*1024)
		if berr != nil {
			sendJSON(w, berr.status, map[string]any{"ok": false, "error": berr.message})
			return true
		}
		from := int64(math.Round(numAny(body["from"])))
		to := int64(math.Round(numAny(body["to"])))
		name, _ := body["name"].(string)
		note, _ := body["note"].(string)
		actor, arole := auditActor(g, r)
		meta, rep, rerr := rec.HistoryReport(from, to, name, note, now)
		if rerr != nil {
			auditEvent(g, r, actor, arole, "report_history", name, rerr.Error(), false)
			sendReportErr(g, w, rerr)
			return true
		}
		auditEvent(g, r, actor, arole, "report_history", fmt.Sprintf("%d-%d", from, to), "name="+name, true)
		if format, _ := body["format"].(string); strings.EqualFold(format, "csv") {
			sendTextAttachment(w, "text/csv; charset=utf-8", meta["name"].(string)+".csv", reportToCsv(*rep), true)
			return true
		}
		sendJSON(w, 200, map[string]any{"ok": true, "report": rep, "session": meta})
		return true
	}
	if pathname == "/api/reports/history/export" && method == http.MethodGet {
		from, _ := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
		to, _ := strconv.ParseInt(r.URL.Query().Get("to"), 10, 64)
		name := r.URL.Query().Get("name")
		meta, rep, rerr := rec.HistoryReport(from, to, name, "", now)
		if rerr != nil {
			sendReportErr(g, w, rerr)
			return true
		}
		format := strings.ToLower(r.URL.Query().Get("format"))
		if format == "csv" {
			sendTextAttachment(w, "text/csv; charset=utf-8", meta["name"].(string)+".csv", reportToCsv(*rep), true)
		} else {
			b, _ := json.MarshalIndent(rep, "", "  ")
			sendTextAttachment(w, "application/json; charset=utf-8", meta["name"].(string)+".json", string(b)+"\n", false)
		}
		return true
	}
	const prefix = "/api/reports/sessions/"
	if strings.HasPrefix(pathname, prefix) {
		rest := strings.TrimPrefix(pathname, prefix)
		if rest == "" {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "接口不存在：" + method + " " + pathname})
			return true
		}
		id := rest
		isExport := false
		if strings.HasSuffix(rest, "/export") {
			isExport = true
			id = strings.TrimSuffix(rest, "/export")
		}
		if strings.Contains(id, "/") {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "接口不存在：" + method + " " + pathname})
			return true
		}
		if isExport && method == http.MethodGet {
			meta, rep, rerr := rec.GetSessionReport(id, now)
			if rerr != nil {
				sendReportErr(g, w, rerr)
				return true
			}
			format := strings.ToLower(r.URL.Query().Get("format"))
			name, _ := meta["name"].(string)
			if format == "csv" {
				sendTextAttachment(w, "text/csv; charset=utf-8", name+".csv", reportToCsv(*rep), true)
			} else {
				b, _ := json.MarshalIndent(rep, "", "  ")
				sendTextAttachment(w, "application/json; charset=utf-8", name+".json", string(b)+"\n", false)
			}
			return true
		}
		if method == http.MethodGet {
			meta, rep, rerr := rec.GetSessionReport(id, now)
			if rerr != nil {
				sendReportErr(g, w, rerr)
				return true
			}
			sendJSON(w, 200, map[string]any{"ok": true, "session": meta, "report": rep})
			return true
		}
		if method == http.MethodDelete {
			actor, arole := auditActor(g, r)
			if rerr := rec.DeleteSession(id); rerr != nil {
				auditEvent(g, r, actor, arole, "report_delete", id, rerr.Error(), false)
				sendReportErr(g, w, rerr)
				return true
			}
			auditEvent(g, r, actor, arole, "report_delete", id, "", true)
			sendJSON(w, 200, map[string]any{"ok": true, "id": id})
			return true
		}
	}
	sendJSON(w, 404, map[string]any{"ok": false, "error": fmt.Sprintf("接口不存在：%s %s", method, pathname)})
	return true
}

func serveEmbedded(w http.ResponseWriter, contentType, text string, headOnly bool) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(text)))
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if !headOnly {
		_, _ = io.WriteString(w, text)
	}
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func testUpstream(baseURLRaw, apiKey string, timeoutMs int64) map[string]any {
	t0 := time.Now()
	latency := func() int64 { return time.Since(t0).Milliseconds() }
	result := func(ok bool, status int, errText string) map[string]any {
		m := map[string]any{"ok": ok, "latencyMs": latency()}
		if status != 0 {
			m["status"] = status
		}
		if errText != "" {
			m["error"] = errText
		}
		return m
	}
	baseURL, err := util.NormalizeBaseURL(baseURLRaw, "服务实例 URL")
	if err != nil {
		return result(false, 0, err.Error())
	}
	targetStr, err := util.BuildUpstreamURL(baseURL, "/v1/models", "")
	if err != nil {
		return result(false, 0, err.Error())
	}
	parsed, err := url.Parse(targetStr)
	if err != nil {
		return result(false, 0, err.Error())
	}
	if timeoutMs <= 0 {
		timeoutMs = 3000
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return result(false, 0, err.Error())
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "airu/"+util.Version)
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	client := &http.Client{
		Timeout: time.Duration(timeoutMs) * time.Millisecond,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true},
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded || strings.Contains(strings.ToLower(err.Error()), "timeout") || strings.Contains(strings.ToLower(err.Error()), "deadline") {
			return result(false, 0, fmt.Sprintf("请求超时（%dms）", timeoutMs))
		}
		return result(false, 0, err.Error())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	text := string(body)
	status := resp.StatusCode
	if status >= 200 && status < 300 {
		modelIDs := []string{}
		var parsedJSON map[string]any
		if err := json.Unmarshal(body, &parsedJSON); err == nil {
			if arr, ok := parsedJSON["data"].([]any); ok {
				for _, it := range arr {
					if m, ok := it.(map[string]any); ok {
						if id, ok := m["id"].(string); ok {
							modelIDs = append(modelIDs, id)
						}
					}
				}
			}
		}
		out := result(true, status, "")
		if len(modelIDs) > 12 {
			modelIDs = modelIDs[:12]
		}
		out["models"] = modelIDs
		out["modelCount"] = len(modelIDs)
		if arr, ok := parsedJSON["data"].([]any); ok {
			out["modelCount"] = len(arr)
		}
		return out
	}
	if status == 404 || status == 405 {
		out := result(true, status, "")
		out["noModelsEndpoint"] = true
		out["models"] = []string{}
		out["modelCount"] = 0
		out["note"] = fmt.Sprintf("服务可达，但未提供 /v1/models（HTTP %d）；不影响转发，网关的 /v1/models 由本地返回已配置模型", status)
		return out
	}
	snippet := collapseWhitespace(text)
	if len([]rune(snippet)) > 200 {
		snippet = string([]rune(snippet)[:200])
	}
	errText := fmt.Sprintf("HTTP %d", status)
	if snippet != "" {
		errText += "：" + snippet
	}
	return result(false, status, errText)
}

func (g *Gateway) handleAdmin(w http.ResponseWriter, r *http.Request, pathname, search, method string) {
	if pathname == "/healthz" {
		if method != http.MethodGet && method != http.MethodHead {
			sendJSON(w, 405, map[string]any{"ok": false, "error": "Method Not Allowed"})
			return
		}
		health := g.GetHealth()
		status := 200
		if ok, _ := health["ok"].(bool); !ok {
			status = 503
		}
		sendJSON(w, status, health)
		return
	}
	if g.serveMetrics(w, r, pathname, method) {
		return
	}
	if pathname == "/debug/pprof" || strings.HasPrefix(pathname, "/debug/pprof/") {
		cfg := g.Config()
		if cfg == nil || !cfg.Observability.PprofEnabled {
			sendJSON(w, 404, map[string]any{"ok": false, "error": "pprof 未启用（observability.pprofEnabled=true 可开启）"})
			return
		}
		id := AuthIdentity{Role: RoleViewer}
		if g.Auth != nil {
			id = g.Auth.Authenticate(r)
		}
		if !identityHasPerm(id, PermConfigWrite) {
			sendJSON(w, 403, map[string]any{"ok": false, "error": "访问 pprof 需要管理员或超级用户登录"})
			return
		}
		servePprof(w, r, pathname)
		return
	}
	if method == http.MethodGet || method == http.MethodHead {
		head := method == http.MethodHead
		switch pathname {
		case "/", "/index.html", "/dashboard", "/logs", "/reports":
			serveEmbedded(w, "text/html; charset=utf-8", webIndexHTML, head)
			return
		case "/assets/app.css":
			serveEmbedded(w, "text/css; charset=utf-8", webAppCSS, head)
			return
		case "/assets/app.js":
			serveEmbedded(w, "application/javascript; charset=utf-8", webAppJS, head)
			return
		case "/favicon.ico":
			w.WriteHeader(204)
			return
		}
	}
	if strings.HasPrefix(pathname, "/api/") {
		identity := AuthIdentity{Role: RoleViewer, Via: "anonymous"}
		if g.Auth != nil {
			identity = g.Auth.Authenticate(r)
		}
		r = withAuditOrg(r, identity.Org)
		if identity.MFAEnrollmentRequired {
			allowed := strings.HasPrefix(pathname, "/api/auth/") ||
				((method == http.MethodGet || method == http.MethodHead) && (pathname == "/api/config" || pathname == "/api/overview" || pathname == "/api/logs"))
			if !allowed {
				sendJSON(w, 403, map[string]any{"ok": false, "error": "根据 MFA 策略，请先启用 MFA 后再访问", "code": "mfa_enrollment_required", "mfaRequired": true})
				return
			}
		}
		role := identity.Role
		if role == "" {
			role = RoleViewer
		}
		isAdmin := identityHasPerm(identity, PermConfigWrite)
		isSuperuser := identityHasPerm(identity, PermSuper)
		denyAdmin := func() bool {
			if isAdmin {
				return false
			}
			sendJSON(w, 401, map[string]any{"ok": false, "error": "需要管理员登录（请先登录）"})
			return true
		}
		denyPerm := func(perm, msg string) bool {
			if identityHasPerm(identity, perm) {
				return false
			}
			if identity.Authenticated {
				sendJSON(w, 403, map[string]any{"ok": false, "error": msg})
			} else {
				sendJSON(w, 401, map[string]any{"ok": false, "error": msg})
			}
			return true
		}
		switch {
		case g.handleOIDCEndpoints(w, r, pathname, method):
			return
		case g.handleMFAEndpoints(w, r, pathname, method, identity):
			return
		case g.handleSessionEndpoints(w, r, pathname, method, identity):
			return
		case g.handleUserEndpoints(w, r, pathname, method, identity):
			return
		case g.handleTenantAPI(w, r, pathname, method, identity):
			return
		case pathname == "/api/models/discover" && method == http.MethodPost:
			if denyPerm(PermConfigWrite, "需要配置写权限（config:write）") {
				return
			}
			if g.modelDisc == nil {
				sendAPIError(w, 503, "模型发现模块未初始化")
				return
			}
			if cfg := g.Config(); cfg == nil || !cfg.ModelDiscovery.Enabled {
				sendAPIError(w, 400, "模型自动发现未启用（modelDiscovery.enabled=true 可开启）")
				return
			}
			g.modelDisc.Refresh(r.Context())
			auditEvent(g, r, identity.Username, identity.Role, "model_discovery_refresh", "modelDiscovery", "", true)
			sendJSON(w, 200, map[string]any{"ok": true, "discovery": g.modelDisc.Snapshot()})
			return
		case (pathname == "/api/keys" || strings.HasPrefix(pathname, "/api/keys/")) &&
			(method == http.MethodGet || method == http.MethodPost || method == http.MethodPut || method == http.MethodDelete):
			if denyPerm(PermKeys, "需要 API Key 管理权限（keys:manage）") {
				return
			}
			cfg := g.Config()
			requireKey := cfg != nil && cfg.APIKeys.RequireForInference
			forwardKey := cfg != nil && cfg.APIKeys.ForwardClientKey
			g.handleAPIKeys(w, r, pathname, method, identity, requireKey, forwardKey)
			return
		case (pathname == "/api/cache/invalidate" && method == http.MethodPost) || (pathname == "/api/cache" && method == http.MethodDelete):
			if denyPerm(PermCacheAdmin, "需要缓存管理权限（cache:manage）") {
				return
			}
			if g.Cache == nil {
				sendJSON(w, 503, map[string]any{"ok": false, "error": "响应缓存未初始化"})
				return
			}
			q := r.URL.Query()
			model := strings.TrimSpace(q.Get("model"))
			keyID := strings.TrimSpace(q.Get("keyId"))
			if keyID == "" {
				keyID = strings.TrimSpace(q.Get("key"))
			}
			org := strings.TrimSpace(q.Get("org"))
			if method == http.MethodPost {
				if m, berr := readOptionalJSONBody(r, 64*1024); berr == nil && m != nil {
					if mv, ok := m["model"].(string); ok && strings.TrimSpace(mv) != "" {
						model = strings.TrimSpace(mv)
					}
					if kv, ok := m["keyId"].(string); ok && strings.TrimSpace(kv) != "" {
						keyID = strings.TrimSpace(kv)
					} else if kv, ok := m["key"].(string); ok && strings.TrimSpace(kv) != "" {
						keyID = strings.TrimSpace(kv)
					}
					if ov, ok := m["org"].(string); ok && strings.TrimSpace(ov) != "" {
						org = strings.TrimSpace(ov)
					}
				}
			}
			// Tenant-bound identities may only invalidate cache entries of their own organization.
			if identity.Org != "" {
				if org != "" && org != identity.Org {
					sendAPIError(w, http.StatusForbidden, "只能失效本组织的缓存")
					return
				}
				org = identity.Org
			}
			removed, semRemoved := g.Cache.InvalidateFilter(model, keyID, org)
			parts := []string{}
			if model != "" {
				parts = append(parts, "model="+model)
			}
			if keyID != "" {
				parts = append(parts, "keyId="+keyID)
			}
			if org != "" {
				parts = append(parts, "org="+org)
			}
			detail := "all"
			if len(parts) > 0 {
				detail = strings.Join(parts, " ")
			}
			auditEvent(g, r, identity.Username, identity.Role, "cache_invalidate", model, fmt.Sprintf("%s removed=%d semanticRemoved=%d keyId=%s org=%s", detail, removed, semRemoved, keyID, org), true)
			sendJSON(w, 200, map[string]any{"ok": true, "model": model, "keyId": keyID, "org": org, "removed": removed, "semanticRemoved": semRemoved, "message": "缓存已失效"})
			return
		case pathname == "/api/audit" && method == http.MethodGet:
			if denyPerm(PermAudit, "需要审计日志查看权限（audit:read）") {
				return
			}
			g.handleAuditAPI(w, r, search, identity)
			return
		case pathname == "/api/audit/verify" && method == http.MethodGet:
			if denyPerm(PermAudit, "需要审计日志查看权限（audit:read）") {
				return
			}
			ok, count, msg := true, 0, ""
			if g.Audit != nil {
				ok, count, msg = g.Audit.Verify()
			}
			if msg == "" && ok {
				msg = "审计哈希链完整"
			}
			sendJSON(w, 200, map[string]any{"ok": ok, "verified": count, "message": msg})
			return
		case g.handleBillingAPI(w, r, pathname, method, identity):
			return
		case pathname == "/api/billing/export" && method == http.MethodGet:
			if denyPerm(PermBilling, "需要计费查看权限（billing:read）") {
				return
			}
			g.handleBillingExport(w, r, identity)
			return
		case pathname == "/api/auth/invite" && method == http.MethodGet:
			if g.Auth == nil {
				sendAPIError(w, http.StatusServiceUnavailable, "认证模块未初始化")
				return
			}
			view, ierr := g.Auth.GetInvite(r.URL.Query().Get("token"))
			if ierr != nil {
				sendAPIError(w, http.StatusNotFound, ierr.Error())
				return
			}
			sendJSON(w, 200, map[string]any{"ok": true, "invite": view})
			return
		case pathname == "/api/auth/accept-invite" && method == http.MethodPost:
			if g.Auth == nil {
				sendAPIError(w, http.StatusServiceUnavailable, "认证模块未初始化")
				return
			}
			body, err := readJSONBody(r, 16*1024)
			if err != nil {
				he := err.(*apiHTTPError)
				sendAPIError(w, he.status, he.message)
				return
			}
			token, username, password := "", "", ""
			if m, ok := body.(map[string]any); ok {
				token, _ = m["token"].(string)
				username, _ = m["username"].(string)
				password, _ = m["password"].(string)
			}
			view, aerr := g.Auth.AcceptInvite(token, username, password)
			if aerr != nil {
				sendAPIError(w, http.StatusBadRequest, aerr.Error())
				return
			}
			auditEvent(g, r, view.Username, view.Role, "user_accept_invite", view.Username, "role="+view.Role, true)
			sendJSON(w, 200, map[string]any{"ok": true, "user": view, "message": "邀请已接受，账号已创建"})
			return
		case pathname == "/api/auth/login" && method == http.MethodPost:
			body, err := readJSONBody(r, 16*1024)
			if err != nil {
				he := err.(*apiHTTPError)
				sendJSON(w, he.status, map[string]any{"ok": false, "error": he.message})
				return
			}
			username, password, mfaCode := "", "", ""
			if m, ok := body.(map[string]any); ok {
				username, _ = m["username"].(string)
				password, _ = m["password"].(string)
				mfaCode, _ = m["mfaCode"].(string)
				if mfaCode == "" {
					mfaCode, _ = m["code"].(string)
				}
				if mfaCode == "" {
					mfaCode, _ = m["otp"].(string)
				}
			}
			loginIP := util.GetClientIP(r.RemoteAddr, r.Header)
			loginUser := strings.TrimSpace(username)
			if retryAfter, blocked := g.LoginGuard.Blocked(loginIP, loginUser); blocked {
				auditEvent(g, r, loginUser, "", "login", loginUser, "连续登录失败，已临时锁定", false)
				w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
				sendJSON(w, 429, map[string]any{"ok": false, "error": "登录失败次数过多，请稍后再试", "retryAfter": retryAfter})
				return
			}
			result := (*AuthLoginResult)(nil)
			mfaRequired := false
			loginVia := "password"
			if g.Auth != nil {
				result, mfaRequired = g.Auth.LoginDetailed(username, password, mfaCode)
				if mfaRequired {
					sendJSON(w, 401, map[string]any{"ok": false, "code": "mfa_required", "mfaRequired": true, "error": "请输入 6 位动态验证码或恢复码"})
					return
				}
			}
			cfg := g.Config()
			if result == nil && cfg != nil && cfg.LDAP.Enabled && password != "" && loginUser != "" {
				if lid, lerr := AuthenticateLDAP(cfg.LDAP, loginUser, password); lerr == nil {
					if g.Auth != nil {
						result = g.Auth.IssueExternalSession(lid.Username, lid.Role, lid.Org, nil)
					}
					if result != nil {
						loginVia = "ldap"
					}
				} else if g.Logger != nil {
					g.Logger.Admin(fmt.Sprintf("[登录] LDAP 认证失败（%s）：%v", loginUser, lerr))
				}
			}
			if result == nil {
				g.LoginGuard.Fail(loginIP, loginUser)
				auditEvent(g, r, loginUser, "", "login", loginUser, "用户名或密码错误", false)
				sendJSON(w, 401, map[string]any{"ok": false, "error": "用户名或密码错误"})
				return
			}
			g.LoginGuard.Success(loginIP, loginUser)
			if g.Auth != nil {
				g.Auth.SetSessionMeta(result.Token, loginIP, r.UserAgent())
			}
			auditEventOrg(g, r, result.Org, result.Username, result.Role, "login", result.Username, loginVia, true)
			setSessionCookie(w, r, result.Token, result.ExpiresAt)
			if g.Logger != nil {
				g.Logger.Admin(fmt.Sprintf("[登录] 用户「%s」登录成功（%s，%s）", result.Username, result.Role, loginVia))
			}
			sendJSON(w, 200, map[string]any{
				"ok": true, "token": result.Token, "username": result.Username, "role": result.Role, "org": result.Org,
				"roleLabel": result.RoleLabel, "expiresAt": result.ExpiresAt, "ttlMs": result.TTLMs, "via": loginVia,
				"mfaEnrollmentRequired": result.MFAEnrollmentRequired,
			})
			return
		case pathname == "/api/auth/change-password" && method == http.MethodPost:
			if !isAdmin {
				sendJSON(w, 401, map[string]any{"ok": false, "error": "需要管理员或超级用户登录后修改密码"})
				return
			}
			body, err := readJSONBody(r, 16*1024)
			if err != nil {
				he := err.(*apiHTTPError)
				sendJSON(w, he.status, map[string]any{"ok": false, "error": he.message})
				return
			}
			oldPassword, newPassword := "", ""
			if m, ok := body.(map[string]any); ok {
				oldPassword, _ = m["oldPassword"].(string)
				newPassword, _ = m["newPassword"].(string)
			}
			res := PasswordChangeResult{Status: 400, Error: "用户权限模块未初始化"}
			if g.Auth != nil {
				res = g.Auth.ChangePassword(identity, oldPassword, newPassword)
			}
			if !res.OK {
				auditEvent(g, r, identity.Username, identity.Role, "change_password", identity.Username, res.Code+": "+res.Error, false)
				payload := map[string]any{"ok": false, "error": res.Error, "code": res.Code}
				if len(res.Errors) > 0 {
					payload["errors"] = res.Errors
				}
				status := res.Status
				if status == 0 {
					status = 400
				}
				sendJSON(w, status, payload)
				return
			}
			if g.Auth != nil {
				g.Auth.SetSessionMeta(res.Token, util.GetClientIP(r.RemoteAddr, r.Header), r.UserAgent())
			}
			auditEvent(g, r, res.Username, res.Role, "change_password", res.Username, "", true)
			g.broadcastClusterStateMaybe()
			if g.Logger != nil {
				g.Logger.Admin(fmt.Sprintf("[登录] 用户「%s」修改密码成功", res.Username))
			}
			sendJSON(w, 200, map[string]any{
				"ok": true, "token": res.Token, "username": res.Username, "role": res.Role,
				"roleLabel": res.RoleLabel, "expiresAt": res.ExpiresAt, "ttlMs": res.TTLMs, "message": res.Message,
			})
			return
		case pathname == "/api/auth/logout" && method == http.MethodPost:
			logoutTok := extractAuthToken(r)
			if g.Auth != nil {
				g.Auth.Logout(logoutTok)
			}
			if g.Cluster != nil {
				g.Cluster.BroadcastRevocation(logoutTok)
			}
			if identity.Username != "" {
				auditEvent(g, r, identity.Username, identity.Role, "logout", identity.Username, "", true)
			}
			clearSessionCookie(w, r)
			sendJSON(w, 200, map[string]any{"ok": true})
			return
		case pathname == "/api/auth/session" && method == http.MethodGet:
			cfg := g.Config()
			oidcEnabled := g.OIDCClient() != nil
			ldapEnabled := cfg != nil && cfg.LDAP.Enabled
			if g.Auth != nil {
				info := g.Auth.SessionInfo(identity)
				info["oidcEnabled"] = oidcEnabled
				info["ldapEnabled"] = ldapEnabled
				sendJSON(w, 200, info)
			} else {
				sendJSON(w, 200, map[string]any{"ok": true, "authenticated": false, "role": RoleViewer, "canEdit": false, "canEditSuper": false, "oidcEnabled": oidcEnabled, "ldapEnabled": ldapEnabled})
			}
			return
		case pathname == "/api/overview" && method == http.MethodGet:
			sendJSON(w, 200, g.buildSnapshot())
			return
		case pathname == "/api/config" && method == http.MethodGet:
			cfg := g.Config()
			meta := map[string]any{
				"version": util.Version, "role": role, "username": identity.Username, "org": identity.Org,
				"authenticated": identity.Authenticated, "canEdit": isAdmin, "canEditSuper": isSuperuser,
				"mfaEnrollmentRequired": identity.MFAEnrollmentRequired,
				"authEnabled":           g.Auth != nil && !g.Auth.disabled,
				"adminAuth":             g.AdminToken != "",
				"requireApiKey":         cfg != nil && cfg.APIKeys.RequireForInference,
				"oidcEnabled":           g.OIDCClient() != nil,
				"ldapEnabled":           cfg != nil && cfg.LDAP.Enabled,
				"permissions":           effectivePermissions(identity),
			}
			if isAdmin {
				meta["configPath"] = g.ConfigPath
				meta["dataDir"] = g.DataDir
			}
			sendJSON(w, 200, map[string]any{
				"ok": true, "config": buildConfigForRole(cfg, role), "revision": g.Revision(),
				"presets": buildPresets(), "meta": meta,
			})
			return
		case pathname == "/api/config" && (method == http.MethodPut || method == http.MethodPost):
			if denyAdmin() {
				return
			}
			body, err := readJSONBody(r, 4*1024*1024)
			if err != nil {
				he := err.(*apiHTTPError)
				sendJSON(w, he.status, map[string]any{"ok": false, "error": he.message})
				return
			}
			raw := body
			if m, ok := body.(map[string]any); ok {
				if v, exists := m["config"]; exists {
					raw = v
				}
			}
			if !isSuperuser {
				rawMap, ok := raw.(map[string]any)
				if !ok {
					sendJSON(w, 400, map[string]any{"ok": false, "error": "配置根节点必须是 JSON 对象"})
					return
				}
				currentFull := buildConfigForRole(g.Config(), RoleSuperuser)
				for _, key := range superuserOnlyConfigKeys {
					if val, exists := rawMap[key]; exists {
						if canonicalJSON(val) != canonicalJSON(currentFull[key]) {
							sendJSON(w, 403, map[string]any{"ok": false, "error": fmt.Sprintf("需要超级用户权限修改「%s」配置", key)})
							return
						}
					}
				}
				merged := map[string]any{}
				for k, v := range rawMap {
					merged[k] = v
				}
				for _, key := range superuserOnlyConfigKeys {
					merged[key] = currentFull[key]
				}
				raw = merged
			}
			// config.json 的 auth 块仅通过配置文件 + 重启维护；HTTP 接口保存配置时始终保留服务端当前值，
			// 防止页面/导入的脱敏配置把真实登录密码覆盖为空。
			if rawMap, ok := raw.(map[string]any); ok {
				if cur := g.Config(); cur != nil && cur.Auth != nil {
					b, _ := json.Marshal(cur.Auth)
					var am map[string]any
					if err := json.Unmarshal(b, &am); err == nil {
						rawMap["auth"] = am
					}
				} else {
					delete(rawMap, "auth")
				}
				raw = rawMap
			}
			cfg, err := g.UpdateConfig(raw)
			if err != nil {
				auditEvent(g, r, identity.Username, identity.Role, "config_update", "config", err.Error(), false)
				if ce, ok := err.(*config.ConfigError); ok {
					sendJSON(w, 400, map[string]any{"ok": false, "error": ce.Error(), "errors": ce.Errors})
				} else {
					if g.Logger != nil {
						g.Logger.Admin("[配置] 保存失败：" + err.Error())
					}
					sendJSON(w, 500, map[string]any{"ok": false, "error": "保存配置失败：" + err.Error()})
				}
				return
			}
			auditEvent(g, r, identity.Username, identity.Role, "config_update", "config", fmt.Sprintf("revision=%d", g.Revision()), true)
			g.broadcastClusterStateMaybe()
			sendJSON(w, 200, map[string]any{
				"ok": true, "config": buildConfigForRole(cfg, role), "revision": g.Revision(), "message": "配置已保存并热生效",
			})
			return
		case pathname == "/api/datasources/test" && method == http.MethodPost:
			if denyAdmin() {
				return
			}
			body, err := readJSONBody(r, 512*1024)
			if err != nil {
				he := err.(*apiHTTPError)
				sendJSON(w, he.status, map[string]any{"ok": false, "error": he.message})
				return
			}
			var raw any = body
			if m, ok := body.(map[string]any); ok {
				if v, exists := m["datasource"]; exists {
					raw = v
				}
			}
			dsMap := map[string]any{}
			if m, ok := raw.(map[string]any); ok {
				for k, v := range m {
					dsMap[k] = v
				}
			}
			if s, _ := dsMap["id"].(string); strings.TrimSpace(s) == "" {
				dsMap["id"] = "test-source"
			}
			if s, _ := dsMap["name"].(string); strings.TrimSpace(s) == "" {
				dsMap["name"] = "test-source"
			}
			mini, nerr := config.NormalizeConfig(map[string]any{"datasources": []any{dsMap}})
			if nerr != nil {
				if ce, ok := nerr.(*config.ConfigError); ok {
					sendJSON(w, 400, map[string]any{"ok": false, "error": ce.Error(), "errors": ce.Errors})
				} else {
					sendJSON(w, 400, map[string]any{"ok": false, "error": nerr.Error()})
				}
				return
			}
			ds := mini.Datasources[0]
			timeoutMs := ds.TimeoutMs
			if timeoutMs == 0 {
				timeoutMs = 3000
			}
			if timeoutMs < 1000 {
				timeoutMs = 1000
			}
			if timeoutMs > 10000 {
				timeoutMs = 10000
			}
			result := prom.TestDatasource(r.Context(), g.datasourceSpec(&ds), timeoutMs)
			okRes, _ := result["ok"].(bool)
			target := ds.Name
			if target == "" {
				target = ds.ID
			}
			detail := fmt.Sprintf("url=%s", ds.URL)
			if !okRes {
				detail = fmt.Sprint(result["error"])
			}
			auditEvent(g, r, identity.Username, role, "datasource_test", target, detail, okRes)
			sendJSON(w, 200, result)
			return
		case pathname == "/api/upstreams/test" && method == http.MethodPost:
			if denyAdmin() {
				return
			}
			body, err := readJSONBody(r, 64*1024)
			if err != nil {
				he := err.(*apiHTTPError)
				sendJSON(w, he.status, map[string]any{"ok": false, "error": he.message})
				return
			}
			baseURL, apiKey := "", ""
			if m, ok := body.(map[string]any); ok {
				if s, ok := m["baseUrl"].(string); ok {
					baseURL = s
				}
				if s, ok := m["apiKey"].(string); ok {
					apiKey = s
				}
			}
			res := testUpstream(baseURL, apiKey, 3000)
			okRes, _ := res["ok"].(bool)
			detail := "baseUrl=" + strings.TrimSpace(baseURL)
			if !okRes {
				detail = fmt.Sprint(res["error"])
			}
			auditEvent(g, r, identity.Username, role, "upstream_test", strings.TrimSpace(baseURL), detail, okRes)
			sendJSON(w, 200, res)
			return
		case strings.HasPrefix(pathname, "/api/reports/"):
			g.handleReportAPI(w, r, pathname, method, identity)
			return
		case pathname == "/api/logs" && method == http.MethodGet:
			q := r.URL.Query()
			limit, _ := strconv.Atoi(q.Get("limit"))
			opts := loggerQueryOptions(q.Get("level"), q.Get("type"), q.Get("model"), q.Get("upstreamId"), q.Get("q"), q.Get("sinceId"), limit)
			sendJSON(w, 200, g.Logger.Query(opts))
			return
		case pathname == "/api/logs/stream" && method == http.MethodGet:
			if !g.Logger.CanSubscribe() {
				sendJSON(w, 503, map[string]any{"ok": false, "error": "实时日志连接数已达上限，请关闭部分看板页面后重试"})
				return
			}
			g.Logger.Subscribe(w, r, 100)
			return
		}
		sendJSON(w, 404, map[string]any{"ok": false, "error": fmt.Sprintf("接口不存在：%s %s", method, pathname)})
		return
	}
	sendJSON(w, 404, map[string]any{"ok": false, "error": fmt.Sprintf("Not Found: %s %s", method, pathname)})
}
