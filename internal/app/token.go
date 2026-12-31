package app

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	asciiCharsPerToken    = 3.8
	nonASCIICharsPerToken = 1.45
	imageTokens           = 256
)

type tokenAcc struct {
	ascii    int
	nonASCII int
	chars    int
	overhead int
	images   int
}

type AnalyzeResult struct {
	Model        string
	Stream       bool
	PromptTokens int
	TextChars    int
	RawBytes     int
	Images       int
	MaxTokens    *float64
	Parsed       bool
	JSONMap      map[string]any
}

func countString(s string, acc *tokenAcc) {
	for _, r := range s {
		if r <= 127 {
			acc.ascii++
		} else {
			acc.nonASCII++
		}
	}
	acc.chars += utf8.RuneCountInString(s)
}

func countJSON(value any, acc *tokenAcc) {
	if value == nil {
		return
	}
	var s string
	if str, ok := value.(string); ok {
		s = str
	} else {
		if b, err := json.Marshal(value); err == nil {
			s = string(b)
		}
	}
	if s != "" {
		countString(s, acc)
	}
}

var imageTypeRe = regexp.MustCompile(`(?i)image`)
var avTypeRe = regexp.MustCompile(`(?i)(audio|video)`)
var base64Re = regexp.MustCompile(`^[A-Za-z0-9+/=]+$`)

func collectContent(content any, acc *tokenAcc, depth int) {
	if content == nil || depth > 8 {
		return
	}
	switch v := content.(type) {
	case string:
		countString(v, acc)
		return
	case []any:
		for _, item := range v {
			collectContent(item, acc, depth+1)
		}
		return
	case json.Number, float64, int:
		acc.overhead++
		return
	case map[string]any:
		if t, ok := v["type"].(string); ok && t != "" {
			if imageTypeRe.MatchString(t) {
				acc.images++
				return
			}
			if avTypeRe.MatchString(t) {
				acc.overhead += 128
				return
			}
		}
		counted := false
		if s, ok := v["text"].(string); ok {
			countString(s, acc)
			counted = true
		} else if txt, ok := v["text"]; ok && txt != nil {
			if _, isMap := txt.(map[string]any); isMap {
				collectContent(txt, acc, depth+1)
				counted = true
			} else if _, isArr := txt.([]any); isArr {
				collectContent(txt, acc, depth+1)
				counted = true
			}
		}
		if s, ok := v["input_text"].(string); ok {
			countString(s, acc)
			counted = true
		}
		if c, ok := v["content"]; ok && c != nil {
			collectContent(c, acc, depth+1)
			counted = true
		}
		if !counted {
			if _, ok := v["image_url"]; ok {
				acc.images++
				return
			}
		}
		if !counted {
			clone := map[string]any{}
			for k, val := range v {
				if s, ok := val.(string); ok {
					if strings.HasPrefix(s, "data:") {
						continue
					}
					if len(s) > 4096 {
						sample := s
						if len(sample) > 200 {
							sample = sample[:200]
						}
						if base64Re.MatchString(sample) {
							continue
						}
					}
				}
				clone[k] = val
			}
			countJSON(clone, acc)
		}
	}
}

func collectMessage(msg any, acc *tokenAcc) {
	m, ok := msg.(map[string]any)
	if !ok {
		return
	}
	acc.overhead += 4
	if s, ok := m["content"].(string); ok {
		countString(s, acc)
	} else if c, exists := m["content"]; exists && c != nil {
		collectContent(c, acc, 0)
	}
	if s, ok := m["reasoning_content"].(string); ok {
		countString(s, acc)
	}
	if s, ok := m["name"].(string); ok {
		countString(s, acc)
	}
	if v, ok := m["tool_calls"]; ok && v != nil {
		countJSON(v, acc)
		acc.overhead += 4
	}
	if v, ok := m["function_call"]; ok && v != nil {
		countJSON(v, acc)
		acc.overhead += 4
	}
}

func collectResponsesInput(input any, acc *tokenAcc, depth int) {
	if input == nil || depth > 8 {
		return
	}
	switch v := input.(type) {
	case string:
		countString(v, acc)
		acc.overhead += 4
		return
	case []any:
		for _, item := range v {
			collectResponsesInput(item, acc, depth+1)
		}
		return
	case map[string]any:
		if t, ok := v["type"].(string); ok && imageTypeRe.MatchString(t) {
			acc.images++
			return
		}
		acc.overhead += 4
		counted := false
		if c, ok := v["content"]; ok {
			collectContent(c, acc, depth+1)
			counted = true
		}
		if s, ok := v["text"].(string); ok {
			countString(s, acc)
			counted = true
		}
		if s, ok := v["output"].(string); ok {
			countString(s, acc)
			counted = true
		} else if out, ok := v["output"]; ok && out != nil {
			collectContent(out, acc, depth+1)
			counted = true
		}
		if s, ok := v["arguments"].(string); ok {
			countString(s, acc)
			counted = true
		}
		if !counted {
			countJSON(v, acc)
		}
	}
}

