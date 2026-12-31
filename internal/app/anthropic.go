package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

// Anthropic Messages API compatibility layer.
//
// Clients such as Claude Code speak the Anthropic /v1/messages protocol (including
// SSE streaming events and tool_use/tool_result blocks) while upstream inference
// engines such as vLLM speak the OpenAI /v1/chat/completions protocol. The gateway
// translates requests and responses in both directions, including streaming.

type anthropicMeta struct {
	Model         string
	Stream        bool
	InputTokens   int
	MaxTokens     int
	StopSequences []string
}

func isAnthropicMessagesPath(pathname string) bool {
	return pathname == "/v1/messages" || pathname == "/v1/messages/count_tokens"
}

// wantsAnthropicFormat reports whether a non-/v1/messages client (for example the
// Anthropic SDK models API) expects Anthropic-shaped JSON responses.
func wantsAnthropicFormat(r *http.Request) bool {
	if r == nil {
		return false
	}
	if strings.TrimSpace(r.Header.Get("anthropic-version")) != "" || strings.TrimSpace(r.Header.Get("anthropic-beta")) != "" {
		return true
	}
	return strings.Contains(strings.ToLower(r.Header.Get("User-Agent")), "anthropic")
}

func anthStr(v any) string {
	s, _ := v.(string)
	return s
}

func anthMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func anthInt(v any) (int, bool) {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n), true
		}
		if f, err := x.Float64(); err == nil && f == math.Trunc(f) {
			return int(f), true
		}
	case float64:
		if x == math.Trunc(x) {
			return int(x), true
		}
	case int:
		return x, true
	case int64:
		return int(x), true
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n, true
		}
	}
	return 0, false
}

func anthFloat(v any) (float64, bool) {
	f, ok := toFloat(v)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func anthJSONString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if b, err := json.Marshal(v); err == nil {
		return string(b)
	}
	return fmt.Sprint(v)
}

func anthropicSystemText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			switch b := item.(type) {
			case string:
				if b != "" {
					parts = append(parts, b)
				}
			case map[string]any:
				if t := anthStr(b["text"]); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n\n")
	}
	return ""
}

func anthropicImagePart(block map[string]any) map[string]any {
	src := anthMap(block["source"])
	if src == nil {
		return nil
	}
	url := ""
	switch strings.ToLower(anthStr(src["type"])) {
	case "base64":
		mt := strings.TrimSpace(anthStr(src["media_type"]))
		if mt == "" {
			mt = "image/png"
		}
		data := anthStr(src["data"])
		if data != "" {
			url = "data:" + mt + ";base64," + data
		}
	case "url":
		url = strings.TrimSpace(anthStr(src["url"]))
	}
	if url == "" {
		return nil
	}
	return map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}}
}

func anthropicToolResultText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				if t := anthStr(m["text"]); t != "" {
					parts = append(parts, t)
					continue
				}
				if strings.EqualFold(anthStr(m["type"]), "image") {
					parts = append(parts, "[image omitted]")
				}
			} else if s, ok := item.(string); ok && s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return anthJSONString(x)
	}
}

func convertAnthropicMessage(m map[string]any, index int) ([]any, error) {
	role := strings.ToLower(strings.TrimSpace(anthStr(m["role"])))
	if role == "" {
		role = "user"
	}
	if role != "user" && role != "assistant" {
		return nil, fmt.Errorf("messages[%d].role 必须是 user 或 assistant", index)
	}
	raw, exists := m["content"]
	if !exists || raw == nil {
		return []any{map[string]any{"role": role, "content": ""}}, nil
	}
	if s, ok := raw.(string); ok {
		return []any{map[string]any{"role": role, "content": s}}, nil
	}
	blocks, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("messages[%d].content 必须是字符串或内容块数组", index)
	}
	if role == "assistant" {
		texts := make([]string, 0)
		toolCalls := make([]any, 0)
		for _, item := range blocks {
			b, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch strings.ToLower(anthStr(b["type"])) {
			case "text":
				if t := anthStr(b["text"]); t != "" {
					texts = append(texts, t)
				}
			case "tool_use":
				name := strings.TrimSpace(anthStr(b["name"]))
				if name == "" {
					continue
				}
				id := strings.TrimSpace(anthStr(b["id"]))
				if id == "" {
					id = "call_" + randomHex(8)
				}
				args := "{}"
				if input, ok := b["input"]; ok && input != nil {
					if rawArgs, err := json.Marshal(input); err == nil {
						args = string(rawArgs)
					}
				}
				toolCalls = append(toolCalls, map[string]any{
					"id": id, "type": "function",
					"function": map[string]any{"name": name, "arguments": args},
				})
			default:
				if t := anthStr(b["text"]); t != "" {
					texts = append(texts, t)
				}
			}
		}
		msg := map[string]any{"role": "assistant"}
		text := strings.Join(texts, "")
		if len(toolCalls) > 0 {
			if text != "" {
				msg["content"] = text
			} else {
				msg["content"] = nil
			}
			msg["tool_calls"] = toolCalls
		} else {
			msg["content"] = text
		}
		return []any{msg}, nil
	}
	// user message: tool_result blocks become OpenAI role=tool messages; text/images become a user message.
	out := make([]any, 0, 2)
	orderedParts := make([]any, 0)
	textParts := make([]string, 0)
	imageParts := 0
	for _, item := range blocks {
		b, ok := item.(map[string]any)
		if !ok {
			continue
		}
		switch strings.ToLower(anthStr(b["type"])) {
		case "text":
			if t := anthStr(b["text"]); t != "" {
				textParts = append(textParts, t)
				orderedParts = append(orderedParts, map[string]any{"type": "text", "text": t})
			}
		case "image":
			if part := anthropicImagePart(b); part != nil {
				imageParts++
				orderedParts = append(orderedParts, part)
			}
		case "tool_result":
			toolID := strings.TrimSpace(anthStr(b["tool_use_id"]))
			if toolID == "" {
				continue
			}
			out = append(out, map[string]any{
				"role": "tool", "tool_call_id": toolID, "content": anthropicToolResultText(b["content"]),
			})
		default:
			if t := anthStr(b["text"]); t != "" {
				textParts = append(textParts, t)
				orderedParts = append(orderedParts, map[string]any{"type": "text", "text": t})
			}
		}
	}
	if len(orderedParts) > 0 {
		var content any
		if imageParts > 0 {
			content = orderedParts
		} else {
			content = strings.Join(textParts, "\n")
		}
		out = append(out, map[string]any{"role": "user", "content": content})
	}
	return out, nil
}

