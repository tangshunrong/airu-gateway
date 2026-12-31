package app

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

const (
	maxSSELineBytes       = 256 * 1024
	maxNonstreamUsageBody = 2 * 1024 * 1024
)

type UsageInfo struct {
	CompletionTokens      int  `json:"completionTokens"`
	PromptTokens          *int `json:"promptTokens"`
	CachedTokens          int  `json:"cachedTokens,omitempty"`
	AudioPromptTokens     int  `json:"audioPromptTokens,omitempty"`
	AudioCompletionTokens int  `json:"audioCompletionTokens,omitempty"`
	Estimated             bool `json:"estimated"`
	TotalBytes            int  `json:"totalBytes"`
}

type usageObserver struct {
	isStream        bool
	lineBuf         []byte
	nonstream       bytes.Buffer
	truncated       bool
	ascii           int
	nonASCII        int
	hasExact        bool
	exact           int
	hasPrompt       bool
	prompt          int
	cachedTokens    int
	audioPrompt     int
	audioCompletion int
	totalBytes      int
	finished        bool
	result          UsageInfo
}

func newUsageObserver(isStream bool) *usageObserver {
	return &usageObserver{isStream: isStream}
}

func (o *usageObserver) addText(s string) {
	for _, r := range s {
		if r <= 127 {
			o.ascii++
		} else {
			o.nonASCII++
		}
	}
}

func (o *usageObserver) addContentValue(v any) {
	switch x := v.(type) {
	case string:
		o.addText(x)
	case float64:
		o.addText(strconv.FormatFloat(x, 'f', -1, 64))
	case []any:
		for _, item := range x {
			switch it := item.(type) {
			case string:
				o.addText(it)
			case map[string]any:
				if s, ok := it["text"].(string); ok {
					o.addText(s)
				} else if s, ok := it["content"].(string); ok {
					o.addText(s)
				}
			}
		}
	}
}

func usageNum(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}

type usageDetail struct {
	completion      int
	prompt          *int
	cached          int
	audioPrompt     int
	audioCompletion int
}

func nonNegIntFromMap(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	if v, ok := usageNum(m[key]); ok && v >= 0 {
		return int(math.Round(v))
	}
	return 0
}

func pickUsageDetails(obj map[string]any) (usageDetail, bool) {
	var d usageDetail
	if obj == nil {
		return d, false
	}
	u, _ := obj["usage"].(map[string]any)
	if u == nil {
		if resp, ok2 := obj["response"].(map[string]any); ok2 {
			u, _ = resp["usage"].(map[string]any)
		}
	}
	if u == nil {
		return d, false
	}
	var out float64
	var hasOut bool
	if v, ok2 := usageNum(u["completion_tokens"]); ok2 {
		out, hasOut = v, true
	} else if v, ok2 := usageNum(u["output_tokens"]); ok2 {
		out, hasOut = v, true
	}
	if !hasOut || out < 0 {
		return d, false
	}
	d.completion = int(math.Round(out))
	if v, ok2 := usageNum(u["prompt_tokens"]); ok2 && v >= 0 {
		p := int(math.Round(v))
		d.prompt = &p
	} else if v, ok2 := usageNum(u["input_tokens"]); ok2 && v >= 0 {
		p := int(math.Round(v))
		d.prompt = &p
	}
	pd, _ := u["prompt_tokens_details"].(map[string]any)
	if pd == nil {
		pd, _ = u["input_tokens_details"].(map[string]any)
	}
	if pd == nil {
		pd, _ = u["prompt_tokens_details"].(map[string]any)
	}
	if cached := nonNegIntFromMap(pd, "cached_tokens"); cached > 0 {
		d.cached = cached
	} else if cached := nonNegIntFromMap(u, "cached_tokens"); cached > 0 {
		d.cached = cached
	}
	if ap := nonNegIntFromMap(pd, "audio_tokens"); ap > 0 {
		d.audioPrompt = ap
	} else if ap := nonNegIntFromMap(u, "audio_tokens"); ap > 0 {
		d.audioPrompt = ap
	}
	cd, _ := u["completion_tokens_details"].(map[string]any)
	if cd == nil {
		cd, _ = u["output_tokens_details"].(map[string]any)
	}
	if ac := nonNegIntFromMap(cd, "audio_tokens"); ac > 0 {
		d.audioCompletion = ac
	}
	return d, true
}

