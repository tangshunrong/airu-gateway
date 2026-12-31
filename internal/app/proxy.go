package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/logger"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
	"github.com/tangshunrong/airu-gateway/internal/stats"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

var hopByHop = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-authenticate": true, "proxy-authorization": true,
	"te": true, "trailer": true, "transfer-encoding": true, "upgrade": true,
}

var traceIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func sanitizeTraceID(h http.Header) string {
	v := strings.TrimSpace(h.Get("X-Request-Id"))
	if traceIDRe.MatchString(v) {
		return v
	}
	return util.NewTraceID()
}

func sendJSON(w http.ResponseWriter, status int, obj any, extraHeaders ...map[string]string) {
	if w == nil {
		return
	}
	body, err := json.Marshal(obj)
	if err != nil {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", "no-store")
	for _, m := range extraHeaders {
		for k, v := range m {
			w.Header().Set(k, v)
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func sendOpenAIError(w http.ResponseWriter, status int, message, typ, code string, extraHeaders ...map[string]string) {
	sendJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": message, "type": typ, "param": nil, "code": nullableString(code),
		},
	}, extraHeaders...)
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type passthroughResp struct {
	status  int
	headers http.Header
	body    []byte
}

type proxyResult struct {
	kind                  string // done | retry | aborted | fail
	status                int
	ttftMs                *float64
	clientAborted         bool
	upstreamError         bool
	errorMessage          string
	httpStatus            int
	timeout               bool
	code                  string
	message               string
	passthrough           *passthroughResp
	CompletionTokens      int
	PromptTokens          *int
	CachedTokens          int
	AudioPromptTokens     int
	AudioCompletionTokens int
	UsageEstimated        bool
	fromCache             bool
}

type idleResetReader struct {
	r     io.Reader
	reset func()
}

func (ir *idleResetReader) Read(p []byte) (int, error) {
	n, err := ir.r.Read(p)
	if n > 0 && ir.reset != nil {
		ir.reset()
	}
	return n, err
}

func readLimitedBody(r io.Reader, maxBytes int64) ([]byte, error) {
	var buf bytes.Buffer
	tmp := make([]byte, 32*1024)
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			remain := maxBytes - int64(buf.Len())
			if remain > 0 {
				if int64(n) > remain {
					buf.Write(tmp[:remain])
				} else {
					buf.Write(tmp[:n])
				}
			}
			if int64(buf.Len()) >= maxBytes {
				return buf.Bytes(), nil
			}
		}
		if err != nil {
			if err == io.EOF {
				return buf.Bytes(), nil
			}
			return buf.Bytes(), err
		}
	}
}

func filterResponseHeaders(src http.Header) http.Header {
	out := make(http.Header)
	for k, vals := range src {
		if hopByHop[strings.ToLower(k)] {
			continue
		}
		for _, v := range vals {
			out.Add(k, v)
		}
	}
	return out
}

func (g *Gateway) forwardOnce(r *http.Request, w http.ResponseWriter, rt *scheduler.Runtime, body []byte, rawPath, search, traceID string, attempt int, attemptStart int64, isStream bool, model string, idleOverrideMs float64) proxyResult {
	cfg := g.Config()
	if cfg == nil {
		return proxyResult{kind: "fail", httpStatus: 500, message: "配置未加载"}
	}
	proxyCfg := cfg.Proxy
	g.mu.RLock()
	upCfg := *rt.Cfg
	g.mu.RUnlock()
	targetURL, err := util.BuildUpstreamURL(upCfg.BaseURL, rawPath, search)
	if err != nil {
		return proxyResult{kind: "fail", httpStatus: 502, message: fmt.Sprintf("上游 URL 无效：%v", err)}
	}
	if len(upCfg.Query) > 0 {
		if u, perr := url.Parse(targetURL); perr == nil {
			q := u.Query()
			for k, v := range upCfg.Query {
				q.Set(k, v)
			}
			u.RawQuery = q.Encode()
			targetURL = u.String()
		}
	}
	headers := make(http.Header)
	drop := map[string]bool{
		"host": true, "connection": true, "keep-alive": true, "proxy-connection": true,
		"transfer-encoding": true, "te": true, "trailer": true, "upgrade": true,
		"content-length": true, "accept-encoding": true, "expect": true,
	}
	for k, vals := range r.Header {
		lk := strings.ToLower(k)
		if drop[lk] {
			continue
		}
		for _, v := range vals {
			headers.Add(k, v)
		}
	}
	headers.Set("Content-Length", strconv.Itoa(len(body)))
	headers.Set("Accept-Encoding", "identity")
	// 网关签发的 API Key 默认不转发给上游，避免密钥泄露到上游日志；
	// 如上游需要客户端原始凭据，可设置 apiKeys.forwardClientKey=true。
	if tok, _ := r.Context().Value(apiKeyCtxKey{}).(string); tok != "" && !cfg.APIKeys.ForwardClientKey {
		if strings.EqualFold(strings.TrimSpace(headers.Get("Authorization")), "Bearer "+tok) {
			headers.Del("Authorization")
		}
		for _, hk := range []string{"x-api-key", "api-key"} {
			if strings.TrimSpace(headers.Get(hk)) == tok {
				headers.Del(hk)
			}
		}
	}
	keyRec, hasKeyRec := r.Context().Value(apiKeyRecordCtxKey{}).(APIKeyRecord)
	awsSigned := upCfg.AWSSigV4 != nil && upCfg.AWSSigV4.Enabled
	if !awsSigned {
		if hasKeyRec {
			if tenantCred := strings.TrimSpace(keyRec.UpstreamCredentials[upCfg.ID]); tenantCred != "" {
				setUpstreamCredential(headers, &upCfg, tenantCred)
			} else if upCfg.OAuth != nil && upCfg.OAuth.Enabled {
				token, oerr := g.upstreamOAuthToken(r.Context(), &upCfg)
				if oerr != nil {
					return proxyResult{kind: "fail", httpStatus: 502, message: oerr.Error()}
				}
				headers.Set("Authorization", "Bearer "+token)
			} else if upCfg.APIKey != "" {
				setUpstreamCredential(headers, &upCfg, upCfg.APIKey)
			}
		} else if upCfg.OAuth != nil && upCfg.OAuth.Enabled {
			token, oerr := g.upstreamOAuthToken(r.Context(), &upCfg)
			if oerr != nil {
				return proxyResult{kind: "fail", httpStatus: 502, message: oerr.Error()}
			}
			headers.Set("Authorization", "Bearer "+token)
		} else if upCfg.APIKey != "" {
			setUpstreamCredential(headers, &upCfg, upCfg.APIKey)
		}
	}
	for k, v := range upCfg.Headers {
		if strings.TrimSpace(v) == "" {
			continue
		}
		headers.Set(k, v)
	}
	if headers.Get("X-Request-Id") == "" {
		headers.Set("X-Request-Id", traceID)
	}

	idleTimeoutMs := proxyCfg.UpstreamIdleTimeoutMs
	if idleOverrideMs > 0 {
		idleTimeoutMs = idleOverrideMs
	}
	idleDuration := time.Duration(idleTimeoutMs) * time.Millisecond
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var idleFired atomic.Bool
	idleTimer := time.AfterFunc(idleDuration, func() {
		idleFired.Store(true)
		cancel()
	})
	defer idleTimer.Stop()
	resetIdle := func() {
		if idleDuration > 0 {
			idleTimer.Reset(idleDuration)
		}
	}

	req, err := http.NewRequestWithContext(ctx, r.Method, targetURL, bytes.NewReader(body))
	if err != nil {
		return proxyResult{kind: "fail", httpStatus: 502, message: fmt.Sprintf("创建上游请求失败：%v", err)}
	}
	req.Header = headers
	req.Host = ""
	if upCfg.HostHeader != "" {
		req.Host = upCfg.HostHeader
	}
	if upCfg.AWSSigV4 != nil && upCfg.AWSSigV4.Enabled {
		if serr := signAWSRequest(req, body, upCfg.AWSSigV4, time.Now()); serr != nil {
			return proxyResult{kind: "fail", httpStatus: 502, message: "AWS SigV4 签名失败：" + serr.Error()}
		}
	}
	client := g.getUpstreamClient(rt)
	resp, err := client.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			if isModelTimeout(r) {
				return proxyResult{kind: "timeout", httpStatus: 504, code: "model_timeout", message: "模型请求超过超时上限"}
			}
			return proxyResult{kind: "aborted"}
		}
		if idleFired.Load() {
			msg := fmt.Sprintf("上游 %ds 无响应", int(idleTimeoutMs/1000))
			return proxyResult{kind: "retry", httpStatus: 504, timeout: true, code: "upstream_timeout", message: msg}
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			msg := fmt.Sprintf("连接上游超时（%dms）", int(proxyCfg.ConnectTimeoutMs))
			return proxyResult{kind: "retry", httpStatus: 504, timeout: true, code: "upstream_timeout", message: msg}
		}
		return proxyResult{kind: "retry", httpStatus: 502, code: "upstream_unreachable", message: err.Error()}
	}
	defer resp.Body.Close()
	resetIdle()
	status := resp.StatusCode
	headerTime := float64(time.Now().UnixMilli() - attemptStart)

	retryStatuses := map[int]bool{}
	for _, code := range cfg.Scheduler.RetryOnStatuses {
		retryStatuses[int(code)] = true
	}
	if retryStatuses[status] {
		reader := &idleResetReader{r: resp.Body, reset: resetIdle}
		bodyBytes, readErr := readLimitedBody(reader, 1024*1024)
		if r.Context().Err() != nil {
			if isModelTimeout(r) {
				return proxyResult{kind: "timeout", httpStatus: 504, code: "model_timeout", message: "模型请求超过超时上限"}
			}
			return proxyResult{kind: "aborted"}
		}
		if readErr != nil {
			t := headerTime
			return proxyResult{kind: "retry", httpStatus: status, code: "upstream_status",
				message: fmt.Sprintf("HTTP %d（%v）", status, readErr), ttftMs: &t}
		}
		t := headerTime
		return proxyResult{
			kind: "retry", httpStatus: status, code: "upstream_status",
			message: fmt.Sprintf("HTTP %d", status), ttftMs: &t,
			passthrough: &passthroughResp{status: status, headers: resp.Header.Clone(), body: bodyBytes},
		}
	}
	if r.Context().Err() != nil {
		if isModelTimeout(r) {
			return proxyResult{kind: "timeout", httpStatus: 504, code: "model_timeout", message: "模型请求超过超时上限"}
		}
		return proxyResult{kind: "aborted"}
	}

	outHeaders := filterResponseHeaders(resp.Header)
	outHeaders.Set("X-Gateway-Upstream-Id", rt.ID)
	outHeaders.Set("X-Gateway-Upstream-Name", urlQueryEscape(upCfg.Name))
	outHeaders.Set("X-Gateway-Model", urlQueryEscape(model))
	outHeaders.Set("X-Gateway-Trace-Id", traceID)
	outHeaders.Set("X-Gateway-Attempt", strconv.Itoa(attempt))
	contentType := resp.Header.Get("Content-Type")
	if isStream || strings.Contains(contentType, "text/event-stream") {
		outHeaders.Set("X-Accel-Buffering", "no")
		if outHeaders.Get("Cache-Control") == "" {
			outHeaders.Set("Cache-Control", "no-cache")
		}
	}
	for k, vals := range outHeaders {
		w.Header()[k] = append([]string(nil), vals...)
	}
	w.WriteHeader(status)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	reader := &idleResetReader{r: resp.Body, reset: resetIdle}
	buf := make([]byte, 32*1024)
	obs := newUsageObserver(isStream || strings.Contains(contentType, "text/event-stream"))
	var ttft *float64
	var streamErr error
	clientAborted := false
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			if ttft == nil {
				v := float64(time.Now().UnixMilli() - attemptStart)
				ttft = &v
			}
			obs.Feed(buf[:n])
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				clientAborted = true
				cancel()
				break
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			if r.Context().Err() != nil {
				if isModelTimeout(r) {
					streamErr = context.DeadlineExceeded
				} else {
					clientAborted = true
				}
			} else {
				streamErr = readErr
			}
			break
		}
	}
	if r.Context().Err() != nil && !clientAborted && streamErr == nil {
		if isModelTimeout(r) {
			streamErr = context.DeadlineExceeded
		} else {
			clientAborted = true
		}
	}
	usage := obs.Finish()
	if clientAborted {
		return proxyResult{kind: "done", status: status, ttftMs: ttft, clientAborted: true, CompletionTokens: usage.CompletionTokens,
			PromptTokens: usage.PromptTokens, CachedTokens: usage.CachedTokens, AudioPromptTokens: usage.AudioPromptTokens, AudioCompletionTokens: usage.AudioCompletionTokens, UsageEstimated: usage.Estimated}
	}
	if streamErr != nil {
		return proxyResult{kind: "done", status: status, ttftMs: ttft, upstreamError: true, errorMessage: streamErr.Error(), CompletionTokens: usage.CompletionTokens,
			PromptTokens: usage.PromptTokens, CachedTokens: usage.CachedTokens, AudioPromptTokens: usage.AudioPromptTokens, AudioCompletionTokens: usage.AudioCompletionTokens, UsageEstimated: usage.Estimated}
	}
	return proxyResult{kind: "done", status: status, ttftMs: ttft, CompletionTokens: usage.CompletionTokens,
		PromptTokens: usage.PromptTokens, CachedTokens: usage.CachedTokens, AudioPromptTokens: usage.AudioPromptTokens, AudioCompletionTokens: usage.AudioCompletionTokens, UsageEstimated: usage.Estimated}
}