func convertAnthropicTools(v any) []any {
	raw, ok := v.([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make([]any, 0, len(raw))
	for _, item := range raw {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(anthStr(t["name"]))
		if name == "" {
			continue
		}
		schema := t["input_schema"]
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		fn := map[string]any{"name": name, "parameters": schema}
		if desc := anthStr(t["description"]); desc != "" {
			fn["description"] = desc
		}
		out = append(out, map[string]any{"type": "function", "function": fn})
	}
	return out
}

func convertAnthropicToolChoice(v any) any {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "auto":
			return "auto"
		case "any", "required":
			return "required"
		case "none":
			return "none"
		}
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(anthStr(m["type"]))) {
	case "auto":
		return "auto"
	case "any":
		return "required"
	case "none":
		return "none"
	case "tool":
		name := strings.TrimSpace(anthStr(m["name"]))
		if name != "" {
			return map[string]any{"type": "function", "function": map[string]any{"name": name}}
		}
	}
	return nil
}

// anthropicToOpenAIRequest converts an Anthropic /v1/messages request body into an
// OpenAI /v1/chat/completions body.
func anthropicToOpenAIRequest(body []byte) ([]byte, anthropicMeta, error) {
	decoded, err := decodeJSONUseNumber(body)
	if err != nil {
		return nil, anthropicMeta{}, fmt.Errorf("请求体不是有效 JSON：%v", err)
	}
	root, ok := decoded.(map[string]any)
	if !ok {
		return nil, anthropicMeta{}, fmt.Errorf("请求体必须是 JSON 对象")
	}
	model := strings.TrimSpace(anthStr(root["model"]))
	if model == "" {
		return nil, anthropicMeta{}, fmt.Errorf("缺少 model 字段")
	}
	rawMsgs, ok := root["messages"].([]any)
	if !ok {
		return nil, anthropicMeta{}, fmt.Errorf("缺少 messages 数组")
	}
	if len(rawMsgs) == 0 {
		return nil, anthropicMeta{}, fmt.Errorf("messages 不能为空")
	}
	oaMsgs := make([]any, 0, len(rawMsgs)+1)
	if sys := anthropicSystemText(root["system"]); sys != "" {
		oaMsgs = append(oaMsgs, map[string]any{"role": "system", "content": sys})
	}
	for i, item := range rawMsgs {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, anthropicMeta{}, fmt.Errorf("messages[%d] 必须是对象", i)
		}
		conv, cerr := convertAnthropicMessage(m, i)
		if cerr != nil {
			return nil, anthropicMeta{}, cerr
		}
		oaMsgs = append(oaMsgs, conv...)
	}
	out := map[string]any{"model": model, "messages": oaMsgs}
	meta := anthropicMeta{Model: model}
	if v, exists := root["max_tokens"]; exists && v != nil {
		f, ok := anthFloat(v)
		if !ok || f <= 0 || f != math.Trunc(f) {
			return nil, anthropicMeta{}, fmt.Errorf("max_tokens 必须是正整数")
		}
		n := int(f)
		out["max_tokens"] = n
		meta.MaxTokens = n
	}
	if v, exists := root["temperature"]; exists && v != nil {
		if f, ok := anthFloat(v); ok {
			out["temperature"] = f
		}
	}
	if v, exists := root["top_p"]; exists && v != nil {
		if f, ok := anthFloat(v); ok {
			out["top_p"] = f
		}
	}
	if rawStop, exists := root["stop_sequences"]; exists && rawStop != nil {
		if arr, ok := rawStop.([]any); ok {
			stops := make([]string, 0, len(arr))
			for _, s := range arr {
				if str, ok := s.(string); ok && str != "" {
					stops = append(stops, str)
				}
			}
			if len(stops) > 0 {
				out["stop"] = stops
				meta.StopSequences = stops
			}
		}
	}
	if stream, ok := root["stream"].(bool); ok && stream {
		out["stream"] = true
		out["stream_options"] = map[string]any{"include_usage": true}
		meta.Stream = true
	}
	if tools := convertAnthropicTools(root["tools"]); len(tools) > 0 {
		out["tools"] = tools
	}
	if tc := convertAnthropicToolChoice(root["tool_choice"]); tc != nil {
		out["tool_choice"] = tc
	}
	if md := anthMap(root["metadata"]); md != nil {
		if uid := strings.TrimSpace(anthStr(md["user_id"])); uid != "" {
			out["user"] = uid
		}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, anthropicMeta{}, fmt.Errorf("请求体转换失败：%v", err)
	}
	return encoded, meta, nil
}

