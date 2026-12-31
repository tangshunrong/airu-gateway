// Command mockllm is a small stdlib-only OpenAI-compatible mock upstream used
// by the local demo, load testing and UI development. It implements enough of
// /v1/models, /v1/chat/completions (streaming + tool calls), /v1/embeddings,
// /v1/responses and a vLLM-style /metrics endpoint to exercise Airu.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
	Tools    []any         `json:"tools"`
}

type server struct {
	host      string
	port      int
	startedAt time.Time
	requests  atomic.Int64
	inflight  atomic.Int64
}

func textOf(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	if arr, ok := content.([]any); ok {
		var b strings.Builder
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) modelsWanted() []string {
	return []string{"demo-chat", "demo-small", "demo-embed"}
}

func (s *server) handleModels(w http.ResponseWriter, r *http.Request) {
	data := make([]map[string]any, 0, 3)
	for _, id := range s.modelsWanted() {
		data = append(data, map[string]any{"id": id, "object": "model", "owned_by": "mockllm"})
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data})
}

func (s *server) chatResponse(model string, req chatRequest) (string, []map[string]any, int, int) {
	last := ""
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			last = textOf(req.Messages[i].Content)
			break
		}
	}
	if last == "" {
		last = "hello"
	}
	promptTokens := len([]rune(last))/4 + 8
	if len(req.Tools) > 0 {
		name := "get_weather"
		args := `{"city":"Paris"}`
		tc := []map[string]any{{"id": "call_demo_1", "type": "function", "function": map[string]any{"name": name, "arguments": args}}}
		return "", tc, promptTokens, 24
	}
	if strings.Contains(last, "中文") || strings.Contains(strings.ToLower(last), "chinese") {
		return "你好！我是 Airu 演示用的 Mock LLM，用于验证流式输出、路由、指标与计费。", nil, promptTokens, 42
	}
	if len([]rune(last)) > 120 {
		last = string([]rune(last)[:120]) + "…"
	}
	return fmt.Sprintf("Mock reply from %s: I received %q. This is a deterministic demo response served by Airu's mock upstream.", model, last), nil, promptTokens, 30
}

func (s *server) handleChat(w http.ResponseWriter, r *http.Request) {
	var req chatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": map[string]any{"message": "invalid JSON", "type": "invalid_request_error"}})
		return
	}
	if req.Model == "" {
		req.Model = "demo-chat"
	}
	content, toolCalls, promptTokens, completionTokens := s.chatResponse(req.Model, req)
	if req.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		fl, _ := w.(http.Flusher)
		if toolCalls != nil {
			payload, _ := json.Marshal(map[string]any{"id": "chatcmpl-mock", "object": "chat.completion.chunk", "model": req.Model, "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": toolCalls[0]["id"], "type": "function", "function": toolCalls[0]["function"]}}}, "finish_reason": nil}}})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			if fl != nil {
				fl.Flush()
			}
		} else {
			runes := []rune(content)
			for i := 0; i < len(runes); i += 6 {
				end := i + 6
				if end > len(runes) {
					end = len(runes)
				}
				payload, _ := json.Marshal(map[string]any{"id": "chatcmpl-mock", "object": "chat.completion.chunk", "model": req.Model, "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": string(runes[i:end])}, "finish_reason": nil}}})
				_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
				if fl != nil {
					fl.Flush()
				}
				time.Sleep(8 * time.Millisecond)
			}
		}
		usage, _ := json.Marshal(map[string]any{"id": "chatcmpl-mock", "object": "chat.completion.chunk", "model": req.Model, "choices": []any{}, "usage": map[string]any{"prompt_tokens": promptTokens, "completion_tokens": completionTokens, "total_tokens": promptTokens + completionTokens}})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", usage)
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if fl != nil {
			fl.Flush()
		}
		return
	}
	msg := map[string]any{"role": "assistant", "content": content}
	if toolCalls != nil {
		msg["content"] = nil
		msg["tool_calls"] = toolCalls
	}
	writeJSON(w, 200, map[string]any{
		"id": "chatcmpl-mock", "object": "chat.completion", "created": time.Now().Unix(), "model": req.Model,
		"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": map[bool]string{true: "tool_calls", false: "stop"}[toolCalls != nil]}},
		"usage":   map[string]any{"prompt_tokens": promptTokens, "completion_tokens": completionTokens, "total_tokens": promptTokens + completionTokens},
	})
}