func pickUsageMap(obj map[string]any) (completion int, prompt *int, ok bool) {
	d, ok := pickUsageDetails(obj)
	return d.completion, d.prompt, ok
}

func (o *usageObserver) collectContentFromObject(obj map[string]any) {
	if obj == nil {
		return
	}
	if choices, ok := obj["choices"].([]any); ok {
		for _, ch := range choices {
			choice, _ := ch.(map[string]any)
			if choice == nil {
				continue
			}
			var src map[string]any
			if d, ok2 := choice["delta"].(map[string]any); ok2 {
				src = d
			} else if m, ok2 := choice["message"].(map[string]any); ok2 {
				src = m
			} else {
				src = choice
			}
			o.addContentValue(src["content"])
			if _, hasContent := src["content"]; !hasContent {
				if s, ok2 := src["text"].(string); ok2 {
					o.addText(s)
				}
			}
			o.addContentValue(src["reasoning_content"])
			o.addContentValue(src["reasoning"])
			if fc, ok2 := src["function_call"].(map[string]any); ok2 {
				o.addContentValue(fc["arguments"])
			}
			if tcs, ok2 := src["tool_calls"].([]any); ok2 {
				for _, tc := range tcs {
					tcm, _ := tc.(map[string]any)
					if tcm == nil {
						continue
					}
					if fn, ok3 := tcm["function"].(map[string]any); ok3 {
						o.addContentValue(fn["arguments"])
					} else {
						o.addContentValue(tcm["arguments"])
					}
				}
			}
			if _, hasDelta := choice["delta"]; !hasDelta {
				if _, hasMsg := choice["message"]; !hasMsg {
					if s, ok2 := choice["text"].(string); ok2 {
						o.addText(s)
					}
				}
			}
		}
	}
	if s, ok := obj["output_text"].(string); ok {
		o.addText(s)
	}
	if outputs, ok := obj["output"].([]any); ok {
		for _, item := range outputs {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			if s, ok2 := m["content"].(string); ok2 {
				o.addText(s)
			} else if arr, ok2 := m["content"].([]any); ok2 {
				for _, part := range arr {
					if pm, ok3 := part.(map[string]any); ok3 {
						if s, ok4 := pm["text"].(string); ok4 {
							o.addText(s)
						}
					}
				}
			}
		}
	}
}

func (o *usageObserver) handleParsedObject(obj map[string]any) {
	if obj == nil {
		return
	}
	if d, ok := pickUsageDetails(obj); ok {
		o.hasExact = true
		o.exact = d.completion
		if d.prompt != nil {
			o.hasPrompt = true
			o.prompt = *d.prompt
		}
		if d.cached > 0 {
			o.cachedTokens = d.cached
		}
		if d.audioPrompt > 0 {
			o.audioPrompt = d.audioPrompt
		}
		if d.audioCompletion > 0 {
			o.audioCompletion = d.audioCompletion
		}
	}
	if o.isStream {
		o.collectContentFromObject(obj)
	}
}

func (o *usageObserver) processSSELine(line string) {
	text := strings.TrimSpace(line)
	if text == "" {
		return
	}
	if strings.HasPrefix(text, "data:") {
		text = strings.TrimSpace(text[5:])
	}
	if text == "" || text == "[DONE]" {
		return
	}
	if text[0] != '{' && text[0] != '[' {
		return
	}
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return
	}
	if m, ok := v.(map[string]any); ok {
		o.handleParsedObject(m)
	}
}