func anthropicStopReason(finishReason string, hasTools bool) string {
	switch strings.ToLower(strings.TrimSpace(finishReason)) {
	case "length", "max_tokens":
		return "max_tokens"
	case "tool_calls", "function_call", "tool_use":
		return "tool_use"
	case "stop_sequence":
		return "stop_sequence"
	case "content_filter":
		return "end_turn"
	case "stop", "end_turn", "":
		if hasTools {
			return "tool_use"
		}
		return "end_turn"
	}
	if hasTools {
		return "tool_use"
	}
	return "end_turn"
}

func anthropicErrorMessage(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusServiceUnavailable, 529:
		return "overloaded_error"
	default:
		if status >= 500 {
			return "api_error"
		}
		return "invalid_request_error"
	}
}

func anthropicErrorBody(status int, body []byte) []byte {
	var msg string
	var root map[string]any
	if json.Unmarshal(body, &root) == nil && root != nil {
		if strings.EqualFold(anthStr(root["type"]), "error") {
			if e := anthMap(root["error"]); e != nil && anthStr(e["type"]) != "" {
				return body
			}
		}
		if e := anthMap(root["error"]); e != nil {
			msg = anthStr(e["message"])
			if msg == "" {
				msg = anthStr(e["type"])
			}
		} else if s := anthStr(root["error"]); s != "" {
			msg = s
		} else if s := anthStr(root["message"]); s != "" {
			msg = s
		}
	}
	if strings.TrimSpace(msg) == "" {
		msg = strings.TrimSpace(string(body))
		if len([]rune(msg)) > 500 {
			msg = string([]rune(msg)[:500])
		}
		if msg == "" {
			msg = http.StatusText(status)
		}
	}
	out, _ := json.Marshal(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": anthropicErrorMessage(status), "message": msg},
	})
	return out
}

func sendAnthropicErrorJSON(w http.ResponseWriter, status int, message string) {
	body, _ := json.Marshal(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": anthropicErrorMessage(status), "message": message},
	})
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func anthropicToolInput(args any) map[string]any {
	switch x := args.(type) {
	case map[string]any:
		return x
	case string:
		if strings.TrimSpace(x) == "" {
			return map[string]any{}
		}
		if decoded, err := decodeJSONUseNumber([]byte(x)); err == nil {
			if m, ok := decoded.(map[string]any); ok {
				return m
			}
		}
	case json.RawMessage:
		return anthropicToolInput(string(x))
	case []byte:
		return anthropicToolInput(string(x))
	}
	return map[string]any{}
}

func buildAnthropicMessageFromOpenAI(raw []byte, meta anthropicMeta) (map[string]any, error) {
	decoded, err := decodeJSONUseNumber(raw)
	if err != nil {
		return nil, err
	}
	root, ok := decoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("upstream response is not a JSON object")
	}
	choices, _ := root["choices"].([]any)
	if len(choices) == 0 {
		return nil, fmt.Errorf("upstream response has no choices")
	}
	choice, _ := choices[0].(map[string]any)
	if choice == nil {
		return nil, fmt.Errorf("upstream response has invalid choices")
	}
	message, _ := choice["message"].(map[string]any)
	if message == nil {
		message = map[string]any{}
	}
	contentBlocks := make([]any, 0, 2)
	text := ""
	switch c := message["content"].(type) {
	case string:
		text = c
	case []any:
		var sb strings.Builder
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				sb.WriteString(anthStr(m["text"]))
			}
		}
		text = sb.String()
	}
	hasTools := false
	toolArgsChars := 0
	if text != "" {
		contentBlocks = append(contentBlocks, map[string]any{"type": "text", "text": text})
	}
	if tcs, ok := message["tool_calls"].([]any); ok {
		for _, item := range tcs {
			tc, ok := item.(map[string]any)
			if !ok {
				continue
			}
			fn := anthMap(tc["function"])
			name := strings.TrimSpace(anthStr(fn["name"]))
			if name == "" {
				continue
			}
			id := strings.TrimSpace(anthStr(tc["id"]))
			if id == "" {
				id = "toolu_" + randomHex(8)
			}
			input := anthropicToolInput(fn["arguments"])
			toolArgsChars += len(anthJSONString(fn["arguments"]))
			hasTools = true
			contentBlocks = append(contentBlocks, map[string]any{
				"type": "tool_use", "id": id, "name": name, "input": input,
			})
		}
	}
	if len(contentBlocks) == 0 {
		contentBlocks = append(contentBlocks, map[string]any{"type": "text", "text": ""})
	}
	model := meta.Model
	if model == "" {
		model = anthStr(root["model"])
	}
	usageIn := meta.InputTokens
	usageOut := 0
	if u := anthMap(root["usage"]); u != nil {
		if n, ok := anthInt(u["prompt_tokens"]); ok && n >= 0 {
			usageIn = n
		}
		if n, ok := anthInt(u["completion_tokens"]); ok && n >= 0 {
			usageOut = n
		}
	}
	if usageOut <= 0 {
		estimate := text
		if hasTools {
			estimate += strings.Repeat("x", toolArgsChars)
		}
		usageOut = estimateOutputTokens(estimate)
	}
	usage := map[string]any{"input_tokens": usageIn, "output_tokens": usageOut}
	if u := anthMap(root["usage"]); u != nil {
		if details := anthMap(u["prompt_tokens_details"]); details != nil {
			if n, ok := anthInt(details["cached_tokens"]); ok && n > 0 {
				usage["cache_read_input_tokens"] = n
			}
		}
	}
	finishReason := anthStr(choice["finish_reason"])
	return map[string]any{
		"id":            "msg_" + randomHex(12),
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       contentBlocks,
		"stop_reason":   anthropicStopReason(finishReason, hasTools),
		"stop_sequence": nil,
		"usage":         usage,
	}, nil
}