func (s *server) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model string `json:"model"`
		Input any    `json:"input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": map[string]any{"message": "invalid JSON"}})
		return
	}
	inputs := []string{}
	switch v := req.Input.(type) {
	case string:
		inputs = append(inputs, v)
	case []any:
		for _, it := range v {
			if s, ok := it.(string); ok {
				inputs = append(inputs, s)
			}
		}
	}
	if len(inputs) == 0 {
		inputs = []string{""}
	}
	data := make([]map[string]any, 0, len(inputs))
	for i, in := range inputs {
		var seed uint32 = 2166136261
		for _, b := range []byte(in) {
			seed ^= uint32(b)
			seed *= 16777619
		}
		vec := make([]float64, 8)
		for d := range vec {
			vec[d] = math.Round(math.Sin(float64(seed+uint32(d)*97))*1000) / 1000
		}
		data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": vec})
	}
	promptTokens := 0
	for _, in := range inputs {
		promptTokens += len([]rune(in))/4 + 1
	}
	writeJSON(w, 200, map[string]any{"object": "list", "model": req.Model, "data": data, "usage": map[string]any{"prompt_tokens": promptTokens, "total_tokens": promptTokens}})
}

func (s *server) handleResponses(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model        string `json:"model"`
		Input        any    `json:"input"`
		Instructions string `json:"instructions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"error": map[string]any{"message": "invalid JSON"}})
		return
	}
	input := textOf(req.Input)
	if input == "" {
		input = "hello"
	}
	text := fmt.Sprintf("Mock Responses API reply from %s: %s", req.Model, input)
	if req.Model == "" {
		text = "Mock Responses API reply: " + input
	}
	writeJSON(w, 200, map[string]any{
		"id": "resp_mock", "object": "response", "model": req.Model, "status": "completed",
		"output_text": text,
		"output":      []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}}},
		"usage":       map[string]any{"input_tokens": len([]rune(input))/4 + 2, "output_tokens": len([]rune(text))/4 + 2, "total_tokens": (len([]rune(input))+len([]rune(text)))/4 + 4},
	})
}

func (s *server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UnixNano()
	inflight := float64(s.inflight.Load())
	queued := math.Mod(float64(s.requests.Load()), 4)
	if inflight == 0 && queued > 0 {
		queued = 0
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	phase := float64(now%int64(time.Minute)) / float64(time.Minute) * 2 * math.Pi
	kv := 0.42 + 0.22*math.Sin(phase)
	util := 0.35 + 0.25*math.Sin(phase+1.2)
	if inflight > 0 {
		util += 0.12
	}
	if util > 0.98 {
		util = 0.98
	}
	fmt.Fprintf(w, "# HELP vllm:num_requests_running Number of running requests.\n# TYPE vllm:num_requests_running gauge\nvllm:num_requests_running %.0f\n", inflight)
	fmt.Fprintf(w, "# HELP vllm:num_requests_waiting Number of waiting requests.\n# TYPE vllm:num_requests_waiting gauge\nvllm:num_requests_waiting %.0f\n", queued)
	fmt.Fprintf(w, "vllm:gpu_cache_usage_perc %.4f\n", kv)
	fmt.Fprintf(w, "vllm:prefix_cache_hit_rate %.4f\n", 0.55+0.25*math.Cos(phase))
	fmt.Fprintf(w, "npu_utilization_ratio %.4f\n", util)
	fmt.Fprintf(w, "npu_memory_hbm_used_ratio %.4f\n", 0.5+0.15*math.Sin(phase+0.5))
	fmt.Fprintf(w, "npu_temperature_celsius %.1f\n", 52+6*math.Sin(phase))
	fmt.Fprintf(w, "vllm:generation_tokens_total %d\n", s.requests.Load()*30)
	fmt.Fprintf(w, "vllm:prompt_tokens_total %d\n", s.requests.Load()*45)
}

func main() {
	host := flag.String("host", "0.0.0.0", "listen host")
	port := flag.Int("port", 9000, "listen port")
	flag.Parse()
	s := &server{host: *host, port: *port, startedAt: time.Now()}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "service": "mockllm", "uptimeSec": int(time.Since(time.Now()).Seconds())})
	})
	mux.HandleFunc("/v1/models", s.handleModels)
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		s.inflight.Add(1)
		defer s.inflight.Add(-1)
		s.handleChat(w, r)
	})
	mux.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) { s.requests.Add(1); s.handleEmbeddings(w, r) })
	mux.HandleFunc("/v1/responses", func(w http.ResponseWriter, r *http.Request) { s.requests.Add(1); s.handleResponses(w, r) })
	mux.HandleFunc("/metrics", s.handleMetrics)
	addr := fmt.Sprintf("%s:%d", *host, *port)
	log.Printf("mockllm listening on http://%s", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