func (o *usageObserver) feedNonstream(buf []byte) {
	if o.truncated {
		return
	}
	if o.nonstream.Len()+len(buf) > maxNonstreamUsageBody {
		remain := maxNonstreamUsageBody - o.nonstream.Len()
		if remain > 0 {
			o.nonstream.Write(buf[:remain])
		}
		o.truncated = true
		return
	}
	o.nonstream.Write(buf)
}

func (o *usageObserver) Feed(chunk []byte) {
	if o.finished || len(chunk) == 0 {
		return
	}
	o.totalBytes += len(chunk)
	if o.isStream {
		if len(o.lineBuf) == 0 && o.ascii == 0 && o.nonASCII == 0 && !o.hasExact && o.nonstream.Len() == 0 {
			head := strings.TrimSpace(string(chunk[:minInt(len(chunk), 16)]))
			if strings.HasPrefix(head, "{") {
				o.isStream = false
			}
		}
		if !o.isStream {
			o.feedNonstream(chunk)
			o.processSSEBuffer()
			return
		}
		o.lineBuf = append(o.lineBuf, chunk...)
		for {
			idx := bytes.IndexByte(o.lineBuf, '\n')
			if idx < 0 {
				break
			}
			line := strings.TrimSuffix(string(o.lineBuf[:idx]), "\r")
			o.lineBuf = o.lineBuf[idx+1:]
			o.processSSELine(line)
		}
		if len(o.lineBuf) > maxSSELineBytes {
			o.lineBuf = append([]byte(nil), o.lineBuf[len(o.lineBuf)-4096:]...)
		}
		return
	}
	o.feedNonstream(chunk)
}

func (o *usageObserver) processSSEBuffer() {
	// 非流式兼容模式：只在 Finish 时解析（此处不做处理，避免重复累计）
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (o *usageObserver) Finish() UsageInfo {
	if o.finished {
		return o.result
	}
	o.finished = true
	if o.isStream {
		if len(o.lineBuf) > 0 {
			rest := strings.TrimSuffix(string(o.lineBuf), "\r")
			for _, line := range strings.Split(rest, "\n") {
				o.processSSELine(strings.TrimSuffix(line, "\r"))
			}
			o.lineBuf = nil
		}
	} else {
		text := o.nonstream.String()
		trimmed := strings.TrimSpace(text)
		parsed := false
		if trimmed != "" {
			var v any
			if err := json.Unmarshal([]byte(trimmed), &v); err == nil {
				parsed = true
				if m, ok := v.(map[string]any); ok {
					if d, ok2 := pickUsageDetails(m); ok2 {
						o.hasExact = true
						o.exact = d.completion
						if d.prompt != nil {
							o.hasPrompt = true
							o.prompt = *d.prompt
						}
						if d.cached > 0 {
							o.cachedTokens = d.cached
						}
						if d.audioPrompt > 0 {
							o.audioPrompt = d.audioPrompt
						}
						if d.audioCompletion > 0 {
							o.audioCompletion = d.audioCompletion
						}
					} else {
						o.collectContentFromObject(m)
					}
				}
			}
		}
		if !parsed && !o.hasExact {
			o.addText(text)
		}
	}
	completion := 0
	estimated := !o.hasExact
	if o.hasExact {
		completion = o.exact
	} else if o.ascii > 0 || o.nonASCII > 0 {
		completion = int(math.Round(float64(o.ascii)/asciiCharsPerToken + float64(o.nonASCII)/nonASCIICharsPerToken))
	}
	if completion < 0 {
		completion = 0
	}
	var promptPtr *int
	if o.hasPrompt {
		p := o.prompt
		promptPtr = &p
	}
	o.result = UsageInfo{
		CompletionTokens: completion, PromptTokens: promptPtr, CachedTokens: o.cachedTokens,
		AudioPromptTokens: o.audioPrompt, AudioCompletionTokens: o.audioCompletion,
		Estimated: estimated, TotalBytes: o.totalBytes,
	}
	return o.result
}