func estimateOutputTokens(s string) int {
	if s == "" {
		return 0
	}
	acc := &tokenAcc{}
	countString(s, acc)
	if n := accToTokens(acc); n > 0 {
		return n
	}
	return 1
}

// anthropicResponseWriter translates OpenAI chat-completions responses (JSON or SSE)
// written through it into Anthropic Messages responses. It also converts error
// responses, and can pass successful JSON through unchanged (for count_tokens).
type anthropicResponseWriter struct {
	w                http.ResponseWriter
	translateSuccess bool

	status        int
	statusWritten bool
	streaming     bool
	buf           bytes.Buffer
	finished      bool

	meta          anthropicMeta
	msgID         string
	streamStarted bool
	streamEnded   bool
	streamError   bool
	writeErr      error

	sseBuf   []byte
	sseData  []string
	nextBlk  int
	openBlks []int
	textBlk  int
	toolBlks map[int]*anthropicStreamTool
	textOut  strings.Builder
	argsOut  strings.Builder

	finishReason string
	usageInput   int
	usageOutput  int
}

type anthropicStreamTool struct {
	blockIdx int
	id       string
	name     string
	started  bool
}

func newAnthropicResponseWriter(w http.ResponseWriter, translateSuccess bool) *anthropicResponseWriter {
	return &anthropicResponseWriter{w: w, translateSuccess: translateSuccess, textBlk: -1, toolBlks: map[int]*anthropicStreamTool{}}
}

func (a *anthropicResponseWriter) configure(meta anthropicMeta) {
	a.meta = meta
}

func (a *anthropicResponseWriter) ensureMsgID() string {
	if a.msgID == "" {
		a.msgID = "msg_" + randomHex(12)
	}
	return a.msgID
}

func (a *anthropicResponseWriter) Header() http.Header { return a.w.Header() }

func (a *anthropicResponseWriter) WriteHeader(status int) {
	if a.statusWritten {
		return
	}
	a.statusWritten = true
	a.status = status
	ct := strings.ToLower(a.Header().Get("Content-Type"))
	if status >= 200 && status < 300 && a.translateSuccess && strings.Contains(ct, "text/event-stream") {
		a.streaming = true
		h := a.Header()
		h.Del("Content-Length")
		h.Set("Content-Type", "text/event-stream; charset=utf-8")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no")
		a.w.WriteHeader(status)
		a.emitMessageStart()
		return
	}
}

func (a *anthropicResponseWriter) Write(b []byte) (int, error) {
	if !a.statusWritten {
		a.WriteHeader(http.StatusOK)
	}
	if a.streaming {
		a.feedSSE(b)
		if a.writeErr != nil {
			return 0, a.writeErr
		}
		return len(b), nil
	}
	a.buf.Write(b)
	return len(b), nil
}

func (a *anthropicResponseWriter) Flush() {
	if a.streaming {
		if f, ok := a.w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func (a *anthropicResponseWriter) writeEvent(event string, obj any) {
	if a.writeErr != nil {
		return
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return
	}
	var sb strings.Builder
	sb.WriteString("event: ")
	sb.WriteString(event)
	sb.WriteString("\ndata: ")
	sb.Write(data)
	sb.WriteString("\n\n")
	if _, err := io.WriteString(a.w, sb.String()); err != nil {
		a.writeErr = err
		return
	}
}

func anthropicEventString(event string, obj any) string {
	data, _ := json.Marshal(obj)
	return "event: " + event + "\ndata: " + string(data) + "\n\n"
}

func (a *anthropicResponseWriter) emitMessageStart() {
	if a.streamStarted {
		return
	}
	a.streamStarted = true
	model := a.meta.Model
	if model == "" {
		model = "unknown"
	}
	inputTokens := a.meta.InputTokens
	if inputTokens < 0 {
		inputTokens = 0
	}
	a.writeEvent("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": a.ensureMsgID(), "type": "message", "role": "assistant", "model": model,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": inputTokens, "output_tokens": 0},
		},
	})
}

