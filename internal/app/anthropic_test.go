package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestAnthropicRequestTranslationGo(t *testing.T) {
	body := []byte(`{
		"model":"m1","max_tokens":1024,"temperature":0.2,"top_p":0.9,
		"stop_sequences":["END"],"stream":true,
		"metadata":{"user_id":"user-42"},
		"system":[{"type":"text","text":"sys1","cache_control":{"type":"ephemeral"}},{"type":"text","text":"sys2"}],
		"messages":[
			{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"abc"}}]},
			{"role":"assistant","content":[{"type":"text","text":"calling"},{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"Paris"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"sunny"}]},{"type":"text","text":"thanks"}]}
		],
		"tools":[{"name":"get_weather","description":"Weather lookup","input_schema":{"type":"object","properties":{"city":{"type":"string"}}}}],
		"tool_choice":{"type":"tool","name":"get_weather"}
	}`)
	openAI, meta, err := anthropicToOpenAIRequest(body)
	if err != nil {
		t.Fatalf("translate request: %v", err)
	}
	if meta.Model != "m1" || !meta.Stream || meta.MaxTokens != 1024 || len(meta.StopSequences) != 1 {
		t.Fatalf("meta wrong: %+v", meta)
	}
	decoded, err := decodeJSONUseNumber(openAI)
	if err != nil {
		t.Fatalf("decode translated: %v", err)
	}
	root := decoded.(map[string]any)
	if root["model"] != "m1" || root["stream"] != true || root["temperature"] != json.Number("0.2") || root["top_p"] != json.Number("0.9") || root["user"] != "user-42" {
		t.Fatalf("top-level translated fields wrong: %s", openAI)
	}
	if opts, ok := root["stream_options"].(map[string]any); !ok || opts["include_usage"] != true {
		t.Fatalf("stream_options.include_usage missing: %s", openAI)
	}
	if n, _ := anthInt(root["max_tokens"]); n != 1024 {
		t.Fatalf("max_tokens wrong: %s", openAI)
	}
	stops, _ := root["stop"].([]any)
	if len(stops) != 1 || stops[0] != "END" {
		t.Fatalf("stop sequences not mapped: %s", openAI)
	}
	tools, _ := root["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools wrong: %s", openAI)
	}
	tool := tools[0].(map[string]any)["function"].(map[string]any)
	if tool["name"] != "get_weather" || tool["description"] != "Weather lookup" || tool["parameters"] == nil {
		t.Fatalf("tool schema wrong: %s", openAI)
	}
	tc := root["tool_choice"].(map[string]any)
	if tc["type"] != "function" || tc["function"].(map[string]any)["name"] != "get_weather" {
		t.Fatalf("tool_choice wrong: %s", openAI)
	}
	msgs, _ := root["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("expected 5 OpenAI messages (system + user + assistant + tool + user), got %d: %s", len(msgs), openAI)
	}
	m0 := msgs[0].(map[string]any)
	if m0["role"] != "system" || m0["content"] != "sys1\n\nsys2" {
		t.Fatalf("system message wrong: %#v", m0)
	}
	m1 := msgs[1].(map[string]any)
	parts, _ := m1["content"].([]any)
	if m1["role"] != "user" || len(parts) != 2 {
		t.Fatalf("multimodal user message wrong: %#v", m1)
	}
	if parts[0].(map[string]any)["type"] != "text" || parts[0].(map[string]any)["text"] != "hi" {
		t.Fatalf("user text part wrong: %#v", parts)
	}
	img := parts[1].(map[string]any)["image_url"].(map[string]any)["url"]
	if img != "data:image/png;base64,abc" {
		t.Fatalf("image url wrong: %v", img)
	}
	m2 := msgs[2].(map[string]any)
	if m2["role"] != "assistant" || m2["content"] != "calling" {
		t.Fatalf("assistant message wrong: %#v", m2)
	}
	calls, _ := m2["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("assistant tool_calls missing: %#v", m2)
	}
	call := calls[0].(map[string]any)
	fn := call["function"].(map[string]any)
	if call["id"] != "toolu_1" || fn["name"] != "get_weather" || fn["arguments"] != `{"city":"Paris"}` {
		t.Fatalf("assistant tool_call wrong: %#v", call)
	}
	m3 := msgs[3].(map[string]any)
	if m3["role"] != "tool" || m3["tool_call_id"] != "toolu_1" || m3["content"] != "sunny" {
		t.Fatalf("tool result message wrong: %#v", m3)
	}
	m4 := msgs[4].(map[string]any)
	if m4["role"] != "user" || m4["content"] != "thanks" {
		t.Fatalf("trailing user text wrong: %#v", m4)
	}

	// tool_choice auto/any/none mapping and invalid request errors.
	for _, tc := range []struct {
		in   any
		want any
	}{
		{map[string]any{"type": "auto"}, "auto"},
		{map[string]any{"type": "any"}, "required"},
		{map[string]any{"type": "none"}, "none"},
	} {
		if got := convertAnthropicToolChoice(tc.in); got != tc.want {
			t.Fatalf("tool_choice %v: want %v got %v", tc.in, tc.want, got)
		}
	}
	badBodies := []string{
		`not json`,
		`[]`,
		`{"messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m1"}`,
		`{"model":"m1","messages":[]}`,
		`{"model":"m1","messages":[{"role":"system","content":"x"}]}`,
		`{"model":"m1","messages":[{"role":"user","content":123}]}`,
	}
	for _, b := range badBodies {
		if _, _, err := anthropicToOpenAIRequest([]byte(b)); err == nil {
			t.Fatalf("invalid Anthropic request should fail: %s", b)
		}
	}
}