func collectPrompt(prompt any, acc *tokenAcc) {
	if prompt == nil {
		return
	}
	switch v := prompt.(type) {
	case string:
		countString(v, acc)
		acc.overhead += 4
	case []any:
		allNumbers := len(v) > 0
		for _, x := range v {
			switch x.(type) {
			case json.Number, float64, int:
			default:
				allNumbers = false
			}
		}
		if allNumbers {
			acc.overhead += len(v)
			return
		}
		for _, item := range v {
			switch x := item.(type) {
			case json.Number, float64, int:
				acc.overhead++
			case string:
				countString(x, acc)
				acc.overhead += 4
			case map[string]any:
				collectPrompt(x, acc)
			}
		}
	}
}

func accToTokens(acc *tokenAcc) int {
	v := float64(acc.ascii)/asciiCharsPerToken +
		float64(acc.nonASCII)/nonASCIICharsPerToken +
		float64(acc.overhead) +
		float64(acc.images*imageTokens)
	n := int(math.Round(v))
	if n < 1 {
		n = 1
	}
	return n
}

var modelTextRe = regexp.MustCompile(`"model"\s*:\s*"((?:\\.|[^"\\])*)"`)
var streamTextRe = regexp.MustCompile(`"stream"\s*:\s*true\b`)
var maxTokensRe = regexp.MustCompile(`"max_(?:completion_)?tokens"\s*:\s*(\d+)`)

func extractModelFromText(text string) string {
	m := modelTextRe.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	var unquoted string
	if err := json.Unmarshal([]byte(`"`+m[1]+`"`), &unquoted); err == nil {
		return strings.TrimSpace(unquoted)
	}
	return strings.TrimSpace(m[1])
}

func decodeJSONUseNumber(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func analyzeRequest(raw []byte) AnalyzeResult {
	rawBytes := len(raw)
	text := string(raw)
	decoded, err := decodeJSONUseNumber(raw)
	root, isMap := decoded.(map[string]any)
	if err != nil || !isMap {
		model := extractModelFromText(text)
		stream := streamTextRe.MatchString(text)
		var maxTokens *float64
		if m := maxTokensRe.FindStringSubmatch(text); m != nil {
			if v, err := parseDigitsFloat(m[1]); err == nil {
				maxTokens = &v
			}
		}
		tokens := int(math.Round(float64(rawBytes) / 3.5))
		if tokens < 1 {
			tokens = 1
		}
		return AnalyzeResult{
			Model: model, Stream: stream, PromptTokens: tokens,
			TextChars: utf8.RuneCountInString(text), RawBytes: rawBytes,
			MaxTokens: maxTokens, Parsed: false,
		}
	}
	model := ""
	if s, ok := root["model"].(string); ok {
		model = strings.TrimSpace(s)
	}
	stream, _ := root["stream"].(bool)
	acc := &tokenAcc{}
	if msgs, ok := root["messages"].([]any); ok {
		for _, msg := range msgs {
			collectMessage(msg, acc)
		}
	}
	if sys, ok := root["system"].(string); ok {
		countString(sys, acc)
		acc.overhead += 4
	} else if sys, exists := root["system"]; exists && sys != nil {
		collectContent(sys, acc, 0)
	}
	if p, exists := root["prompt"]; exists {
		collectPrompt(p, acc)
	}
	if in, exists := root["input"]; exists {
		collectResponsesInput(in, acc, 0)
	}
	if s, ok := root["instructions"].(string); ok {
		countString(s, acc)
		acc.overhead += 4
	}
	if t, exists := root["tools"]; exists && t != nil {
		countJSON(t, acc)
		acc.overhead += 8
	}
	if f, exists := root["functions"]; exists && f != nil {
		countJSON(f, acc)
		acc.overhead += 8
	}
	if msgs, ok := root["messages"].([]any); ok && len(msgs) == 0 {
		_, hasPrompt := root["prompt"]
		_, hasInput := root["input"]
		if !hasPrompt && !hasInput {
			acc.overhead += 3
		}
	}
	var maxTokens *float64
	for _, key := range []string{"max_completion_tokens", "max_tokens", "max_output_tokens"} {
		if v, ok := root[key]; ok {
			n, valid := toFloat(v)
			if valid && n > 0 {
				maxTokens = &n
				break
			}
		}
	}
	return AnalyzeResult{
		Model: model, Stream: stream, PromptTokens: accToTokens(acc),
		TextChars: acc.chars, RawBytes: rawBytes, Images: acc.images,
		MaxTokens: maxTokens, Parsed: true, JSONMap: root,
	}
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case int:
		return float64(x), true
	case string:
		f, err := strconvParseFloat(strings.TrimSpace(x))
		return f, err == nil
	}
	return 0, false
}

func strconvParseFloat(s string) (float64, error) {
	return strconv.ParseFloat(s, 64)
}

func parseDigitsFloat(s string) (float64, error) {
	return strconv.ParseFloat(s, 64)
}