func (a *anthropicResponseWriter) emitContentBlockStart(index int, block map[string]any) {
	a.writeEvent("content_block_start", map[string]any{
		"type": "content_block_start", "index": index, "content_block": block,
	})
}

func (a *anthropicResponseWriter) emitContentBlockDelta(index int, delta map[string]any) {
	a.writeEvent("content_block_delta", map[string]any{
		"type": "content_block_delta", "index": index, "delta": delta,
	})
}

func (a *anthropicResponseWriter) emitContentBlockStop(index int) {
	a.writeEvent("content_block_stop", map[string]any{"type": "content_block_stop", "index": index})
}

func (a *anthropicResponseWriter) removeOpenBlock(idx int) {
	for i, v := range a.openBlks {
		if v == idx {
			a.openBlks = append(a.openBlks[:i], a.openBlks[i+1:]...)
			return
		}
	}
}

func (a *anthropicResponseWriter) closeTextBlock() {
	if a.textBlk < 0 {
		return
	}
	a.emitContentBlockStop(a.textBlk)
	a.removeOpenBlock(a.textBlk)
	a.textBlk = -1
}

func (a *anthropicResponseWriter) ensureTextBlock() int {
	if a.textBlk >= 0 {
		return a.textBlk
	}
	idx := a.nextBlk
	a.nextBlk++
	a.textBlk = idx
	a.openBlks = append(a.openBlks, idx)
	a.emitContentBlockStart(idx, map[string]any{"type": "text", "text": ""})
	return idx
}

func (a *anthropicResponseWriter) ensureToolStarted(tb *anthropicStreamTool) {
	if tb == nil || tb.started {
		return
	}
	a.closeTextBlock()
	if tb.id == "" {
		tb.id = "toolu_" + randomHex(8)
	}
	if tb.name == "" {
		tb.name = "tool"
	}
	tb.blockIdx = a.nextBlk
	tb.started = true
	a.nextBlk++
	a.openBlks = append(a.openBlks, tb.blockIdx)
	a.emitContentBlockStart(tb.blockIdx, map[string]any{"type": "tool_use", "id": tb.id, "name": tb.name, "input": map[string]any{}})
}

func (a *anthropicResponseWriter) closeAllBlocks() {
	a.closeTextBlock()
	if len(a.openBlks) == 0 {
		return
	}
	idxList := append([]int(nil), a.openBlks...)
	sort.Ints(idxList)
	for _, idx := range idxList {
		a.emitContentBlockStop(idx)
	}
	a.openBlks = a.openBlks[:0]
}

func (a *anthropicResponseWriter) emitStreamEnd() {
	if a.streamEnded || a.streamError {
		return
	}
	if !a.streamStarted {
		a.emitMessageStart()
	}
	a.closeAllBlocks()
	output := a.usageOutput
	if output <= 0 {
		output = estimateOutputTokens(a.textOut.String() + a.argsOut.String())
	}
	stop := anthropicStopReason(a.finishReason, len(a.toolBlks) > 0)
	a.writeEvent("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": output},
	})
	a.writeEvent("message_stop", map[string]any{"type": "message_stop"})
	a.streamEnded = true
}

func (a *anthropicResponseWriter) feedSSE(b []byte) {
	if a.streamEnded || a.streamError {
		return
	}
	a.sseBuf = append(a.sseBuf, b...)
	for {
		idx := bytes.IndexByte(a.sseBuf, '\n')
		if idx < 0 {
			return
		}
		line := strings.TrimSuffix(string(a.sseBuf[:idx]), "\r")
		a.sseBuf = a.sseBuf[idx+1:]
		a.feedSSELine(line)
	}
}

func (a *anthropicResponseWriter) feedSSELine(line string) {
	if line == "" {
		a.dispatchSSEEvent()
		return
	}
	if strings.HasPrefix(line, ":") {
		return
	}
	if strings.HasPrefix(line, "data:") {
		payload := strings.TrimPrefix(line, "data:")
		payload = strings.TrimPrefix(payload, " ")
		a.sseData = append(a.sseData, payload)
		return
	}
	if strings.HasPrefix(line, "event:") || strings.HasPrefix(line, "id:") || strings.HasPrefix(line, "retry:") {
		return
	}
	if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		a.sseData = append(a.sseData, trimmed)
	}
}

func (a *anthropicResponseWriter) dispatchSSEEvent() {
	if len(a.sseData) == 0 {
		return
	}
	payload := strings.TrimSpace(strings.Join(a.sseData, "\n"))
	a.sseData = a.sseData[:0]
	if payload == "" {
		return
	}
	if payload == "[DONE]" {
		a.emitStreamEnd()
		return
	}
	a.handleOpenAIChunk([]byte(payload))
}

