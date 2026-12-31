package app

import (
	"encoding/json"
	"strings"
)

// DerivePrefixKey builds a SHA-256 fingerprint of the prompt prefix used for soft prefix-cache routing.
// It hashes at most prefixChars runes of the request's system/instructions/tools + message/prompt text
// and returns "" when the prefix is shorter than minChars (short prompts gain little from cache reuse
// and should not be pinned to a single upstream).
func DerivePrefixKey(info AnalyzeResult, model string, prefixChars, minChars int) string {
	if info.JSONMap == nil || model == "" {
		return ""
	}
	if prefixChars <= 0 {
		prefixChars = 1024
	}
	if minChars < 1 {
		minChars = 128
	}
	var b strings.Builder
	remaining := prefixChars
	appendText := func(s string) bool {
		if remaining <= 0 || s == "" {
			return remaining <= 0
		}
		r := []rune(s)
		if len(r) > remaining {
			r = r[:remaining]
		}
		b.WriteString(string(r))
		remaining -= len(r)
		return remaining <= 0
	}
	appendJSON := func(key string) bool {
		v, exists := info.JSONMap[key]
		if !exists || v == nil {
			return false
		}
		raw, err := json.Marshal(v)
		if err != nil || len(raw) == 0 {
			return false
		}
		return appendText(string(raw))
	}
	done := false
	if sys, ok := info.JSONMap["system"].(string); ok && sys != "" {
		done = appendText(sys + "\n")
	} else if sys, exists := info.JSONMap["system"]; exists && sys != nil {
		done = appendText(contentText(sys, 0) + "\n")
	}
	if !done {
		if ins, ok := info.JSONMap["instructions"].(string); ok && ins != "" {
			done = appendText(ins + "\n")
		}
	}
	// Tool/function definitions are part of the prompt prefix in chat templates.
	if !done {
		if _, exists := info.JSONMap["tools"]; exists {
			if appendJSON("tools") {
				done = true
			} else {
				appendText("\n")
			}
		}
	}
	if !done {
		if _, exists := info.JSONMap["functions"]; exists {
			if appendJSON("functions") {
				done = true
			} else {
				appendText("\n")
			}
		}
	}
	if !done {
		if msgs, ok := info.JSONMap["messages"].([]any); ok {
			for _, raw := range msgs {
				if done {
					break
				}
				m, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				role, _ := m["role"].(string)
				appendText(role + ":")
				text := contentText(m["content"], 0)
				if text == "" {
					if s, ok := m["text"].(string); ok {
						text = s
					}
				}
				if appendText(text + "\n") {
					done = true
				}
				if toolCalls, exists := m["tool_calls"]; exists && toolCalls != nil && !done {
					if rawTC, err := json.Marshal(toolCalls); err == nil {
						if appendText(string(rawTC)) {
							done = true
						}
					}
				}
			}
		}
	}
	if !done {
		if p, exists := info.JSONMap["prompt"]; exists && p != nil {
			if appendText(contentText(p, 0)) {
				done = true
			}
		}
	}
	if !done {
		if in, exists := info.JSONMap["input"]; exists && in != nil {
			appendText(contentText(in, 0))
		}
	}
	text := b.String()
	runes := []rune(text)
	if len(runes) < minChars {
		return ""
	}
	if len(runes) > prefixChars {
		runes = runes[:prefixChars]
	}
	return affinityHashKey(model, "prefix", string(runes))
}
