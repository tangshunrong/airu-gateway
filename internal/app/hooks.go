package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

type hookResponse struct {
	Action  string          `json:"action"`
	Status  int             `json:"status"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Body    json.RawMessage `json:"body"`
}

func (g *Gateway) hookActive(target config.HooksTarget) bool {
	cfg := g.Config()
	return cfg != nil && cfg.Hooks.Enabled && target.Enabled && strings.TrimSpace(target.URL) != ""
}

func (g *Gateway) callHook(ctx context.Context, target config.HooksTarget, phase string, payload map[string]any) (*hookResponse, error) {
	payload["phase"] = phase
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(target.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target.URL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "airu-hook/1")
	for k, v := range target.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("hook HTTP %d", resp.StatusCode)
	}
	var out hookResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("hook 响应不是有效 JSON：%v", err)
	}
	out.Action = strings.ToLower(strings.TrimSpace(out.Action))
	if out.Action == "" {
		out.Action = "allow"
	}
	if out.Action != "allow" && out.Action != "block" && out.Action != "rewrite" {
		return nil, fmt.Errorf("hook 返回了不支持的 action：%s", out.Action)
	}
	return &out, nil
}

func sanitizedHookHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	if h == nil {
		return out
	}
	skip := map[string]bool{"authorization": true, "x-api-key": true, "api-key": true, "cookie": true, "proxy-authorization": true}
	for k, vals := range h {
		lk := strings.ToLower(k)
		if skip[lk] || len(vals) == 0 {
			continue
		}
		out[lk] = vals[0]
	}
	return out
}

func hookFailureBlock(failureMode, codePrefix string) *guardrailBlock {
	if failureMode == "closed" {
		return &guardrailBlock{Status: 503, Code: codePrefix + "_unavailable", Message: "外部策略钩子不可用且 failureMode=closed，已拒绝请求"}
	}
	return nil
}

// preRequestHook calls the external pre-request policy hook. It may allow, block, or rewrite the JSON body.
func (g *Gateway) preRequestHook(r *http.Request, body []byte, info AnalyzeResult, route *config.ModelRoute, traceID, clientIP string, keyRec APIKeyRecord, hasKey bool) ([]byte, AnalyzeResult, *guardrailBlock) {
	cfg := g.Config()
	if cfg == nil || route == nil || !cfg.Hooks.Enabled || !cfg.Hooks.PreRequest.Enabled || strings.TrimSpace(cfg.Hooks.PreRequest.URL) == "" {
		return body, info, nil
	}
	target := cfg.Hooks.PreRequest
	payload := map[string]any{
		"request_id": traceID, "model": route.Name, "stream": info.Stream,
		"client_ip": clientIP, "prompt_tokens": info.PromptTokens,
		"headers": sanitizedHookHeaders(r.Header),
	}
	if hasKey {
		payload["api_key_id"] = keyRec.ID
		payload["api_key_name"] = keyRec.Name
		payload["team"] = keyRec.Team
	}
	if info.JSONMap != nil {
		payload["body"] = info.JSONMap
	} else {
		payload["body_raw"] = string(body)
	}
	resp, err := g.callHook(r.Context(), target, "pre_request", payload)
	if err != nil {
		if g.Metrics != nil {
			g.Metrics.IncGuardrail("hook_pre", "error")
		}
		if g.Logger != nil {
			g.Logger.Proxy("warn", fmt.Sprintf("[钩子] [%s] model=%s 前置钩子调用失败：%v（failureMode=%s）", traceID, route.Name, err, target.FailureMode), map[string]any{"ip": clientIP})
		}
		if block := hookFailureBlock(target.FailureMode, "hook_pre"); block != nil {
			return body, info, block
		}
		return body, info, nil
	}
	switch resp.Action {
	case "block":
		if g.Metrics != nil {
			g.Metrics.IncGuardrail("hook_pre", "block")
		}
		if g.Logger != nil {
			g.Logger.Proxy("warn", fmt.Sprintf("[钩子] [%s] model=%s 被前置策略钩子拦截：%s", traceID, route.Name, resp.Code), map[string]any{"ip": clientIP})
		}
		st := resp.Status
		if st < 400 || st > 599 {
			st = 403
		}
		code := strings.TrimSpace(resp.Code)
		if code == "" {
			code = "hook_blocked"
		}
		msg := strings.TrimSpace(resp.Message)
		if msg == "" {
			msg = "请求被外部策略钩子拦截"
		}
		return body, info, &guardrailBlock{Status: st, Code: code, Message: msg}
	case "rewrite":
		if len(resp.Body) == 0 {
			return body, info, nil
		}
		newInfo := analyzeRequest(resp.Body)
		if newInfo.JSONMap == nil || newInfo.Model == "" || resolveModelRoute(cfg, newInfo.Model) != route {
			if g.Metrics != nil {
				g.Metrics.IncGuardrail("hook_pre", "block")
			}
			return body, info, &guardrailBlock{Status: 400, Code: "hook_rewrite_invalid", Message: "前置策略钩子改写后的请求体无效或试图切换模型"}
		}
		if g.Metrics != nil {
			g.Metrics.IncGuardrail("hook_pre", "rewrite")
		}
		return append([]byte(nil), resp.Body...), newInfo, nil
	default:
		if g.Metrics != nil {
			g.Metrics.IncGuardrail("hook_pre", "allow")
		}
		return body, info, nil
	}
}

// postResponseHook calls the external post-response policy hook (non-stream JSON responses only).
// Returns a replacement body when rewritten and a block when rejected.
func (g *Gateway) postResponseHook(r *http.Request, route *config.ModelRoute, traceID, clientIP, upstreamID, upstreamName string, status int, body []byte) ([]byte, *guardrailBlock) {
	cfg := g.Config()
	if cfg == nil || route == nil || !cfg.Hooks.Enabled || !cfg.Hooks.PostResponse.Enabled || strings.TrimSpace(cfg.Hooks.PostResponse.URL) == "" {
		return nil, nil
	}
	target := cfg.Hooks.PostResponse
	var parsed any
	if json.Unmarshal(body, &parsed) != nil {
		return nil, nil
	}
	payload := map[string]any{
		"request_id": traceID, "model": route.Name, "client_ip": clientIP,
		"upstream_id": upstreamID, "upstream_name": upstreamName, "status": status,
		"body": parsed,
	}
	resp, err := g.callHook(r.Context(), target, "post_response", payload)
	if err != nil {
		if g.Metrics != nil {
			g.Metrics.IncGuardrail("hook_post", "error")
		}
		if g.Logger != nil {
			g.Logger.Proxy("warn", fmt.Sprintf("[钩子] [%s] model=%s 后置钩子调用失败：%v（failureMode=%s）", traceID, route.Name, err, target.FailureMode), map[string]any{"ip": clientIP})
		}
		if block := hookFailureBlock(target.FailureMode, "hook_post"); block != nil {
			return nil, block
		}
		return nil, nil
	}
	switch resp.Action {
	case "block":
		if g.Metrics != nil {
			g.Metrics.IncGuardrail("hook_post", "block")
		}
		if g.Logger != nil {
			g.Logger.Proxy("warn", fmt.Sprintf("[钩子] [%s] model=%s 响应被后置策略钩子拦截：%s", traceID, route.Name, resp.Code), map[string]any{"ip": clientIP})
		}
		st := resp.Status
		if st < 400 || st > 599 {
			st = 403
		}
		code := strings.TrimSpace(resp.Code)
		if code == "" {
			code = "post_hook_blocked"
		}
		msg := strings.TrimSpace(resp.Message)
		if msg == "" {
			msg = "响应被外部策略钩子拦截"
		}
		return nil, &guardrailBlock{Status: st, Code: code, Message: msg}
	case "rewrite":
		if len(resp.Body) == 0 {
			return nil, nil
		}
		var check any
		if json.Unmarshal(resp.Body, &check) != nil {
			return nil, nil
		}
		if g.Metrics != nil {
			g.Metrics.IncGuardrail("hook_post", "rewrite")
		}
		return append([]byte(nil), resp.Body...), nil
	default:
		if g.Metrics != nil {
			g.Metrics.IncGuardrail("hook_post", "allow")
		}
		return nil, nil
	}
}