func TestAnthropicResponseTranslationGo(t *testing.T) {
	textRaw := []byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"up-m1","choices":[{"index":0,"message":{"role":"assistant","content":"Hello world"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}}`)
	msg, err := buildAnthropicMessageFromOpenAI(textRaw, anthropicMeta{Model: "m1"})
	if err != nil {
		t.Fatalf("convert text response: %v", err)
	}
	if msg["type"] != "message" || msg["role"] != "assistant" || msg["model"] != "m1" || msg["stop_reason"] != "end_turn" {
		t.Fatalf("message header wrong: %#v", msg)
	}
	blocks := msg["content"].([]any)
	if len(blocks) != 1 || blocks[0].(map[string]any)["type"] != "text" || blocks[0].(map[string]any)["text"] != "Hello world" {
		t.Fatalf("text content wrong: %#v", blocks)
	}
	usage := msg["usage"].(map[string]any)
	if usage["input_tokens"] != 11 || usage["output_tokens"] != 3 {
		t.Fatalf("usage wrong: %#v", usage)
	}

	toolRaw := []byte(`{"id":"chatcmpl-2","model":"up-m1","choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_9","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\",\"days\":2}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":20,"completion_tokens":7}}`)
	msg, err = buildAnthropicMessageFromOpenAI(toolRaw, anthropicMeta{Model: "m1"})
	if err != nil {
		t.Fatalf("convert tool response: %v", err)
	}
	if msg["stop_reason"] != "tool_use" {
		t.Fatalf("tool stop_reason wrong: %#v", msg)
	}
	blocks = msg["content"].([]any)
	if len(blocks) != 1 {
		t.Fatalf("expected only tool_use block, got %#v", blocks)
	}
	tb := blocks[0].(map[string]any)
	if tb["type"] != "tool_use" || tb["id"] != "call_9" || tb["name"] != "get_weather" {
		t.Fatalf("tool_use block wrong: %#v", tb)
	}
	input := tb["input"].(map[string]any)
	if input["city"] != "Paris" {
		t.Fatalf("tool input parse wrong: %#v", input)
	}
	if n, _ := anthInt(input["days"]); n != 2 {
		t.Fatalf("tool numeric input wrong: %#v", input)
	}
	if msg["stop_reason"] == "" {
		t.Fatalf("empty stop reason")
	}
	// length maps to max_tokens
	lenRaw := []byte(`{"choices":[{"message":{"role":"assistant","content":"x"},"finish_reason":"length"}]}`)
	msg, err = buildAnthropicMessageFromOpenAI(lenRaw, anthropicMeta{Model: "m1"})
	if err != nil || msg["stop_reason"] != "max_tokens" {
		t.Fatalf("length stop reason wrong: %v %#v", err, msg)
	}

	// Error conversion: OpenAI error JSON -> Anthropic error shape.
	errBody := anthropicErrorBody(401, []byte(`{"error":{"message":"bad key","type":"invalid_request_error","code":"invalid_api_key"}}`))
	var errRoot map[string]any
	_ = json.Unmarshal(errBody, &errRoot)
	if errRoot["type"] != "error" || errRoot["error"].(map[string]any)["type"] != "authentication_error" || errRoot["error"].(map[string]any)["message"] != "bad key" {
		t.Fatalf("error conversion wrong: %s", errBody)
	}
	already := []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
	if got := anthropicErrorBody(429, already); string(got) != string(already) {
		t.Fatalf("already Anthropic error should pass through: %s", got)
	}
}

func TestAnthropicResponseWriterStreamingGo(t *testing.T) {
	rec := httptest.NewRecorder()
	aw := newAnthropicResponseWriter(rec, true)
	aw.configure(anthropicMeta{Model: "m1", Stream: true, InputTokens: 7})
	aw.Header().Set("Content-Type", "text/event-stream")
	aw.WriteHeader(200)
	chunks := []string{
		"data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"Hel\"}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"get_weather\",\"arguments\":\"{\\\"city\\\":\"}}]}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"Paris\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n",
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":9}}\n\n",
		"data: [DONE]\n\n",
	}
	for _, c := range chunks {
		// Split writes at awkward boundaries to exercise partial SSE line buffering.
		mid := len(c) / 2
		if mid < 3 {
			mid = len(c)
		}
		if _, err := aw.Write([]byte(c[:mid])); err != nil {
			t.Fatalf("write 1: %v", err)
		}
		if _, err := aw.Write([]byte(c[mid:])); err != nil {
			t.Fatalf("write 2: %v", err)
		}
	}
	aw.finish()
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type wrong: %q", ct)
	}
	events := parseSSEEventsForTest(t, rec.Body.String())
	names := make([]string, 0, len(events))
	for _, ev := range events {
		names = append(names, ev.name)
	}
	wantNames := []string{"message_start", "content_block_start", "content_block_delta", "content_block_delta", "content_block_stop", "content_block_start", "content_block_delta", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}
	if strings.Join(names, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("event sequence wrong:\n got %v\nwant %v\nbody:\n%s", names, wantNames, rec.Body.String())
	}
	start := events[0].data["message"].(map[string]any)
	if start["model"] != "m1" || anthIntOf(start["usage"].(map[string]any)["input_tokens"]) != 7 {
		t.Fatalf("message_start wrong: %#v", start)
	}
	var text strings.Builder
	var toolJSON strings.Builder
	var toolID, toolName string
	for _, ev := range events {
		if delta, ok := ev.data["delta"].(map[string]any); ok {
			switch delta["type"] {
			case "text_delta":
				text.WriteString(anthStr(delta["text"]))
			case "input_json_delta":
				toolJSON.WriteString(anthStr(delta["partial_json"]))
			}
		}
		if cb, ok := ev.data["content_block"].(map[string]any); ok && cb["type"] == "tool_use" {
			toolID = anthStr(cb["id"])
			toolName = anthStr(cb["name"])
		}
	}
	if text.String() != "Hello" || toolID != "call_1" || toolName != "get_weather" {
		t.Fatalf("stream content wrong: text=%q tool=%q/%q", text.String(), toolID, toolName)
	}
	var input map[string]any
	if err := json.Unmarshal([]byte(toolJSON.String()), &input); err != nil || input["city"] != "Paris" {
		t.Fatalf("streamed tool JSON wrong: %q err=%v", toolJSON.String(), err)
	}
	md := events[len(events)-2].data
	if md["delta"].(map[string]any)["stop_reason"] != "tool_use" || anthIntOf(md["usage"].(map[string]any)["output_tokens"]) != 9 {
		t.Fatalf("message_delta wrong: %#v", md)
	}

	// Non-stream response with stream:true request synthesizes SSE.
	rec2 := httptest.NewRecorder()
	aw2 := newAnthropicResponseWriter(rec2, true)
	aw2.configure(anthropicMeta{Model: "m1", Stream: true, InputTokens: 3})
	aw2.Header().Set("Content-Type", "application/json")
	aw2.WriteHeader(200)
	_, _ = aw2.Write([]byte(`{"id":"c2","choices":[{"message":{"role":"assistant","content":"Fallback"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	aw2.finish()
	if ct := rec2.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("synthetic SSE content-type wrong: %q", ct)
	}
	ev2 := parseSSEEventsForTest(t, rec2.Body.String())
	if len(ev2) < 5 || ev2[0].name != "message_start" || ev2[len(ev2)-1].name != "message_stop" {
		t.Fatalf("synthetic SSE events wrong: %s", rec2.Body.String())
	}
}

type sseEventForTest struct {
	name string
	data map[string]any
}

func parseSSEEventsForTest(t *testing.T, body string) []sseEventForTest {
	t.Helper()
	out := []sseEventForTest{}
	var name string
	for _, block := range strings.Split(body, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		var dataLine string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "event:") {
				name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			}
			if strings.HasPrefix(line, "data:") {
				dataLine = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
		if dataLine == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(dataLine), &m); err != nil {
			t.Fatalf("invalid SSE JSON %q: %v", dataLine, err)
		}
		out = append(out, sseEventForTest{name: name, data: m})
		name = ""
	}
	return out
}

func anthIntOf(v any) int {
	n, _ := anthInt(v)
	return n
}

func TestAnthropicMessagesE2EGo(t *testing.T) {
	var mu sync.Mutex
	var lastPath string
	var lastBody map[string]any
	upstreamCalls := 0
	streamMode := "text"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		upstreamCalls++
		lastPath = r.URL.Path
		lastBody = req
		mode := streamMode
		mu.Unlock()
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			return
		}
		stream, _ := req["stream"].(bool)
		w.Header().Set("Content-Type", "application/json")
		if !stream {
			msgs, _ := req["messages"].([]any)
			if strings.Contains(fmt.Sprint(msgs), "USE_TOOL") {
				_, _ = io.WriteString(w, `{"id":"chatcmpl-e2e-tool","object":"chat.completion","model":"up-m1","choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_tool_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":6,"total_tokens":18}}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"chatcmpl-e2e","object":"chat.completion","model":"up-m1","choices":[{"index":0,"message":{"role":"assistant","content":"Hello from vLLM"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		writeChunk := func(s string) {
			_, _ = io.WriteString(w, s)
			if fl != nil {
				fl.Flush()
			}
		}
		if mode == "tool" {
			writeChunk("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Checking \"},\"finish_reason\":null}]}\n\n")
			writeChunk("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_stream_1\",\"type\":\"function\",\"function\":{\"name\":\"get_weather\",\"arguments\":\"{\\\"city\\\":\"}}]},\"finish_reason\":null}]}\n\n")
			writeChunk("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"Paris\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
			writeChunk("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":5}}\n\n")
			writeChunk("data: [DONE]\n\n")
			return
		}
		writeChunk("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Hello \"},\"finish_reason\":null}]}\n\n")
		writeChunk("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"stream\"},\"finish_reason\":\"stop\"}]}\n\n")
		writeChunk("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":2}}\n\n")
		writeChunk("data: [DONE]\n\n")
	}))
	defer up.Close()

	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"collector": map[string]any{"directIntervalMs": 500, "staleAfterMs": 5000},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"apiKeys":   map[string]any{"requireForInference": true},
		"rateLimit": map[string]any{"enabled": false},
	}
	_, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	admin := loginDefaultAdmin(t, base)
	st, _, b := doHTTP(t, http.MethodPost, base+"/api/keys", map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + admin}, map[string]any{"name": "claude-key"})
	if st != 200 {
		t.Fatalf("create key: %d %s", st, b)
	}
	var keyOut map[string]any
	_ = json.Unmarshal(b, &keyOut)
	secret, _ := keyOut["key"].(string)
	if secret == "" {
		t.Fatalf("missing key: %s", b)
	}
	anthHeaders := map[string]string{
		"Content-Type": "application/json", "x-api-key": secret, "anthropic-version": "2023-06-01",
	}

	// Missing API key returns Anthropic-shaped authentication_error.
	st, _, b = doHTTP(t, http.MethodPost, base+"/v1/messages", map[string]string{"Content-Type": "application/json", "anthropic-version": "2023-06-01"}, map[string]any{
		"model": "m1", "max_tokens": 16, "messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if st != 401 || !strings.Contains(string(b), `"type":"error"`) || !strings.Contains(string(b), `"authentication_error"`) {
		t.Fatalf("missing key should return Anthropic 401 error, got %d %s", st, b)
	}

	// Non-streaming /v1/messages: request translation and response translation.
	reqBody := map[string]any{
		"model": "m1", "max_tokens": 128, "system": "Be concise",
		"messages": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "Hello"},
		}}},
		"tools": []any{map[string]any{
			"name": "get_weather", "description": "Weather",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}},
		}},
		"tool_choice": map[string]any{"type": "auto"},
	}
	st, _, b = doHTTP(t, http.MethodPost, base+"/v1/messages", anthHeaders, reqBody)
	if st != 200 {
		t.Fatalf("non-stream /v1/messages failed: %d %s", st, b)
	}
	var anthResp map[string]any
	if err := json.Unmarshal(b, &anthResp); err != nil {
		t.Fatalf("decode Anthropic response: %v body=%s", err, b)
	}
	if anthResp["type"] != "message" || anthResp["role"] != "assistant" || anthResp["model"] != "m1" || anthResp["stop_reason"] != "end_turn" {
		t.Fatalf("Anthropic response header wrong: %s", b)
	}
	content := anthResp["content"].([]any)
	if len(content) != 1 || content[0].(map[string]any)["type"] != "text" || content[0].(map[string]any)["text"] != "Hello from vLLM" {
		t.Fatalf("Anthropic response content wrong: %s", b)
	}
	usage := anthResp["usage"].(map[string]any)
	if anthIntOf(usage["input_tokens"]) != 9 || anthIntOf(usage["output_tokens"]) != 4 {
		t.Fatalf("Anthropic usage wrong: %s", b)
	}
	mu.Lock()
	if lastPath != "/v1/chat/completions" {
		t.Fatalf("upstream path wrong: %q", lastPath)
	}
	upMsgs, _ := lastBody["messages"].([]any)
	if lastBody["model"] != "m1" || len(upMsgs) != 2 || upMsgs[0].(map[string]any)["role"] != "system" || upMsgs[0].(map[string]any)["content"] != "Be concise" {
		t.Fatalf("upstream OpenAI request wrong: %#v", lastBody)
	}
	if _, ok := lastBody["tools"]; !ok {
		t.Fatalf("upstream request missing tools: %#v", lastBody)
	}
	mu.Unlock()

	// Non-stream tool_use response.
	mu.Lock()
	upstreamCallsBeforeTool := upstreamCalls
	mu.Unlock()
	st, _, b = doHTTP(t, http.MethodPost, base+"/v1/messages", anthHeaders, map[string]any{
		"model": "m1", "max_tokens": 128,
		"messages": []any{map[string]any{"role": "user", "content": "USE_TOOL"}},
	})
	if st != 200 {
		t.Fatalf("tool /v1/messages failed: %d %s", st, b)
	}
	var toolResp map[string]any
	_ = json.Unmarshal(b, &toolResp)
	if toolResp["stop_reason"] != "tool_use" {
		t.Fatalf("tool response stop_reason wrong: %s", b)
	}
	toolContent := toolResp["content"].([]any)
	if len(toolContent) != 1 || toolContent[0].(map[string]any)["type"] != "tool_use" || toolContent[0].(map[string]any)["name"] != "get_weather" {
		t.Fatalf("tool response content wrong: %s", b)
	}
	if toolContent[0].(map[string]any)["input"].(map[string]any)["city"] != "Paris" {
		t.Fatalf("tool response input wrong: %s", b)
	}
	_ = upstreamCallsBeforeTool

	// count_tokens does not call upstream and returns input_tokens.
	mu.Lock()
	callsBeforeCount := upstreamCalls
	mu.Unlock()
	st, _, b = doHTTP(t, http.MethodPost, base+"/v1/messages/count_tokens", anthHeaders, reqBody)
	if st != 200 || !strings.Contains(string(b), `"input_tokens"`) {
		t.Fatalf("count_tokens failed: %d %s", st, b)
	}
	var countOut map[string]any
	_ = json.Unmarshal(b, &countOut)
	if anthIntOf(countOut["input_tokens"]) <= 0 {
		t.Fatalf("count_tokens wrong: %s", b)
	}
	mu.Lock()
	if upstreamCalls != callsBeforeCount {
		t.Fatalf("count_tokens should not call upstream")
	}
	mu.Unlock()

	// Streaming text.
	mu.Lock()
	streamMode = "text"
	mu.Unlock()
	st, _, b = doHTTP(t, http.MethodPost, base+"/v1/messages", anthHeaders, map[string]any{
		"model": "m1", "max_tokens": 64, "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "Hi"}},
	})
	if st != 200 {
		t.Fatalf("stream /v1/messages failed: %d %s", st, b)
	}
	streamBody := string(b)
	if !strings.Contains(streamBody, "event: message_start") || !strings.Contains(streamBody, "event: content_block_delta") || !strings.Contains(streamBody, "event: message_stop") {
		t.Fatalf("stream response missing Anthropic events: %s", streamBody)
	}
	if strings.Contains(streamBody, `"choices"`) {
		t.Fatalf("stream response leaked OpenAI format: %s", streamBody)
	}
	streamEvents := parseSSEEventsForTest(t, streamBody)
	var streamText strings.Builder
	for _, ev := range streamEvents {
		if delta, ok := ev.data["delta"].(map[string]any); ok && delta["type"] == "text_delta" {
			streamText.WriteString(anthStr(delta["text"]))
		}
	}
	if streamText.String() != "Hello stream" {
		t.Fatalf("streamed text wrong: %q body:\n%s", streamText.String(), streamBody)
	}
	lastEv := streamEvents[len(streamEvents)-2]
	if lastEv.name != "message_delta" || lastEv.data["delta"].(map[string]any)["stop_reason"] != "end_turn" || anthIntOf(lastEv.data["usage"].(map[string]any)["output_tokens"]) != 2 {
		t.Fatalf("stream message_delta wrong: %#v", lastEv)
	}
	mu.Lock()
	if lastBody["stream"] != true {
		t.Fatalf("upstream stream flag missing: %#v", lastBody)
	}
	if opts, ok := lastBody["stream_options"].(map[string]any); !ok || opts["include_usage"] != true {
		t.Fatalf("upstream stream_options wrong: %#v", lastBody)
	}
	mu.Unlock()

	// Streaming tool calls.
	mu.Lock()
	streamMode = "tool"
	mu.Unlock()
	st, _, b = doHTTP(t, http.MethodPost, base+"/v1/messages", anthHeaders, map[string]any{
		"model": "m1", "max_tokens": 64, "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "USE_TOOL"}},
	})
	if st != 200 {
		t.Fatalf("stream tool /v1/messages failed: %d %s", st, b)
	}
	toolSSE := parseSSEEventsForTest(t, string(b))
	var sseText, sseToolJSON strings.Builder
	var sseStop string
	for _, ev := range toolSSE {
		if delta, ok := ev.data["delta"].(map[string]any); ok {
			switch delta["type"] {
			case "text_delta":
				sseText.WriteString(anthStr(delta["text"]))
			case "input_json_delta":
				sseToolJSON.WriteString(anthStr(delta["partial_json"]))
			}
			if _, ok := delta["stop_reason"]; ok {
				sseStop = anthStr(delta["stop_reason"])
			}
		}
	}
	if sseText.String() != "Checking " || sseStop != "tool_use" {
		t.Fatalf("stream tool text/stop wrong: text=%q stop=%q body=%s", sseText.String(), sseStop, b)
	}
	var sseInput map[string]any
	if err := json.Unmarshal([]byte(sseToolJSON.String()), &sseInput); err != nil || sseInput["city"] != "Paris" {
		t.Fatalf("stream tool input wrong: %q err=%v body=%s", sseToolJSON.String(), err, b)
	}

	// Error response conversion (unknown model -> Anthropic not_found_error).
	st, _, b = doHTTP(t, http.MethodPost, base+"/v1/messages", anthHeaders, map[string]any{
		"model": "missing-model", "max_tokens": 16, "messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if st != 404 || !strings.Contains(string(b), `"type":"error"`) || !strings.Contains(string(b), `"not_found_error"`) {
		t.Fatalf("unknown model should return Anthropic 404 error, got %d %s", st, b)
	}

	// Anthropic-shaped /v1/models when anthropic-version header is present; OpenAI format otherwise.
	st, _, b = doHTTP(t, http.MethodGet, base+"/v1/models", map[string]string{"x-api-key": secret, "anthropic-version": "2023-06-01"}, nil)
	if st != 200 {
		t.Fatalf("anthropic models list failed: %d %s", st, b)
	}
	var modelsResp map[string]any
	_ = json.Unmarshal(b, &modelsResp)
	data, _ := modelsResp["data"].([]any)
	if len(data) != 1 || data[0].(map[string]any)["type"] != "model" || data[0].(map[string]any)["id"] != "m1" || modelsResp["has_more"] != false {
		t.Fatalf("anthropic models list shape wrong: %s", b)
	}
	st, _, b = doHTTP(t, http.MethodGet, base+"/v1/models", map[string]string{"x-api-key": secret}, nil)
	if st != 200 || !strings.Contains(string(b), `"object":"list"`) {
		t.Fatalf("OpenAI models list regressed: %d %s", st, b)
	}
}