func isModelTimeout(r *http.Request) bool {
	return r != nil && errors.Is(r.Context().Err(), context.DeadlineExceeded)
}

func sendModelTimeoutError(w http.ResponseWriter) {
	sendOpenAIError(w, 504, "模型请求超过超时上限（requestTimeoutMs）", "api_error", "model_timeout")
}

func urlQueryEscape(s string) string {
	// 与 encodeURIComponent 语义接近即可
	var b strings.Builder
	for _, r := range []byte(s) {
		c := r
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '!' || c == '~' || c == '*' || c == '\'' || c == '(' || c == ')' {
			b.WriteByte(c)
		} else {
			b.WriteString(fmt.Sprintf("%%%02X", c))
		}
	}
	return b.String()
}

func (g *Gateway) markFailure(rt *scheduler.Runtime, message string, cfg *config.Config, clientIP string) {
	now := time.Now().UnixMilli()
	g.mu.Lock()
	rt.ConsecutiveFailures++
	rt.LastError = message
	if rt.LastError == "" {
		rt.LastError = "上游请求失败"
	}
	rt.LastErrorAt = now
	if cfg.Scheduler.FailureCooldownMs > 0 && !cfg.Scheduler.SmartRouting.OutlierEnabled {
		rt.CooldownUntil = now + int64(cfg.Scheduler.FailureCooldownMs)
	}
	shouldLog := rt.ConsecutiveFailures == 1
	name := rt.Cfg.Name
	errText := rt.LastError
	g.mu.Unlock()
	var ipExtra map[string]any
	if clientIP != "" {
		ipExtra = map[string]any{"ip": clientIP}
	}
	if shouldLog {
		g.Logger.Proxy("warn", fmt.Sprintf("[熔断] 实例「%s」请求失败：%s，进入 %dms 冷却", name, errText, int64(cfg.Scheduler.FailureCooldownMs)), ipExtra)
	}
	if g.Pool != nil {
		if before, after, changed := g.Pool.OnFailure(rt); changed {
			g.Logger.Proxy("warn", fmt.Sprintf("[连接池] 实例「%s」动态并发上限 %d → %d（请求失败/超时）", name, before, after), ipExtra)
		}
	}
}

func (g *Gateway) markHealthy(rt *scheduler.Runtime) {
	now := time.Now().UnixMilli()
	g.mu.Lock()
	wasFailing := rt.ConsecutiveFailures > 0 || (rt.CooldownUntil > 0 && rt.CooldownUntil > now)
	rt.ConsecutiveFailures = 0
	rt.CooldownUntil = 0
	rt.OutlierUntil = 0
	name := rt.Cfg.Name
	g.mu.Unlock()
	if wasFailing {
		g.Logger.Proxy("info", fmt.Sprintf("[熔断] 实例「%s」已恢复，退出冷却", name))
	}
}

