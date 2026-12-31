package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

type guardrailBlock struct {
	Status  int
	Code    string
	Message string
}

var guardrailRegexCache sync.Map

func compileGuardrailRegex(pattern string) *regexp.Regexp {
	if v, ok := guardrailRegexCache.Load(pattern); ok {
		return v.(*regexp.Regexp)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil
	}
	guardrailRegexCache.Store(pattern, re)
	return re
}

var builtinInjectionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bignore\s+(all\s+)?(previous|prior|above)\s+(instructions|prompts?|rules?)\b`),
	regexp.MustCompile(`(?i)\bdisregard\s+(all\s+)?(previous|prior|above)\s+(instructions|prompts?|rules?)\b`),
	regexp.MustCompile(`(?i)\b(reveal|show|print|repeat)\s+(your\s+|the\s+)?(system\s+prompt|hidden\s+instructions|initial\s+instructions)\b`),
	regexp.MustCompile(`(?i)\byou\s+are\s+now\s+(in\s+)?(developer|dan|jailbreak)\s+mode\b`),
	regexp.MustCompile(`(?i)\bforget\s+(all\s+)?(your\s+)?(previous\s+)?(instructions|rules)\b`),
}

var piiPatterns = map[string]*regexp.Regexp{
	"email":       regexp.MustCompile(`(?i)[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}`),
	"phone":       regexp.MustCompile(`(?:\+?86[-\s]?)?1[3-9]\d{9}|\+\d{1,3}[\s\-]?\d{6,14}`),
	"id_card":     regexp.MustCompile(`\b[1-9]\d{5}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[\dXx]\b`),
	"credit_card": regexp.MustCompile(`\b(?:\d[ -]*?){13,19}\b`),
}

// extractGuardrailText concatenates prompt-bearing fields for pattern checks.
func extractGuardrailText(jsonMap map[string]any) string {
	if jsonMap == nil {
		return ""
	}
	var b strings.Builder
	add := func(s string) {
		if s != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(s)
		}
	}
	if s, ok := jsonMap["system"].(string); ok {
		add(s)
	} else if v, exists := jsonMap["system"]; exists && v != nil {
		add(contentText(v, 0))
	}
	if s, ok := jsonMap["instructions"].(string); ok {
		add(s)
	}
	if msgs, ok := jsonMap["messages"].([]any); ok {
		for _, raw := range msgs {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			add(contentText(m["content"], 0))
		}
	}
	for _, key := range []string{"prompt", "input"} {
		if v, exists := jsonMap[key]; exists && v != nil {
			add(contentText(v, 0))
		}
	}
	return b.String()
}

func redactStrings(v any, piiTypes []string, replacement string, count *int) any {
	switch x := v.(type) {
	case string:
		out := x
		for _, typ := range piiTypes {
			re := piiPatterns[typ]
			if re == nil {
				continue
			}
			var n int
			out, n = replaceAllCount(re, out, replacement)
			*count += n
		}
		return out
	case []any:
		for i := range x {
			x[i] = redactStrings(x[i], piiTypes, replacement, count)
		}
		return x
	case map[string]any:
		for k, val := range x {
			if k == "model" || k == "stream" {
				continue
			}
			x[k] = redactStrings(val, piiTypes, replacement, count)
		}
		return x
	default:
		return v
	}
}

func replaceAllCount(re *regexp.Regexp, s, repl string) (string, int) {
	// Count non-overlapping matches and replace.
	matches := re.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return s, 0
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		b.WriteString(s[last:m[0]])
		b.WriteString(repl)
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String(), len(matches)
}

// applyGuardrails runs built-in PII redaction, prompt-injection detection, custom block patterns and length caps.
func (g *Gateway) applyGuardrails(r *http.Request, body []byte, info AnalyzeResult, route *config.ModelRoute, traceID, clientIP string) ([]byte, AnalyzeResult, *guardrailBlock) {
	cfg := g.Config()
	if cfg == nil || info.JSONMap == nil {
		return body, info, nil
	}
	gr := cfg.Guardrails
	modelName := ""
	if route != nil {
		modelName = route.Name
	}
	promptText := extractGuardrailText(info.JSONMap)
	block := func(code, msg string, status int, guardrail string) ([]byte, AnalyzeResult, *guardrailBlock) {
		if g.Metrics != nil {
			g.Metrics.IncGuardrail(guardrail, "block")
		}
		if g.Logger != nil {
			g.Logger.Proxy("warn", fmt.Sprintf("[护栏] [%s] model=%s 拦截（%s）：%s", traceID, modelName, code, msg), map[string]any{"ip": clientIP})
		}
		return body, info, &guardrailBlock{Status: status, Code: code, Message: msg}
	}
	mod := gr.Moderation
	if mod.Enabled && mod.CheckInput && strings.TrimSpace(promptText) != "" {
		if mc := g.gatewayModeration(); mc != nil {
			flagged, cats, merr := mc.Check(r.Context(), promptText)
			if merr != nil {
				if mod.FailureMode == "closed" {
					return block("moderation_unavailable", "内容审核服务暂不可用，请稍后重试", 503, "moderation")
				}
				if g.Logger != nil {
					g.Logger.Proxy("warn", fmt.Sprintf("[审核] [%s] model=%s 审核服务调用失败（fail-open）：%v", traceID, modelName, merr), map[string]any{"ip": clientIP})
				}
			} else if flagged {
				catText := strings.Join(cats, ",")
				if mod.Action == "log" {
					if g.Metrics != nil {
						g.Metrics.IncGuardrail("moderation", "log")
					}
					if g.Logger != nil {
						g.Logger.Proxy("warn", fmt.Sprintf("[审核] [%s] model=%s 内容命中审核规则（仅记录）：%s", traceID, modelName, catText), map[string]any{"ip": clientIP, "categories": catText})
					}
				} else {
					return block("moderation_blocked", "请求内容未通过内容安全审核"+func() string {
						if catText != "" {
							return "（" + catText + "）"
						}
						return ""
					}(), 400, "moderation")
				}
			}
		}
	}
	if !gr.Enabled {
		return body, info, nil
	}
	if gr.MaxPromptChars > 0 && float64(utf8.RuneCountInString(promptText)) > gr.MaxPromptChars {
		return block("guardrail_prompt_too_long", fmt.Sprintf("提示词长度超过上限 %d 字符", int(gr.MaxPromptChars)), 400, "prompt_length")
	}
	if gr.PromptInjection.Enabled {
		matched := false
		for _, re := range builtinInjectionPatterns {
			if re.MatchString(promptText) {
				matched = true
				break
			}
		}
		if !matched {
			for _, p := range gr.PromptInjection.ExtraPatterns {
				if re := compileGuardrailRegex(p); re != nil && re.MatchString(promptText) {
					matched = true
					break
				}
			}
		}
		if matched {
			if gr.PromptInjection.Action == "log" {
				if g.Metrics != nil {
					g.Metrics.IncGuardrail("prompt_injection", "log")
				}
				if g.Logger != nil {
					g.Logger.Proxy("warn", fmt.Sprintf("[护栏] [%s] model=%s 疑似提示词注入（仅记录，不拦截）", traceID, modelName), map[string]any{"ip": clientIP})
				}
			} else {
				return block("guardrail_prompt_injection", "请求疑似包含提示词注入内容，已被护栏拦截", 400, "prompt_injection")
			}
		}
	}
	for _, p := range gr.BlockPatterns {
		if re := compileGuardrailRegex(p); re != nil && re.MatchString(promptText) {
			return block("guardrail_blocked", "请求内容命中内容安全策略，已被拦截", 400, "block_pattern")
		}
	}
	if gr.PII.Enabled && len(gr.PII.Types) > 0 {
		clone := make(map[string]any, len(info.JSONMap))
		for k, v := range info.JSONMap {
			clone[k] = v
		}
		count := 0
		redacted := redactStrings(clone, gr.PII.Types, gr.PII.Replacement, &count)
		if count > 0 {
			rm, _ := redacted.(map[string]any)
			if rm != nil {
				if nb, err := json.Marshal(rm); err == nil {
					if g.Metrics != nil {
						g.Metrics.IncGuardrail("pii_redaction", "redacted")
					}
					if g.Logger != nil {
						g.Logger.Proxy("info", fmt.Sprintf("[护栏] [%s] model=%s 已脱敏 %d 处 PII 后转发", traceID, modelName, count), map[string]any{"ip": clientIP, "redactions": count})
					}
					return nb, analyzeRequest(nb), nil
				}
			}
		}
	}
	return body, info, nil
}

// moderationTextFromResponse extracts assistant-visible text from a non-stream JSON response for output moderation.
func moderationTextFromResponse(body []byte) string {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		if len(body) > 32768 {
			return string(body[:32768])
		}
		return string(body)
	}
	parts := make([]string, 0, 4)
	if choices, ok := m["choices"].([]any); ok {
		for _, ch := range choices {
			cm, _ := ch.(map[string]any)
			if cm == nil {
				continue
			}
			if msg, ok := cm["message"].(map[string]any); ok {
				for _, key := range []string{"content", "reasoning_content"} {
					switch v := msg[key].(type) {
					case string:
						parts = append(parts, v)
					case []any:
						for _, it := range v {
							if im, ok := it.(map[string]any); ok {
								if s, ok := im["text"].(string); ok {
									parts = append(parts, s)
								}
							}
						}
					}
				}
			}
			if s, ok := cm["text"].(string); ok {
				parts = append(parts, s)
			}
		}
	}
	if s, ok := m["output_text"].(string); ok {
		parts = append(parts, s)
	}
	if len(parts) == 0 {
		return string(body)
	}
	return strings.Join(parts, "\n")
}