func (a *anthropicResponseWriter) handleOpenAIChunk(data []byte) {
	if a.streamEnded || a.streamError {
		return
	}
	decoded, err := decodeJSONUseNumber(data)
	if err != nil {
		return
	}
	root, ok := decoded.(map[string]any)
	if !ok {
		return
	}
	if rawErr, exists := root["error"]; exists && rawErr != nil {
		msg := ""
		switch e := rawErr.(type) {
		case map[string]any:
			msg = anthStr(e["message"])
			if msg == "" {
				msg = anthStr(e["type"])
			}
		case string:
			msg = e
		}
		if msg == "" {
			msg = "upstream stream error"
		}
		a.writeEvent("error", map[string]any{
			"type": "error", "error": map[string]any{"type": "api_error", "message": msg},
		})
		a.streamError = true
		return
	}
	if u := anthMap(root["usage"]); u != nil {
		if n, ok := anthInt(u["prompt_tokens"]); ok && n > 0 {
			a.usageInput = n
		}
		if n, ok := anthInt(u["completion_tokens"]); ok && n > 0 {
			a.usageOutput = n
		}
	}
	choices, _ := root["choices"].([]any)
	if len(choices) == 0 {
		return
	}
	choice, _ := choices[0].(map[string]any)
	if choice == nil {
		return
	}
	if fr := anthStr(choice["finish_reason"]); fr != "" {
		a.finishReason = fr
	}
	delta, _ := choice["delta"].(map[string]any)
	if delta == nil {
		return
	}
	if content, ok := delta["content"].(string); ok && content != "" {
		idx := a.ensureTextBlock()
		a.textOut.WriteString(content)
		a.emitContentBlockDelta(idx, map[string]any{"type": "text_delta", "text": content})
	}
	tcs, _ := delta["tool_calls"].([]any)
	for _, raw := range tcs {
		tc, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		openaiIdx := 0
		if n, ok := anthInt(tc["index"]); ok {
			openaiIdx = n
		}
		tb := a.toolBlks[openaiIdx]
		if tb == nil {
			tb = &anthropicStreamTool{}
			a.toolBlks[openaiIdx] = tb
		}
		if id := strings.TrimSpace(anthStr(tc["id"])); id != "" && tb.id == "" {
			tb.id = id
		}
		fn := anthMap(tc["function"])
		if fn == nil {
			continue
		}
		if name := strings.TrimSpace(anthStr(fn["name"])); name != "" && tb.name == "" {
			tb.name = name
		}
		args := ""
		switch v := fn["arguments"].(type) {
		case string:
			args = v
		case map[string]any:
			if b, err := json.Marshal(v); err == nil {
				args = string(b)
			}
		}
		if tb.name != "" || args != "" {
			a.ensureToolStarted(tb)
		}
		if tb.started && args != "" {
			a.argsOut.WriteString(args)
			a.emitContentBlockDelta(tb.blockIdx, map[string]any{"type": "input_json_delta", "partial_json": args})
		}
	}
}

func (a *anthropicResponseWriter) finish() {
	if a.finished {
		return
	}
	a.finished = true
	if a.streaming {
		if len(a.sseBuf) > 0 {
			a.feedSSE([]byte("\n"))
		}
		if len(a.sseData) > 0 {
			a.dispatchSSEEvent()
		}
		if a.writeErr == nil && !a.streamEnded && !a.streamError {
			a.emitStreamEnd()
		}
		if f, ok := a.w.(http.Flusher); ok {
			f.Flush()
		}
		return
	}
	status := a.status
	if status == 0 {
		status = http.StatusOK
	}
	body := a.buf.Bytes()
	h := a.Header()
	outCT := h.Get("Content-Type")
	outBody := body
	switch {
	case status >= 400:
		outBody = anthropicErrorBody(status, body)
		outCT = "application/json; charset=utf-8"
	case !a.translateSuccess:
		// pass successful JSON through unchanged (count_tokens)
	default:
		if a.meta.Stream {
			if msg, err := buildAnthropicMessageFromOpenAI(body, a.meta); err == nil {
				if a.msgID == "" {
					a.msgID = anthStr(msg["id"])
				}
				outBody = anthropicMessageToSSE(msg)
				outCT = "text/event-stream; charset=utf-8"
				h.Set("Cache-Control", "no-cache")
				h.Set("X-Accel-Buffering", "no")
			} else {
				status = http.StatusBadGateway
				outBody = anthropicErrorBody(status, []byte("上游响应无效"))
				outCT = "application/json; charset=utf-8"
			}
		} else {
			msg, err := buildAnthropicMessageFromOpenAI(body, a.meta)
			if err != nil {
				status = http.StatusBadGateway
				outBody = anthropicErrorBody(status, []byte("上游响应无效"))
				outCT = "application/json; charset=utf-8"
			} else {
				outBody, _ = json.Marshal(msg)
				outCT = "application/json; charset=utf-8"
			}
		}
	}
	h.Del("Content-Length")
	h.Set("Content-Type", outCT)
	h.Set("Content-Length", strconv.Itoa(len(outBody)))
	a.w.WriteHeader(status)
	if len(outBody) > 0 {
		_, _ = a.w.Write(outBody)
	}
	if f, ok := a.w.(http.Flusher); ok {
		f.Flush()
	}
}