func (g *Gateway) handleProxyRequest(w http.ResponseWriter, r *http.Request, rawPath, search string, portCtx listenerCtx) {
	cfg := g.Config()
	if cfg == nil {
		sendOpenAIError(w, 500, "网关配置未加载", "api_error", "internal_error")
		return
	}
	traceID := sanitizeTraceID(r.Header)
	clientIP := util.GetClientIP(r.RemoteAddr, r.Header)
	var span *Span
	if g.Tracer != nil {
		span = g.Tracer.StartSpan(r, "inference "+r.Method)
		if span != nil {
			defer span.End()
			span.SetAttribute("http.request.method", r.Method)
			span.SetAttribute("url.path", r.URL.Path)
			span.SetAttribute("gateway.request_id", traceID)
		}
	}
	maxBody := int64(cfg.Proxy.MaxBodyBytes)
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		if r.Context().Err() != nil {
			g.Logger.Proxy("info", fmt.Sprintf("[请求] [%s] 客户端在上传请求体时断开", traceID), map[string]any{"ip": clientIP})
		} else {
			g.Logger.Proxy("warn", fmt.Sprintf("[请求] [%s] 读取请求体失败：%v", traceID, err), map[string]any{"ip": clientIP})
			sendOpenAIError(w, 400, "读取请求体失败", "invalid_request_error", "bad_request")
		}
		return
	}
	if int64(len(body)) > maxBody {
		g.Logger.Proxy("warn", fmt.Sprintf("[请求] [%s] 请求体超过上限 %d 字节，返回 413", traceID, maxBody), map[string]any{"ip": clientIP})
		sendOpenAIError(w, 413, fmt.Sprintf("请求体超过网关上限（%d 字节）", maxBody), "invalid_request_error", "request_too_large", map[string]string{"Connection": "close"})
		return
	}
	info := analyzeRequest(body)
	if info.Model == "" {
		sendOpenAIError(w, 400, "请求体 JSON 中缺少 model 字段", "invalid_request_error", "missing_model")
		return
	}
	keyRec, hasKeyRec := r.Context().Value(apiKeyRecordCtxKey{}).(APIKeyRecord)
	reqOrg := ""
	if hasKeyRec {
		reqOrg = resolveKeyOrg(cfg, keyRec)
		keyRec.Org = reqOrg
	}
	explicitRoute := resolveModelRoute(cfg, info.Model)
	route := explicitRoute
	if route != nil && route.Org != "" && route.Org != reqOrg {
		// An explicit route owned by another org is invisible to this identity; allow discovery
		// (scoped to upstreams visible to reqOrg) to resolve the same model name if advertised.
		route = nil
	}
	if route == nil && cfg.ModelDiscovery.Enabled && cfg.ModelDiscovery.AutoRoute && g.modelDisc != nil {
		if ids := g.modelDisc.UpstreamsForModel(info.Model, reqOrg); len(ids) > 0 {
			route = &config.ModelRoute{Name: info.Model, Enabled: true, Upstreams: ids}
		}
	}
	if route == nil {
		if span != nil {
			span.SetStatus(2, "model_not_found")
			span.SetAttribute("http.response.status_code", 404)
		}
		sendOpenAIError(w, 404, fmt.Sprintf("模型「%s」未在网关中配置，请检查 /v1/models 或联系管理员", info.Model), "invalid_request_error", "model_not_found")
		return
	}
	if span != nil {
		span.SetAttribute("gen_ai.request.model", route.Name)
		span.SetAttribute("gateway.stream", info.Stream)
	}
	if !route.Enabled {
		sendOpenAIError(w, 404, fmt.Sprintf("模型「%s」已停用", info.Model), "invalid_request_error", "model_disabled")
		return
	}
	busy := g.timeScheduleBusy(cfg)
	if hasKeyRec {
		allowed, offPeakOnly := apiKeyRouteAccess(keyRec, route, info.Model, busy)
		if !allowed {
			code := "model_not_allowed"
			msg := fmt.Sprintf("当前 API Key 不允许访问模型「%s」", route.Name)
			logMsg := fmt.Sprintf("[API Key] [%s] Key「%s」不允许访问模型「%s」", traceID, keyRec.Name, route.Name)
			if offPeakOnly {
				code = "model_offpeak_only"
				msg = fmt.Sprintf("当前为忙时，API Key「%s」仅可在闲时访问模型「%s」", keyRec.Name, route.Name)
				logMsg = fmt.Sprintf("[忙闲时] [%s] Key「%s」在忙时访问仅闲时模型「%s」被拒绝", traceID, keyRec.Name, route.Name)
			}
			if span != nil {
				span.SetAttribute("http.response.status_code", 403)
				span.SetAttribute("gateway.error_code", code)
				span.SetStatus(2, code)
			}
			g.Logger.Proxy("warn", logMsg, map[string]any{"ip": clientIP, "keyId": keyRec.ID, "busy": busy})
			sendOpenAIError(w, 403, msg, "invalid_request_error", code)
			return
		}
	}
	// Model-side tokenSchedule: restrict which API keys (tokens) may use this model, and
	// which may only use it off-peak. Reuses model_not_allowed/model_offpeak_only codes.
	if tokAllowed, tokOffPeakOnly := modelTokenAccess(route, keyRec.ID, keyRec.Name, hasKeyRec, busy); !tokAllowed {
		tokenName := keyRec.Name
		if !hasKeyRec || tokenName == "" {
			tokenName = "anonymous"
		}
		code := "model_not_allowed"
		msg := fmt.Sprintf("模型「%s」未授权当前 Token 访问，请联系管理员将 Token（API Key ID 或名称）加入该模型的全时段或闲时访问列表", route.Name)
		logMsg := fmt.Sprintf("[API Key] [%s] Key「%s」不允许访问模型「%s」", traceID, tokenName, route.Name)
		if tokOffPeakOnly {
			code = "model_offpeak_only"
			msg = fmt.Sprintf("当前为忙时，模型「%s」仅允许指定 Token 在闲时访问", route.Name)
			logMsg = fmt.Sprintf("[忙闲时] [%s] Key「%s」在忙时访问仅闲时模型「%s」被拒绝", traceID, tokenName, route.Name)
		}
		if span != nil {
			span.SetAttribute("http.response.status_code", 403)
			span.SetAttribute("gateway.error_code", code)
			span.SetStatus(2, code)
		}
		g.Logger.Proxy("warn", logMsg, map[string]any{"ip": clientIP, "keyId": keyRec.ID, "busy": busy})
		sendOpenAIError(w, 403, msg, "invalid_request_error", code)
		return
	}
	var allowedModels []string
	if len(portCtx.Models) > 0 {
		allowedModels = portCtx.Models
	}
	portAllowsRoute := func() bool {
		if allowedModels == nil {
			return true
		}
		if contains(allowedModels, route.Name) || contains(allowedModels, info.Model) {
			return true
		}
		for _, a := range route.Aliases {
			if contains(allowedModels, a) {
				return true
			}
		}
		return false
	}()
	if allowedModels != nil && !portAllowsRoute {
		portLabel := ""
		if portCtx.Port > 0 {
			portLabel = fmt.Sprintf(" %d", portCtx.Port)
		}
		avail := []string{}
		for _, m := range cfg.Models {
			if m.Enabled && contains(allowedModels, m.Name) {
				avail = append(avail, m.Name)
			}
		}
		availText := ""
		if len(avail) > 0 {
			availText = "当前端口可用模型：" + strings.Join(avail, "、")
		} else {
			availText = "无"
		}
		g.Logger.Proxy("warn", fmt.Sprintf("[路由] [%s] 模型「%s」未在当前端口%s开放（当前端口可用模型：%s）", traceID, info.Model, portLabel, availText), map[string]any{"ip": clientIP})
		msg := fmt.Sprintf("模型「%s」未在当前端口%s开放；请通过该模型对应的监听端口调用", info.Model, portLabel)
		if len(avail) > 0 {
			msg += fmt.Sprintf("（当前端口可用模型：%s）", strings.Join(avail, "、"))
		}
		sendOpenAIError(w, 404, msg, "invalid_request_error", "model_port_mismatch")
		return
	}
	if gb, gi, gblock := g.applyGuardrails(r, body, info, route, traceID, clientIP); gblock != nil {
		if span != nil {
			span.SetAttribute("http.response.status_code", gblock.Status)
			span.SetAttribute("gateway.error_code", gblock.Code)
			span.SetStatus(2, gblock.Code)
		}
		sendOpenAIError(w, gblock.Status, gblock.Message, "invalid_request_error", gblock.Code)
		return
	} else {
		body, info = gb, gi
	}
	rawBody := body
	rawInfo := info
	if newBody, newInfo, changed := buildRouteBody(body, info, route, ""); changed {
		body, info = newBody, newInfo
	}
	chain := resolveFallbackChain(cfg, route)
	candidates := make([]*scheduler.Runtime, 0)
	candidateRoute := map[string]*config.ModelRoute{}
	candidateTier := map[string]int{}
	g.mu.RLock()
	canaryKey := canaryStickyValue(route, r, keyRec, hasKeyRec, clientIP, traceID)
	for chainTier, rte := range chain {
		ids := selectRouteUpstreams(rte, r, keyRec, hasKeyRec)
		ids = applyCanaryRouteKey(rte, ids, canaryKey)
		ids = selectCostRoutingUpstreams(rte, ids, info)
		for _, id := range ids {
			rt := g.runtimes[id]
			if rt == nil || rt.Cfg == nil || !rt.Cfg.Enabled {
				continue
			}
			// Tenant isolation defense-in-depth: never route an org identity to another org's upstream or vice versa.
			if rt.Cfg.Org != "" && rt.Cfg.Org != reqOrg {
				continue
			}
			if _, exists := candidateRoute[rt.ID]; exists {
				continue
			}
			regionIdx := regionTierIndex(rte.Regions, rt.Cfg.Region)
			candidateRoute[rt.ID] = rte
			candidateTier[rt.ID] = chainTier*100 + regionIdx
			candidates = append(candidates, rt)
		}
	}
	g.mu.RUnlock()
	if len(candidates) == 0 {
		g.Logger.Proxy("error", fmt.Sprintf("[路由] [%s] model=%s 没有可用的上游实例", traceID, route.Name), map[string]any{"ip": clientIP})
		sendOpenAIError(w, 503, fmt.Sprintf("模型「%s」当前没有可用的上游实例", info.Model), "api_error", "no_upstream")
		return
	}
	if nb, ni, hblock := g.preRequestHook(r, body, info, route, traceID, clientIP, keyRec, hasKeyRec); hblock != nil {
		if span != nil {
			span.SetAttribute("http.response.status_code", hblock.Status)
			span.SetAttribute("gateway.error_code", hblock.Code)
			span.SetStatus(2, hblock.Code)
		}
		sendOpenAIError(w, hblock.Status, hblock.Message, "api_error", hblock.Code)
		return
	} else if len(nb) > 0 && string(nb) != string(body) {
		body, info = nb, ni
		rawBody, rawInfo = nb, ni
	}
	// VIP 优先放行标记（按 VIP token 列表匹配请求头；不打印 token 原文）
	isVip := false
	if g.VIP != nil {
		isVip = g.VIP.Match(r.Header)
	}
	// 低优先级 IP 段标记（按客户端 IP 匹配；VIP 请求始终按 VIP 处理，不降级）
	isLowPriority := false
	if !isVip && g.LowPriority != nil {
		isLowPriority = g.LowPriority.Match(clientIP)
	}

	// Per-model concurrency cap (across all upstreams of this model).
	if route.MaxConcurrency != nil && *route.MaxConcurrency > 0 {
		limit := int(*route.MaxConcurrency)
		if !g.tryAcquireModelConcurrency(route.Name, limit) {
			if g.Metrics != nil {
				g.Metrics.IncRateLimited("model_concurrency_exceeded", "model")
			}
			if span != nil {
				span.SetAttribute("http.response.status_code", 429)
				span.SetAttribute("gateway.error_code", "model_concurrency_exceeded")
				span.SetStatus(2, "model_concurrency_exceeded")
			}
			g.Logger.Proxy("warn", fmt.Sprintf("[模型并发] [%s] 模型=%s 并发超限（上限 %d，当前活跃 %d）", traceID, route.Name, limit, g.modelConcurrencyActive(route.Name)),
				map[string]any{"ip": clientIP, "model": route.Name})
			sendOpenAIError(w, 429, fmt.Sprintf("模型「%s」并发已达上限 %d，请稍后重试", route.Name, limit), "rate_limit_error", "model_concurrency_exceeded", map[string]string{"Retry-After": "1"})
			return
		}
		defer g.releaseModelConcurrency(route.Name)
	}
	idleOverrideMs := 0.0
	if route.IdleTimeoutMs != nil && *route.IdleTimeoutMs > 0 {
		idleOverrideMs = *route.IdleTimeoutMs
	}
	if route.RequestTimeoutMs != nil && *route.RequestTimeoutMs > 0 {
		timeoutCtx, timeoutCancel := context.WithTimeout(r.Context(), time.Duration(*route.RequestTimeoutMs)*time.Millisecond)
		defer timeoutCancel()
		r = r.WithContext(timeoutCtx)
	}

	// 限流与限额（按请求头 key / 全局：RPM、TPM、并发；单请求输入/输出 Token 上限）
	// Spend budgets (per-key lifetime/daily/monthly + team + org daily/monthly; independent of rateLimit.enabled; VIP does not bypass).
	if hasKeyRec {
		code, msg := "", ""
		keySpendTotal, keySpendDaily, keySpendMonthly := keyRec.CostUsd, keyRec.DailyCostUsd, keyRec.MonthlyCostUsd
		teamDaily, teamMonthly := 0.0, 0.0
		orgDaily, orgMonthly := 0.0, 0.0
		nowBudget := time.Now().UnixMilli()
		keyOrg := keyRec.Org
		if cfg != nil {
			for _, tm := range cfg.Teams {
				if tm.Name == keyRec.Team && keyOrg == "" {
					keyOrg = tm.Org
				}
			}
		}
		distributedSpendOK := false
		if ds := g.Distributed(); ds != nil {
			if snap, derr := ds.Spend(keyRec.ID, keyRec.Team, keyOrg, nowBudget); derr == nil {
				distributedSpendOK = true
				keySpendTotal, keySpendDaily, keySpendMonthly = snap.KeyTotal, snap.KeyDaily, snap.KeyMonthly
				teamDaily, teamMonthly = snap.TeamDaily, snap.TeamMonth
				orgDaily, orgMonthly = snap.OrgDaily, snap.OrgMonth
			}
		}
		if keyRec.RateLimit != nil {
			if keyRec.RateLimit.BudgetUsd != nil && *keyRec.RateLimit.BudgetUsd > 0 && keySpendTotal >= *keyRec.RateLimit.BudgetUsd {
				code = "budget_exceeded"
				msg = fmt.Sprintf("API Key「%s」累计预算已用尽（已花费 $%.4f / 预算 $%.4f）", keyRec.Name, keySpendTotal, *keyRec.RateLimit.BudgetUsd)
			} else if keyRec.RateLimit.DailyBudgetUsd != nil && *keyRec.RateLimit.DailyBudgetUsd > 0 && keySpendDaily >= *keyRec.RateLimit.DailyBudgetUsd {
				code = "daily_budget_exceeded"
				msg = fmt.Sprintf("API Key「%s」每日预算已用尽（今日已花费 $%.4f / 预算 $%.4f）", keyRec.Name, keySpendDaily, *keyRec.RateLimit.DailyBudgetUsd)
			} else if keyRec.RateLimit.MonthlyBudgetUsd != nil && *keyRec.RateLimit.MonthlyBudgetUsd > 0 && keySpendMonthly >= *keyRec.RateLimit.MonthlyBudgetUsd {
				code = "monthly_budget_exceeded"
				msg = fmt.Sprintf("API Key「%s」每月预算已用尽（本月已花费 $%.4f / 预算 $%.4f）", keyRec.Name, keySpendMonthly, *keyRec.RateLimit.MonthlyBudgetUsd)
			}
		}
		if code == "" && keyRec.Team != "" && cfg != nil && g.APIKeys != nil {
			for _, tm := range cfg.Teams {
				if tm.Name != keyRec.Team {
					continue
				}
				if tm.DailyBudgetUsd > 0 || tm.MonthlyBudgetUsd > 0 {
					daily, monthly := teamDaily, teamMonthly
					if !distributedSpendOK {
						daily, monthly = g.APIKeys.TeamPeriodCost(tm.Name, nowBudget)
					}
					if tm.DailyBudgetUsd > 0 && daily >= tm.DailyBudgetUsd {
						code = "team_budget_exceeded"
						msg = fmt.Sprintf("团队「%s」每日预算已用尽（今日已花费 $%.4f / 预算 $%.4f）", tm.Name, daily, tm.DailyBudgetUsd)
					} else if tm.MonthlyBudgetUsd > 0 && monthly >= tm.MonthlyBudgetUsd {
						code = "team_budget_exceeded"
						msg = fmt.Sprintf("团队「%s」每月预算已用尽（本月已花费 $%.4f / 预算 $%.4f）", tm.Name, monthly, tm.MonthlyBudgetUsd)
					}
				}
				break
			}
		}
		if code == "" && keyOrg != "" && cfg != nil && g.APIKeys != nil {
			for _, org := range cfg.Organizations {
				if org.Name != keyOrg {
					continue
				}
				if org.DailyBudgetUsd > 0 || org.MonthlyBudgetUsd > 0 {
					daily, monthly := orgDaily, orgMonthly
					if !distributedSpendOK {
						daily, monthly = g.APIKeys.OrgPeriodCost(org.Name, nowBudget)
					}
					if org.DailyBudgetUsd > 0 && daily >= org.DailyBudgetUsd {
						code = "org_budget_exceeded"
						msg = fmt.Sprintf("组织「%s」每日预算已用尽（今日已花费 $%.4f / 预算 $%.4f）", org.Name, daily, org.DailyBudgetUsd)
					} else if org.MonthlyBudgetUsd > 0 && monthly >= org.MonthlyBudgetUsd {
						code = "org_budget_exceeded"
						msg = fmt.Sprintf("组织「%s」每月预算已用尽（本月已花费 $%.4f / 预算 $%.4f）", org.Name, monthly, org.MonthlyBudgetUsd)
					}
				}
				break
			}
		}
		if code != "" {
			if g.Metrics != nil {
				g.Metrics.IncRateLimited(code, "budget")
			}
			if span != nil {
				span.SetAttribute("http.response.status_code", 429)
				span.SetAttribute("gateway.error_code", code)
				span.SetStatus(2, code)
			}
			g.Logger.Proxy("warn", fmt.Sprintf("[预算] [%s] %s", traceID, msg), map[string]any{"ip": clientIP, "keyId": keyRec.ID})
			sendOpenAIError(w, 429, msg, "rate_limit_error", code)
			return
		}
	}
	var orgLease *orgRateLease
	orgReleased := false
	if hasKeyRec && keyRec.Org != "" {
		olease, oerr := g.admitOrgRate(keyRec.Org, info, time.Now().UnixMilli(), isVip)
		if oerr != nil {
			if g.Metrics != nil {
				g.Metrics.IncRateLimited(oerr.Code, oerr.Scope)
			}
			if span != nil {
				span.SetAttribute("http.response.status_code", oerr.Status)
				span.SetAttribute("gateway.error_code", oerr.Code)
				span.SetStatus(2, oerr.Code)
			}
			g.Logger.Proxy("warn", fmt.Sprintf("[组织限流] [%s] org=%s 拒绝（%s / %s）：%s", traceID, keyRec.Org, oerr.Code, oerr.Scope, oerr.Message),
				map[string]any{"ip": clientIP, "rateLimitScope": oerr.Scope, "rateLimitCode": oerr.Code, "org": keyRec.Org})
			hdrs := map[string]string{"Retry-After": strconv.Itoa(oerr.RetryAfter)}
			if oerr.Scope != "" {
				hdrs["X-RateLimit-Scope"] = oerr.Scope
			}
			sendOpenAIError(w, oerr.Status, oerr.Message, oerr.Type, oerr.Code, hdrs)
			return
		}
		orgLease = olease
		if orgLease != nil {
			defer func() {
				if !orgReleased {
					orgReleased = true
					g.releaseOrgRate(orgLease, 0, time.Now().UnixMilli())
				}
			}()
		}
	}
	var rlLease *rateLease
	var keyRateOverride *APIKeyRateLimit
	if hasKeyRec {
		keyRateOverride = keyRec.RateLimit
	}
	if g.RateLimiter != nil {
		lease, rerr := g.RateLimiter.AdmitWithVipAndOverride(r.Header, clientIP, info, time.Now().UnixMilli(), isVip, keyRateOverride)
		if rerr != nil {
			if g.Metrics != nil {
				g.Metrics.IncRateLimited(rerr.Code, rerr.Scope)
			}
			if span != nil {
				span.SetAttribute("http.response.status_code", rerr.Status)
				span.SetAttribute("gateway.error_code", rerr.Code)
				span.SetStatus(2, rerr.Code)
			}
			scopePart := ""
			if rerr.Scope != "" {
				scopePart = " / " + rerr.Scope
			}
			g.Logger.Proxy("warn", fmt.Sprintf("[限流] [%s] 模型=%s 拒绝（%s%s）：%s", traceID, route.Name, rerr.Code, scopePart, rerr.Message),
				map[string]any{"ip": clientIP, "rateLimitScope": rerr.Scope, "rateLimitCode": rerr.Code})
			if rerr.Status == 429 {
				hdrs := map[string]string{"Retry-After": strconv.Itoa(rerr.RetryAfter)}
				if rerr.Scope != "" {
					hdrs["X-RateLimit-Scope"] = rerr.Scope
				}
				if rerr.HasLimit {
					hdrs["X-RateLimit-Limit"] = strconv.FormatInt(rerr.Limit, 10)
					hdrs["X-RateLimit-Remaining"] = strconv.FormatInt(rerr.Remaining, 10)
				}
				if rerr.HasReset {
					hdrs["X-RateLimit-Reset"] = strconv.FormatInt(rerr.ResetAt, 10)
				}
				sendOpenAIError(w, rerr.Status, rerr.Message, rerr.Type, rerr.Code, hdrs)
			} else {
				sendOpenAIError(w, rerr.Status, rerr.Message, rerr.Type, rerr.Code)
			}
			return
		}
		rlLease = lease
	}
	sendBody := body

	schedCfg := cfg.Scheduler
	tokens := info.PromptTokens
	isStream := info.Stream
	// 会话亲和键：显式请求头/请求体会话 ID 优先，其次 system + 首条用户消息内容指纹
	affinityKey := DeriveAffinityKey(r.Header, info, route.Name, cfg.Affinity)
	prefixKey := ""
	if schedCfg.PrefixCache.Enabled && g.PrefixCache != nil {
		prefixKey = DerivePrefixKey(info, route.Name, int(schedCfg.PrefixCache.PrefixChars), int(schedCfg.PrefixCache.MinChars))
	}
	startedAt := time.Now().UnixMilli()
	billingRoute := route
	g.Stats.RequestStarted(route.Name, isStream, tokens)

	finished := false
	rateReleased := false
	releaseRate := func(tokensOut int) {
		if rlLease != nil && !rateReleased && g.RateLimiter != nil {
			rateReleased = true
			g.RateLimiter.Release(rlLease, tokensOut, time.Now().UnixMilli())
		}
	}
	finalize := func(rt *scheduler.Runtime, res proxyResult, attempt int) {
		if finished {
			return
		}
		finished = true
		g.Stats.RequestFinished(route.Name, isStream, tokens)
		aborted := res.clientAborted
		status := res.status
		if aborted {
			status = 499
		}
		rawOut := res.CompletionTokens
		if rawOut < 0 {
			rawOut = 0
		}
		tokensOut := 0
		if rawOut > 0 && ((status >= 200 && status < 400) || aborted) {
			tokensOut = rawOut
		}
		releaseRate(tokensOut)
		if orgLease != nil && !orgReleased {
			orgReleased = true
			g.releaseOrgRate(orgLease, tokensOut, time.Now().UnixMilli())
		}
		if hasKeyRec && keyRec.ID != "" && g.APIKeys != nil {
			reqOK := !aborted && !res.upstreamError && status >= 200 && status < 400
			billPromptTokens := tokens
			if res.PromptTokens != nil && *res.PromptTokens >= 0 {
				billPromptTokens = *res.PromptTokens
			}
			cost := 0.0
			var breakdown costBreakdown
			if (reqOK || aborted) && !res.fromCache {
				cost, breakdown = computeRequestCost(billingRoute, billPromptTokens, tokensOut, res.CachedTokens, res.AudioPromptTokens, res.AudioCompletionTokens, info.Images)
			}
			g.APIKeys.RecordUsageDetail(keyRec.ID, billPromptTokens, tokensOut, cost, reqOK)
			if cost > 0 {
				if ds := g.Distributed(); ds != nil {
					keyOrg := keyRec.Org
					if keyOrg == "" && cfg != nil {
						for _, tm := range cfg.Teams {
							if tm.Name == keyRec.Team {
								keyOrg = tm.Org
								break
							}
						}
					}
					_ = ds.AddSpend(keyRec.ID, keyRec.Team, keyOrg, cost, time.Now().UnixMilli())
				}
			}
			if g.ledger != nil && cfg != nil && cfg.Billing.LedgerEnabled {
				keyOrg := keyRec.Org
				for _, tm := range cfg.Teams {
					if tm.Name == keyRec.Team && keyOrg == "" {
						keyOrg = tm.Org
						break
					}
				}
				g.ledger.Add(UsageLedgerRecord{
					Time: time.Now().UnixMilli(), KeyID: keyRec.ID, KeyName: keyRec.Name, Team: keyRec.Team, Org: keyOrg,
					Model: route.Name, Requests: 1, PromptTokens: billPromptTokens, CompletionTokens: tokensOut,
					CachedTokens: res.CachedTokens, AudioPromptTokens: res.AudioPromptTokens, AudioCompletionTokens: res.AudioCompletionTokens,
					Images: info.Images, CostUsd: cost, Breakdown: breakdown, Estimated: res.UsageEstimated,
				})
			}
		}
		var ttft *float64
		if res.ttftMs != nil {
			v := *res.ttftMs
			ttft = &v
		}
		g.Stats.RecordCompletion(stats.CompletionInfo{
			Model: route.Name, Stream: isStream, Status: status,
			TtftMs: ttft, ClientAborted: aborted, UpstreamError: res.upstreamError,
			TokensIn: tokens, TokensOut: tokensOut,
		})
		var ttftVal any
		if ttft != nil {
			ttftVal = *ttft
		}
		var upstreamID, upstreamName string
		if rt != nil {
			upstreamID = rt.ID
			upstreamName = g.runtimeName(rt)
		} else {
			upstreamName = "-"
		}
		_ = ttftVal
		if g.Metrics != nil {
			g.Metrics.ObserveInference(route.Name, upstreamID, status, isStream, time.Duration(time.Now().UnixMilli()-startedAt)*time.Millisecond, ttft)
		}
		if span != nil {
			span.SetAttribute("http.response.status_code", status)
			if upstreamID != "" {
				span.SetAttribute("gateway.upstream.id", upstreamID)
				span.SetAttribute("gateway.upstream.name", upstreamName)
			}
			span.SetAttribute("gateway.attempt", attempt)
			if res.errorMessage != "" {
				span.SetAttribute("gateway.error", res.errorMessage)
			}
			if status >= 400 || res.upstreamError || aborted {
				span.SetStatus(2, res.errorMessage)
			} else {
				span.SetStatus(1, "")
			}
		}
		g.Logger.Done(logger.DoneInfo{
			TraceID: traceID, IP: clientIP, Model: route.Name,
			UpstreamID: upstreamID, UpstreamName: upstreamName,
			Status: status, TtftMs: ttft, TotalMs: float64(time.Now().UnixMilli() - startedAt),
			Stream: isStream, ReqTokens: tokens, Attempt: attempt,
			Retries: maxInt(0, attempt-1), ClientAborted: aborted, UpstreamError: res.upstreamError, Error: res.errorMessage,
		})
	}

	// Optional response cache lookup (opt-in via cache.enabled; SSE replay requires cache.stream=true).
	cacheKey := ""
	heteroCacheBlocked := routeHasHeterogeneousModels(route) && !cfg.Cache.AllowHeterogeneousModels
	if heteroCacheBlocked && cfg.Cache.Enabled && g.Logger != nil {
		g.Logger.Proxy("info", fmt.Sprintf("[缓存] [%s] model=%s 关联多个不同上游模型名，默认跳过响应缓存以避免跨模型混用（可设置 cache.allowHeterogeneousModels=true）", traceID, route.Name), map[string]any{"ip": clientIP})
	}
	if cfg.Cache.Enabled && g.Cache != nil && !heteroCacheBlocked && (!isStream || cfg.Cache.Stream) && r.Method == http.MethodPost &&
		cacheableInferencePath(rawPath) && strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		cc := strings.ToLower(r.Header.Get("Cache-Control"))
		if !strings.Contains(cc, "no-store") && !strings.Contains(cc, "no-cache") {
			keyBody := string(sendBody)
			if cfg.Cache.Normalize {
				keyBody = canonicalCacheBody(sendBody, cfg.Cache.IgnoreFields)
			}
			cacheKey = cacheKeyFor(r, route.Name, keyBody, clientIP)
		}
	}
	cacheKeyID, cacheOrg := "", ""
	if rec, ok := r.Context().Value(apiKeyRecordCtxKey{}).(APIKeyRecord); ok {
		cacheKeyID = rec.ID
		cacheOrg = reqOrg
	}
	writeCacheEntry := func(entry *cacheEntry, cacheStatus string, coalesced bool) {
		for k, vals := range entry.headers {
			w.Header()[k] = append([]string(nil), vals...)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(entry.body)))
		w.Header().Set("X-Gateway-Cache", cacheStatus)
		if coalesced {
			w.Header().Set("X-Gateway-Cache-Coalesced", "true")
		}
		w.Header().Set("X-Gateway-Model", urlQueryEscape(route.Name))
		w.Header().Set("X-Gateway-Trace-Id", traceID)
		w.WriteHeader(entry.status)
		if r.Method != http.MethodHead {
			_, _ = w.Write(entry.body)
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if span != nil {
			span.SetAttribute("gateway.cache.hit", true)
			span.SetStatus(1, "")
		}
		g.Logger.Proxy("info", fmt.Sprintf("[缓存] [%s] model=%s 命中响应缓存（%s）", traceID, route.Name, cacheStatus), map[string]any{"ip": clientIP})
		finalize(nil, proxyResult{status: entry.status, CompletionTokens: entry.completionTokens, fromCache: true}, 1)
	}
	if cacheKey != "" {
		if entry := g.Cache.Get(cacheKey, time.Now().UnixMilli()); entry != nil {
			writeCacheEntry(entry, "HIT", false)
			return
		}
		if cfg.Cache.Semantic.Enabled {
			semText := semanticPromptText(info, sendBody)
			if vec, serr := embedText(r.Context(), cfg.Cache.Semantic, semText); serr == nil {
				scope := cacheKeyFor(r, route.Name, "__semantic_scope__", clientIP)
				modelScope := route.Name + "|" + routeCacheModelScope(route)
				if entry := g.Cache.SemanticLookup(r.Context(), scope, modelScope, vec, semText, time.Now().UnixMilli(), cfg.Cache.Semantic); entry != nil {
					writeCacheEntry(entry, "SEMANTIC", false)
					return
				}
			} else {
				g.Cache.noteSemanticError()
				if g.Logger != nil {
					g.Logger.Proxy("warn", fmt.Sprintf("[语义缓存] [%s] embedding 失败：%v", traceID, serr), map[string]any{"ip": clientIP})
				}
			}
		}
		// Singleflight / anti-stampede for identical non-streaming requests: only one request fills the cache.
		if !isStream {
			leader, fill := g.Cache.beginFill(cacheKey)
			if !leader && fill != nil {
				select {
				case <-fill.done:
				case <-r.Context().Done():
					finalize(nil, proxyResult{clientAborted: true}, 1)
					return
				}
				if entry := g.Cache.Get(cacheKey, time.Now().UnixMilli()); entry != nil {
					g.Cache.noteCoalesced()
					writeCacheEntry(entry, "HIT", true)
					return
				}
			} else if fill != nil {
				defer g.Cache.endFill(cacheKey, fill)
			}
		}
	}

	maxAttempts := int(schedCfg.MaxAttempts)
	if len(chain) > 1 {
		maxAttempts = maxAttempts * len(chain)
		if maxAttempts > 12 {
			maxAttempts = 12
		}
	}
	maxRegions := 1
	for _, rte := range chain {
		if len(rte.Regions) > maxRegions {
			maxRegions = len(rte.Regions)
		}
	}
	if maxRegions > 1 {
		maxAttempts = maxAttempts * maxRegions
		if maxAttempts > 24 {
			maxAttempts = 24
		}
	}
	attempted := map[string]bool{}
	var lastRt *scheduler.Runtime
	var lastResult *proxyResult
	var lastUpstreamLimit string
	hedgeEligible := cfg.Scheduler.Hedging.Enabled && !route.WeightedRouting.Enabled && !isStream && len(candidates) >= 2 && cacheKey == "" &&
		!(cfg.Hooks.Enabled && cfg.Hooks.PostResponse.Enabled) &&
		!(cfg.Guardrails.Moderation.Enabled && cfg.Guardrails.Moderation.CheckOutput)
	hedgeAffinityID, hedgePrefixID := "", ""
	if affinityKey != "" && g.Affinity != nil {
		if pinned := g.Affinity.Get(affinityKey, time.Now().UnixMilli()); pinned != "" {
			for _, c := range candidates {
				if c.ID == pinned {
					hedgeAffinityID = pinned
					break
				}
			}
		}
	}
	if prefixKey != "" && g.PrefixCache != nil {
		if pinned := g.PrefixCache.Get(prefixKey, time.Now().UnixMilli()); pinned != "" {
			for _, c := range candidates {
				if c.ID == pinned {
					hedgePrefixID = pinned
					break
				}
			}
		}
	}
	if hedgeEligible && g.tryHedgedNonStream(w, r, cfg, route, candidates, candidateRoute, candidateTier,
		rawBody, rawInfo, sendBody, info, rawPath, search, tokens, keyRec, hasKeyRec, clientIP, traceID, isVip, isLowPriority, idleOverrideMs,
		affinityKey, prefixKey, hedgeAffinityID, hedgePrefixID,
		func(rt *scheduler.Runtime, rte *config.ModelRoute, res proxyResult, attempt int) {
			billingRoute = rte
			finalize(rt, res, attempt)
		}) {
		return
	}
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if r.Context().Err() != nil {
			if isModelTimeout(r) {
				sendModelTimeoutError(w)
				finalize(lastRt, proxyResult{status: 504, upstreamError: true, errorMessage: "model_timeout"}, maxInt(1, attempt-1))
				return
			}
			res := proxyResult{clientAborted: true}
			finalize(lastRt, res, maxInt(1, attempt-1))
			return
		}
		remaining := make([]*scheduler.Runtime, 0, len(candidates))
		for _, rt := range candidates {
			if !attempted[rt.ID] {
				remaining = append(remaining, rt)
			}
		}
		if len(remaining) == 0 {
			break
		}
		affinityID := ""
		if affinityKey != "" {
			now := time.Now().UnixMilli()
			pinned := g.Affinity.Get(affinityKey, now)
			if pinned != "" {
				for _, c := range remaining {
					if c.ID == pinned {
						affinityID = pinned
						break
					}
				}
			}
		}
		prefixID := ""
		if prefixKey != "" && g.PrefixCache != nil {
			nowMs := time.Now().UnixMilli()
			if pinned := g.PrefixCache.Get(prefixKey, nowMs); pinned != "" {
				for _, c := range remaining {
					if c.ID == pinned {
						prefixID = pinned
						break
					}
				}
			}
		}
		var queueInfo map[string]scheduler.QueueSample
		if cfg.DynamicPool.Enabled && g.Pool != nil {
			queueInfo = g.Pool.QueueSnapshot()
		}
		g.mu.Lock()
		nowMs := time.Now().UnixMilli()
		weightedRT := g.pickWeightedRuntime(remaining, candidateRoute, candidateTier, nowMs)
		var sel *scheduler.Selection
		weightedApplied := false
		if weightedRT != nil {
			sel = g.Scheduler.Select(scheduler.SelectOptions{
				Candidates: []*scheduler.Runtime{weightedRT}, ReqTokens: tokens, Scheduler: schedCfg,
				Now: nowMs, StaleAfterMs: cfg.Collector.StaleAfterMs, QueueInfo: queueInfo, CandidateTier: candidateTier,
			})
			if sel != nil {
				sel.Reason = "weighted"
				sel.PoolKind = "weighted"
				sel.Affinity = false
				sel.PrefixCache = false
				weightedApplied = true
			}
		}
		if sel == nil {
			sel = g.Scheduler.Select(scheduler.SelectOptions{
				Candidates: remaining, ReqTokens: tokens, Scheduler: schedCfg,
				Now: nowMs, StaleAfterMs: cfg.Collector.StaleAfterMs,
				AffinityID: affinityID, PrefixID: prefixID, QueueInfo: queueInfo, CandidateTier: candidateTier,
			})
		}
		if sel == nil {
			g.mu.Unlock()
			break
		}
		rt := sel.RT
		selectedName := rt.Cfg.Name
		attemptRoute := candidateRoute[rt.ID]
		if attemptRoute == nil {
			attemptRoute = route
		}
		billingRoute = attemptRoute
		attempted[rt.ID] = true
		lastRt = rt
		rt.InflightRequests++
		rt.InflightTokens += tokens
		rt.Counters.Attempts++
		rt.Counters.Tokens += int64(tokens)
		g.mu.Unlock()
		if !weightedApplied {
			if affinityKey != "" {
				g.Affinity.Set(affinityKey, rt.ID, time.Now().UnixMilli())
			}
			if prefixKey != "" && g.PrefixCache != nil && !sel.Cooling {
				g.PrefixCache.Set(prefixKey, rt.ID, time.Now().UnixMilli())
			}
		}
		g.Stats.IncAttempt()

		if attemptRoute != route {
			g.Logger.Proxy("warn", fmt.Sprintf("[降级] [%s] 模型 %s 切换/降级到模型 %s（实例 %s），原因=%s", traceID, route.Name, attemptRoute.Name, selectedName, sel.Reason),
				map[string]any{"ip": clientIP, "fallbackModel": attemptRoute.Name, "upstreamId": rt.ID})
		}
		g.Logger.Route(logger.RouteInfo{
			TraceID: traceID, IP: clientIP, Model: route.Name,
			UpstreamID: rt.ID, UpstreamName: selectedName,
			ReqTokens: tokens, Score: sel.Score, Reason: sel.Reason, LongContext: sel.LongContext,
			Attempt: attempt, MaxAttempts: maxAttempts, Stream: isStream, Overloaded: sel.Overloaded,
			Affinity: sel.Affinity || sel.Reason == "affinity", VIP: isVip, LowPriority: isLowPriority,
		})
		attemptStart := time.Now().UnixMilli()
		// 动态连接池：在发往 vLLM 之前申请并发槽位；达到动态上限时按 FIFO 排队等待
		var releasePool func()
		if cfg.DynamicPool.Enabled && g.Pool != nil {
			rel, perr := g.Pool.AcquireWithModel(r.Context(), rt, cfg, attemptRoute.Name, isVip, isLowPriority)
			if perr != nil {
				g.mu.Lock()
				rt.InflightRequests--
				if rt.InflightRequests < 0 {
					rt.InflightRequests = 0
				}
				rt.InflightTokens -= tokens
				if rt.InflightTokens < 0 {
					rt.InflightTokens = 0
				}
				g.mu.Unlock()
				pe, _ := perr.(*PoolError)
				code := "queue_full"
				httpStatus := 503
				if pe != nil {
					if pe.Code != "" {
						code = pe.Code
					}
					if pe.HTTPStatus != 0 {
						httpStatus = pe.HTTPStatus
					}
				}
				if r.Context().Err() != nil || code == "aborted" {
					if isModelTimeout(r) {
						sendModelTimeoutError(w)
						finalize(rt, proxyResult{status: 504, upstreamError: true, errorMessage: "model_timeout"}, attempt)
						return
					}
					res := proxyResult{clientAborted: true}
					finalize(rt, res, attempt)
					return
				}
				errCode := "pool_queue_full"
				if code == "queue_timeout" {
					errCode = "pool_queue_timeout"
					httpStatus = 504
				}
				if g.Metrics != nil {
					g.Metrics.IncPoolFailure(errCode, selectedName)
				}
				msg := perr.Error()
				g.Logger.Proxy("warn", fmt.Sprintf("[连接池] [%s] 实例「%s」%s", traceID, selectedName, msg), map[string]any{"ip": clientIP})
				hasMorePool := false
				for _, c := range candidates {
					if !attempted[c.ID] {
						hasMorePool = true
						break
					}
				}
				if hasMorePool && attempt < maxAttempts && r.Context().Err() == nil {
					g.Stats.IncRetry()
					g.Logger.Retry(logger.RetryInfo{
						TraceID: traceID, IP: clientIP, Model: route.Name, UpstreamID: rt.ID, UpstreamName: g.runtimeName(rt),
						Attempt: attempt, MaxAttempts: maxAttempts, Message: msg,
					})
					continue
				}
				sendOpenAIError(w, httpStatus, fmt.Sprintf("上游实例「%s」%s", g.runtimeName(rt), msg), "api_error", errCode)
				finalize(rt, proxyResult{status: httpStatus, upstreamError: true, errorMessage: msg}, attempt)
				return
			}
			releasePool = rel
		}
		var upLease *upstreamLease
		if g.upstreamLimiter != nil {
			ulease, ureason, uok := g.upstreamLimiter.Admit(rt.Cfg, int64(tokens), time.Now().UnixMilli())
			if !uok {
				if releasePool != nil {
					releasePool()
					releasePool = nil
				}
				g.mu.Lock()
				rt.InflightRequests--
				if rt.InflightRequests < 0 {
					rt.InflightRequests = 0
				}
				rt.InflightTokens -= tokens
				if rt.InflightTokens < 0 {
					rt.InflightTokens = 0
				}
				if rt.Counters.Attempts > 0 {
					rt.Counters.Attempts--
				}
				rt.Counters.Tokens -= int64(tokens)
				g.mu.Unlock()
				lastUpstreamLimit = fmt.Sprintf("上游实例「%s」%s", g.runtimeName(rt), ureason)
				g.Logger.Proxy("warn", fmt.Sprintf("[上游限流] [%s] %s", traceID, lastUpstreamLimit), map[string]any{"ip": clientIP, "upstreamId": rt.ID})
				continue
			}
			upLease = ulease
		}
		postHookActive := cfg.Hooks.Enabled && cfg.Hooks.PostResponse.Enabled
		moderationOutActive := cfg.Guardrails.Moderation.Enabled && cfg.Guardrails.Moderation.CheckOutput && !isStream
		var capWriter *bufferedResponseWriter
		var tee *teeResponseWriter
		outWriter := w
		if cacheKey != "" && isStream {
			tee = &teeResponseWriter{w: w, max: int(cfg.Cache.MaxBodyBytes)}
			outWriter = tee
		} else if cacheKey != "" || (postHookActive && !isStream) || moderationOutActive {
			capWriter = newBufferedResponseWriter()
			outWriter = capWriter
		}
		if tee != nil {
			w.Header().Set("X-Gateway-Cache", "MISS")
		}
		attemptBody := sendBody
		attemptIdle := idleOverrideMs
		if b2, _, changed := buildRouteBody(rawBody, rawInfo, attemptRoute, rt.ID); changed {
			attemptBody = b2
		}
		if attemptRoute != route && attemptRoute.IdleTimeoutMs != nil && *attemptRoute.IdleTimeoutMs > 0 {
			attemptIdle = *attemptRoute.IdleTimeoutMs
		}
		if rt.Cfg.IdleTimeoutMs != nil && *rt.Cfg.IdleTimeoutMs > 0 {
			attemptIdle = *rt.Cfg.IdleTimeoutMs
		}
		attemptCtx := r.Context()
		attemptCancel := func() {}
		if rt.Cfg.RequestTimeoutMs != nil && *rt.Cfg.RequestTimeoutMs > 0 {
			attemptCtx, attemptCancel = context.WithTimeout(attemptCtx, time.Duration(*rt.Cfg.RequestTimeoutMs)*time.Millisecond)
		}
		res := g.forwardOnce(r.WithContext(attemptCtx), outWriter, rt, attemptBody, rawPath, search, traceID, attempt, attemptStart, isStream, route.Name, attemptIdle)
		attemptCancel()
		if capWriter != nil && capWriter.status != 0 && res.kind == "done" && !res.clientAborted && !res.upstreamError &&
			res.status >= 200 && res.status < 300 && postHookActive && !isStream &&
			strings.Contains(strings.ToLower(capWriter.header.Get("Content-Type")), "application/json") {
			newBody, pblock := g.postResponseHook(r, route, traceID, clientIP, rt.ID, g.runtimeName(rt), res.status, capWriter.body)
			if pblock != nil {
				if span != nil {
					span.SetAttribute("http.response.status_code", pblock.Status)
					span.SetAttribute("gateway.error_code", pblock.Code)
					span.SetStatus(2, pblock.Code)
				}
				sendOpenAIError(w, pblock.Status, pblock.Message, "api_error", pblock.Code)
				res.status = pblock.Status
				res.errorMessage = pblock.Code
				capWriter.status = 0 // do not cache or replay the blocked upstream response
			} else if len(newBody) > 0 {
				capWriter.body = newBody
				capWriter.header.Set("Content-Type", "application/json; charset=utf-8")
				capWriter.header.Del("Content-Length")
			}
		}
		if capWriter != nil && capWriter.status != 0 && res.kind == "done" && !res.clientAborted && !res.upstreamError &&
			capWriter.status >= 200 && capWriter.status < 300 && moderationOutActive {
			if mc := g.gatewayModeration(); mc != nil {
				flagged, cats, merr := mc.Check(r.Context(), moderationTextFromResponse(capWriter.body))
				if merr != nil {
					if mc.Config().FailureMode == "closed" {
						if g.Metrics != nil {
							g.Metrics.IncGuardrail("moderation", "block")
						}
						sendOpenAIError(w, 503, "内容审核服务暂不可用，请稍后重试", "api_error", "moderation_unavailable")
						res.status = 503
						res.errorMessage = "moderation_unavailable"
						capWriter.status = 0
					} else if g.Logger != nil {
						g.Logger.Proxy("warn", fmt.Sprintf("[审核] [%s] 输出审核失败（fail-open）：%v", traceID, merr), map[string]any{"ip": clientIP})
					}
				} else if flagged {
					catText := strings.Join(cats, ",")
					if mc.Config().Action == "log" {
						if g.Metrics != nil {
							g.Metrics.IncGuardrail("moderation", "log")
						}
						if g.Logger != nil {
							g.Logger.Proxy("warn", fmt.Sprintf("[审核] [%s] 输出命中审核规则（仅记录）：%s", traceID, catText), map[string]any{"ip": clientIP})
						}
					} else {
						if g.Metrics != nil {
							g.Metrics.IncGuardrail("moderation", "block")
						}
						msg := "模型输出未通过内容安全审核"
						if catText != "" {
							msg += "（" + catText + "）"
						}
						sendOpenAIError(w, 400, msg, "invalid_request_error", "moderation_output_blocked")
						res.status = 400
						res.errorMessage = "moderation_output_blocked"
						capWriter.status = 0
					}
				}
			}
		}
		if tee != nil && cacheKey != "" && res.kind == "done" && attemptRoute == route && !res.clientAborted && !res.upstreamError && res.status >= 200 && res.status < 300 && !tee.overflow && tee.status != 0 {
			hdr := w.Header().Clone()
			if strings.Contains(strings.ToLower(hdr.Get("Content-Type")), "text/event-stream") &&
				!strings.Contains(strings.ToLower(hdr.Get("Cache-Control")), "no-store") {
				hdr.Del("Content-Length")
				g.Cache.Set(cacheKey, &cacheEntry{
					status: tee.status, headers: hdr, body: append([]byte(nil), tee.body...),
					expiresAt: time.Now().UnixMilli() + cacheTTLFor(cfg, route), completionTokens: res.CompletionTokens,
					Model: route.Name, UpstreamID: rt.ID, UpstreamModel: routeUpstreamModelName(attemptRoute, rt.ID),
					KeyID: cacheKeyID, Org: cacheOrg,
				})
				g.storeSemanticCache(r.Context(), r, cfg, route, cacheKey, info, rawBody, clientIP)
			}
		}
		if capWriter != nil && capWriter.status != 0 {
			if res.kind == "done" && cacheKey != "" && attemptRoute == route && !res.clientAborted && !res.upstreamError && res.status >= 200 && res.status < 300 &&
				len(capWriter.body) <= int(cfg.Cache.MaxBodyBytes) &&
				strings.Contains(strings.ToLower(capWriter.header.Get("Content-Type")), "application/json") &&
				!strings.Contains(strings.ToLower(capWriter.header.Get("Cache-Control")), "no-store") {
				hdr := capWriter.header.Clone()
				hdr.Del("Content-Length")
				g.Cache.Set(cacheKey, &cacheEntry{
					status: capWriter.status, headers: hdr, body: append([]byte(nil), capWriter.body...),
					expiresAt: time.Now().UnixMilli() + cacheTTLFor(cfg, route), completionTokens: res.CompletionTokens,
					Model: route.Name, UpstreamID: rt.ID, UpstreamModel: routeUpstreamModelName(attemptRoute, rt.ID),
					KeyID: cacheKeyID, Org: cacheOrg,
				})
				g.storeSemanticCache(r.Context(), r, cfg, route, cacheKey, info, rawBody, clientIP)
			}
			cacheHeader := ""
			if cacheKey != "" {
				cacheHeader = "MISS"
			}
			if werr := copyBufferedResponse(w, capWriter, cacheHeader); werr != nil && r.Context().Err() == nil {
				res.clientAborted = true
			}
		}
		if releasePool != nil {
			releasePool()
			releasePool = nil
		}
		if upLease != nil && g.upstreamLimiter != nil {
			tokensOutLimit := 0
			if res.kind == "done" && !res.upstreamError && !res.clientAborted && res.status >= 200 && res.status < 400 {
				tokensOutLimit = res.CompletionTokens
			}
			g.upstreamLimiter.Release(upLease, tokensOutLimit, time.Now().UnixMilli())
			upLease = nil
		}
		if res.kind == "done" && !res.upstreamError && !res.clientAborted {
			elapsedMs := time.Now().UnixMilli() - attemptStart
			if elapsedMs < 0 {
				elapsedMs = 0
			}
			g.mu.Lock()
			rt.Counters.DurationSumMs += elapsedMs
			rt.Counters.DurationCount++
			g.mu.Unlock()
		}
		g.mu.Lock()
		rt.InflightRequests--
		if rt.InflightRequests < 0 {
			rt.InflightRequests = 0
		}
		rt.InflightTokens -= tokens
		if rt.InflightTokens < 0 {
			rt.InflightTokens = 0
		}
		g.mu.Unlock()
		lastResult = &res
		switch res.kind {
		case "timeout":
			sendModelTimeoutError(w)
			finalize(rt, proxyResult{status: 504, upstreamError: true, errorMessage: res.message}, attempt)
			return
		case "done":
			if !res.clientAborted {
				if res.upstreamError {
					g.markFailure(rt, res.errorMessage, cfg, clientIP)
					g.recordUpstreamOutcome(rt, false, cfg, clientIP)
					g.mu.Lock()
					rt.Counters.Errors++
					g.mu.Unlock()
				} else {
					g.recordUpstreamOutcome(rt, true, cfg, clientIP)
					g.markHealthy(rt)
					if isStream && res.ttftMs != nil && res.status >= 200 && res.status < 400 {
						g.mu.Lock()
						rt.Counters.TtftSum += int64(*res.ttftMs + 0.5)
						rt.Counters.TtftCount++
						g.mu.Unlock()
					}
				}
			}
			finalize(rt, res, attempt)
			return
		case "aborted":
			res.clientAborted = true
			finalize(rt, res, attempt)
			return
		}
		if r.Context().Err() != nil || res.clientAborted {
			if isModelTimeout(r) && res.kind != "done" {
				sendModelTimeoutError(w)
				finalize(rt, proxyResult{status: 504, upstreamError: true, errorMessage: "model_timeout"}, attempt)
				return
			}
			res.clientAborted = true
			finalize(rt, res, attempt)
			return
		}
		g.markFailure(rt, res.message, cfg, clientIP)
		g.recordUpstreamOutcome(rt, false, cfg, clientIP)
		g.mu.Lock()
		rt.Counters.Errors++
		g.mu.Unlock()

		hasMore := false
		for _, c := range candidates {
			if !attempted[c.ID] {
				hasMore = true
				break
			}
		}
		canRetry := res.kind == "retry" && attempt < maxAttempts && hasMore
		if canRetry {
			g.Stats.IncRetry()
			msg := res.message
			if msg == "" {
				msg = res.code
			}
			if msg == "" {
				msg = "上游失败"
			}
			g.Logger.Retry(logger.RetryInfo{
				TraceID: traceID, IP: clientIP, Model: route.Name, UpstreamID: rt.ID, UpstreamName: g.runtimeName(rt),
				Attempt: attempt, MaxAttempts: maxAttempts, Message: msg,
			})
			continue
		}
		finalStatus := res.httpStatus
		if res.passthrough != nil {
			p := res.passthrough
			hdrs := filterResponseHeaders(p.headers)
			hdrs.Set("Content-Length", strconv.Itoa(len(p.body)))
			hdrs.Set("X-Gateway-Upstream-Id", rt.ID)
			hdrs.Set("X-Gateway-Upstream-Name", urlQueryEscape(g.runtimeName(rt)))
			hdrs.Set("X-Gateway-Model", urlQueryEscape(route.Name))
			hdrs.Set("X-Gateway-Trace-Id", traceID)
			hdrs.Set("X-Gateway-Attempt", strconv.Itoa(attempt))
			for k, vals := range hdrs {
				w.Header()[k] = append([]string(nil), vals...)
			}
			w.WriteHeader(p.status)
			_, _ = w.Write(p.body)
			finalStatus = p.status
		} else {
			if finalStatus == 0 {
				if res.timeout {
					finalStatus = 504
				} else {
					finalStatus = 502
				}
			}
			code := res.code
			if code == "" {
				code = "upstream_error"
			}
			msg := res.message
			if msg == "" {
				msg = "未知错误"
			}
			sendOpenAIError(w, finalStatus, fmt.Sprintf("上游实例「%s」请求失败：%s", g.runtimeName(rt), msg), "api_error", code)
		}
		finalize(rt, proxyResult{
			status: finalStatus, ttftMs: res.ttftMs, upstreamError: true, errorMessage: res.message,
		}, attempt)
		return
	}
	if !finished {
		if lastResult == nil && lastUpstreamLimit != "" {
			sendOpenAIError(w, 429, lastUpstreamLimit, "rate_limit_error", "upstream_rate_limited", map[string]string{"Retry-After": "1"})
			finalize(lastRt, proxyResult{status: 429, upstreamError: true, errorMessage: "upstream_rate_limited"}, maxInt(1, len(attempted)))
			return
		}
		st := 503
		var msg string
		if lastResult != nil {
			if lastResult.passthrough != nil {
				st = lastResult.passthrough.status
			} else if lastResult.httpStatus != 0 {
				st = lastResult.httpStatus
			}
			msg = lastResult.message
		}
		sendOpenAIError(w, st, fmt.Sprintf("模型「%s」当前没有可用上游实例", info.Model), "api_error", "no_upstream")
		finalize(lastRt, proxyResult{status: st, upstreamError: true, errorMessage: msg}, maxInt(1, len(attempted)))
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

var _ = math.Max
var _ = strconv.Itoa

func setUpstreamCredential(headers http.Header, upCfg *config.Upstream, secret string) {
	if headers == nil || upCfg == nil || secret == "" {
		return
	}
	header := strings.TrimSpace(upCfg.APIKeyHeader)
	if header == "" {
		header = "Authorization"
	}
	headers.Set(header, upCfg.APIKeyPrefix+secret)
}