func anthropicMessageToSSE(msg map[string]any) []byte {
	var sb strings.Builder
	id := anthStr(msg["id"])
	model := anthStr(msg["model"])
	usage := anthMap(msg["usage"])
	inputTokens, _ := anthInt(usage["input_tokens"])
	outputTokens, _ := anthInt(usage["output_tokens"])
	sb.WriteString(anthropicEventString("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": id, "type": "message", "role": "assistant", "model": model,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": inputTokens, "output_tokens": 0},
		},
	}))
	blocks, _ := msg["content"].([]any)
	for i, raw := range blocks {
		b, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch strings.ToLower(anthStr(b["type"])) {
		case "text":
			text := anthStr(b["text"])
			sb.WriteString(anthropicEventString("content_block_start", map[string]any{
				"type": "content_block_start", "index": i,
				"content_block": map[string]any{"type": "text", "text": ""},
			}))
			if text != "" {
				sb.WriteString(anthropicEventString("content_block_delta", map[string]any{
					"type": "content_block_delta", "index": i,
					"delta": map[string]any{"type": "text_delta", "text": text},
				}))
			}
			sb.WriteString(anthropicEventString("content_block_stop", map[string]any{"type": "content_block_stop", "index": i}))
		case "tool_use":
			input := b["input"]
			if input == nil {
				input = map[string]any{}
			}
			inputJSON, _ := json.Marshal(input)
			sb.WriteString(anthropicEventString("content_block_start", map[string]any{
				"type": "content_block_start", "index": i,
				"content_block": map[string]any{"type": "tool_use", "id": anthStr(b["id"]), "name": anthStr(b["name"]), "input": map[string]any{}},
			}))
			if len(inputJSON) > 0 {
				sb.WriteString(anthropicEventString("content_block_delta", map[string]any{
					"type": "content_block_delta", "index": i,
					"delta": map[string]any{"type": "input_json_delta", "partial_json": string(inputJSON)},
				}))
			}
			sb.WriteString(anthropicEventString("content_block_stop", map[string]any{"type": "content_block_stop", "index": i}))
		}
	}
	sb.WriteString(anthropicEventString("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": anthStr(msg["stop_reason"]), "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": outputTokens},
	}))
	sb.WriteString(anthropicEventString("message_stop", map[string]any{"type": "message_stop"}))
	return []byte(sb.String())
}

func anthropicModelsResponse(openAI map[string]any) map[string]any {
	src, _ := openAI["data"].([]map[string]any)
	data := make([]map[string]any, 0, len(src))
	for _, m := range src {
		id := anthStr(m["id"])
		if id == "" {
			continue
		}
		createdAt := time.Now().UTC().Format(time.RFC3339)
		if created, ok := anthInt(m["created"]); ok && created > 0 {
			createdAt = time.Unix(int64(created), 0).UTC().Format(time.RFC3339)
		}
		data = append(data, map[string]any{
			"type": "model", "id": id, "display_name": id, "created_at": createdAt,
		})
	}
	var first, last any
	if len(data) > 0 {
		first = data[0]["id"]
		last = data[len(data)-1]["id"]
	}
	return map[string]any{"data": data, "has_more": false, "first_id": first, "last_id": last}
}

func listenerAllowsModel(listenerModels []string, route *config.ModelRoute, requested string) bool {
	if listenerModels == nil {
		return true
	}
	if route != nil {
		if contains(listenerModels, route.Name) || contains(listenerModels, requested) {
			return true
		}
		for _, a := range route.Aliases {
			if contains(listenerModels, a) {
				return true
			}
		}
		return false
	}
	return contains(listenerModels, requested)
}

func (g *Gateway) handleAnthropicMessages(w http.ResponseWriter, r *http.Request, portCtx listenerCtx) {
	cfg := g.Config()
	if cfg == nil {
		sendOpenAIError(w, http.StatusInternalServerError, "网关配置未加载", "api_error", "internal_error")
		return
	}
	maxBody := int64(cfg.Proxy.MaxBodyBytes)
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		sendOpenAIError(w, http.StatusBadRequest, "读取请求体失败", "invalid_request_error", "bad_request")
		return
	}
	if int64(len(body)) > maxBody {
		sendOpenAIError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("请求体超过网关上限（%d 字节）", maxBody), "invalid_request_error", "request_too_large")
		return
	}
	openAIBody, meta, cerr := anthropicToOpenAIRequest(body)
	if cerr != nil {
		sendOpenAIError(w, http.StatusBadRequest, cerr.Error(), "invalid_request_error", "invalid_request")
		return
	}
	meta.InputTokens = analyzeRequest(openAIBody).PromptTokens
	if aw, ok := w.(*anthropicResponseWriter); ok {
		aw.configure(meta)
	}
	r.Body = io.NopCloser(bytes.NewReader(openAIBody))
	r.ContentLength = int64(len(openAIBody))
	if strings.TrimSpace(r.Header.Get("Content-Type")) == "" {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Del("anthropic-version")
	r.Header.Del("anthropic-beta")
	g.handleProxyRequest(w, r, "/v1/chat/completions", "", portCtx)
}

func (g *Gateway) handleAnthropicCountTokens(w http.ResponseWriter, r *http.Request, portCtx listenerCtx) {
	cfg := g.Config()
	if cfg == nil {
		sendOpenAIError(w, http.StatusInternalServerError, "网关配置未加载", "api_error", "internal_error")
		return
	}
	maxBody := int64(cfg.Proxy.MaxBodyBytes)
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		sendOpenAIError(w, http.StatusBadRequest, "读取请求体失败", "invalid_request_error", "bad_request")
		return
	}
	if int64(len(body)) > maxBody {
		sendOpenAIError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("请求体超过网关上限（%d 字节）", maxBody), "invalid_request_error", "request_too_large")
		return
	}
	openAIBody, meta, cerr := anthropicToOpenAIRequest(body)
	if cerr != nil {
		sendOpenAIError(w, http.StatusBadRequest, cerr.Error(), "invalid_request_error", "invalid_request")
		return
	}
	info := analyzeRequest(openAIBody)
	keyRec, hasKeyRec := r.Context().Value(apiKeyRecordCtxKey{}).(APIKeyRecord)
	reqOrg := ""
	if hasKeyRec {
		reqOrg = resolveKeyOrg(cfg, keyRec)
	}
	route := resolveModelRoute(cfg, meta.Model)
	if route != nil && route.Org != "" && route.Org != reqOrg {
		route = nil
	}
	if route == nil && cfg.ModelDiscovery.Enabled && cfg.ModelDiscovery.AutoRoute && g.modelDisc != nil {
		if ids := g.modelDisc.UpstreamsForModel(meta.Model, reqOrg); len(ids) > 0 {
			route = &config.ModelRoute{Name: meta.Model, Enabled: true, Upstreams: ids}
		}
	}
	if route == nil {
		sendOpenAIError(w, http.StatusNotFound, fmt.Sprintf("模型「%s」未在网关中配置，请检查 /v1/models 或联系管理员", meta.Model), "invalid_request_error", "model_not_found")
		return
	}
	if !route.Enabled {
		sendOpenAIError(w, http.StatusNotFound, fmt.Sprintf("模型「%s」已停用", meta.Model), "invalid_request_error", "model_disabled")
		return
	}
	busy := g.timeScheduleBusy(cfg)
	if hasKeyRec {
		allowed, offPeakOnly := apiKeyRouteAccess(keyRec, route, meta.Model, busy)
		if !allowed {
			code := "model_not_allowed"
			msg := fmt.Sprintf("当前 API Key 不允许访问模型「%s」", route.Name)
			if offPeakOnly {
				code = "model_offpeak_only"
				msg = fmt.Sprintf("当前为忙时，API Key「%s」仅可在闲时访问模型「%s」", keyRec.Name, route.Name)
			}
			sendOpenAIError(w, http.StatusForbidden, msg, "invalid_request_error", code)
			return
		}
	}
	if tokAllowed, tokOffPeakOnly := modelTokenAccess(route, keyRec.ID, keyRec.Name, hasKeyRec, busy); !tokAllowed {
		code := "model_not_allowed"
		msg := fmt.Sprintf("模型「%s」未授权当前 Token 访问，请联系管理员将 Token（API Key ID 或名称）加入该模型的全时段或闲时访问列表", route.Name)
		if tokOffPeakOnly {
			code = "model_offpeak_only"
			msg = fmt.Sprintf("当前为忙时，模型「%s」仅允许指定 Token 在闲时访问", route.Name)
		}
		sendOpenAIError(w, http.StatusForbidden, msg, "invalid_request_error", code)
		return
	}
	var allowedModels []string
	if len(portCtx.Models) > 0 {
		allowedModels = portCtx.Models
	}
	if !listenerAllowsModel(allowedModels, route, meta.Model) {
		sendOpenAIError(w, http.StatusNotFound, fmt.Sprintf("模型「%s」未在当前端口开放", meta.Model), "invalid_request_error", "model_port_mismatch")
		return
	}
	sendJSON(w, http.StatusOK, map[string]any{"input_tokens": maxInt(1, info.PromptTokens)})
}

func serveAnthropicSingleModel(w http.ResponseWriter, id string, openAI map[string]any, head bool) {
	src, _ := openAI["data"].([]map[string]any)
	for _, m := range src {
		if anthStr(m["id"]) != id {
			continue
		}
		createdAt := time.Now().UTC().Format(time.RFC3339)
		if created, ok := anthInt(m["created"]); ok && created > 0 {
			createdAt = time.Unix(int64(created), 0).UTC().Format(time.RFC3339)
		}
		body, _ := json.Marshal(map[string]any{
			"type": "model", "id": id, "display_name": id, "created_at": createdAt,
		})
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if !head {
			_, _ = w.Write(body)
		}
		return
	}
	sendAnthropicErrorJSON(w, http.StatusNotFound, fmt.Sprintf("模型「%s」不存在或未启用", id))
}
