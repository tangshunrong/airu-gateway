package app

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

const (
	affinityKeyTTLDefault    = int64(1800000)
	affinityKeyMaxDefault    = 20000
	affinityIDValueMaxLength = 512
)

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func affinityHashKey(model, kind, value string) string {
	return sha256Hex(model + "\x00" + kind + "\x00" + value)
}

func trimAffinityID(value any) string {
	switch v := value.(type) {
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return ""
		}
		if len([]rune(s)) > affinityIDValueMaxLength {
			s = string([]rune(s)[:affinityIDValueMaxLength])
		}
		return s
	case json.Number:
		return v.String()
	case float64:
		return formatFloatNoExp(v)
	}
	return ""
}

func formatFloatNoExp(v float64) string {
	// 与 JS String(Number) 接近的整数/小数表示
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func firstAffinityHeader(headers http.Header, names []string) string {
	if headers == nil || len(names) == 0 {
		return ""
	}
	for _, rawName := range names {
		name := strings.TrimSpace(rawName)
		if name == "" {
			continue
		}
		var values []string
		for k, vals := range headers {
			if strings.EqualFold(k, name) {
				values = append(values, vals...)
			}
		}
		for _, v := range values {
			if id := trimAffinityID(v); id != "" {
				return id
			}
		}
	}
	return ""
}

func getPathValue(obj any, pathStr string) any {
	var cur any = obj
	for _, part := range strings.Split(pathStr, ".") {
		if part == "" {
			return nil
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		next, exists := m[part]
		if !exists {
			return nil
		}
		cur = next
	}
	return cur
}

func firstAffinityBodyField(jsonMap map[string]any, fields []string) string {
	if jsonMap == nil || len(fields) == 0 {
		return ""
	}
	for _, rawField := range fields {
		field := strings.TrimSpace(rawField)
		if field == "" {
			continue
		}
		if id := trimAffinityID(getPathValue(jsonMap, field)); id != "" {
			return id
		}
	}
	return ""
}

func contentText(value any, depth int) string {
	if value == nil || depth > 8 {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if t := contentText(item, depth+1); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		if t, ok := v["type"].(string); ok && imageTypeRe.MatchString(t) {
			return ""
		}
		var parts []string
		if t, ok := v["text"].(string); ok && t != "" {
			parts = append(parts, t)
		}
		if t, ok := v["input_text"].(string); ok && t != "" {
			parts = append(parts, t)
		}
		if c, exists := v["content"]; exists {
			if t := contentText(c, depth+1); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func firstMessageText(item map[string]any) string {
	if item == nil {
		return ""
	}
	text := contentText(item["content"], 0)
	if text == "" {
		if s, ok := item["text"].(string); ok {
			text = s
		}
	}
	if text == "" {
		if s, ok := item["input_text"].(string); ok {
			text = s
		}
	}
	return text
}

// DeriveAffinityContentKey 会话内容指纹：system/instructions + 第一条 user 消息（或 prompt / responses input 首条内容）。
func DeriveAffinityContentKey(jsonMap map[string]any, model string) string {
	if jsonMap == nil {
		return ""
	}
	sys := ""
	if s, ok := jsonMap["system"].(string); ok {
		sys += s
	}
	if s, ok := jsonMap["instructions"].(string); ok {
		if sys != "" {
			sys += "\x01"
		}
		sys += s
	}
	userText := ""
	if msgs, ok := jsonMap["messages"].([]any); ok && len(msgs) > 0 {
		var chosen map[string]any
		for _, rawMsg := range msgs {
			if m, ok := rawMsg.(map[string]any); ok {
				if role, _ := m["role"].(string); role == "user" {
					chosen = m
					break
				}
			}
		}
		if chosen == nil {
			if m, ok := msgs[0].(map[string]any); ok {
				chosen = m
			}
		}
		if chosen != nil {
			userText = contentText(chosen["content"], 0)
		}
	}
	if userText == "" {
		if p, exists := jsonMap["prompt"]; exists && p != nil {
			switch v := p.(type) {
			case string:
				userText = v
			case []any:
				for _, item := range v {
					if s, ok := item.(string); ok {
						userText = s
						break
					}
				}
			}
		}
	}
	if userText == "" {
		if in, exists := jsonMap["input"]; exists && in != nil {
			switch v := in.(type) {
			case string:
				userText = v
			case []any:
				var chosen map[string]any
				for _, rawIt := range v {
					if m, ok := rawIt.(map[string]any); ok {
						if role, _ := m["role"].(string); role == "user" {
							chosen = m
							break
						}
					}
				}
				if chosen == nil && len(v) > 0 {
					if m, ok := v[0].(map[string]any); ok {
						chosen = m
					} else if s, ok := v[0].(string); ok {
						chosen = map[string]any{"content": s}
					}
				}
				if chosen != nil {
					userText = firstMessageText(chosen)
				}
			}
		}
	}
	userText = strings.TrimSpace(userText)
	if userText == "" {
		return ""
	}
	return affinityHashKey(model, "content", sys+"\x00"+userText)
}

// DeriveAffinityKey 推导会话亲和键（不保存原始会话内容，只保存 SHA-256）。
func DeriveAffinityKey(headers http.Header, info AnalyzeResult, model string, cfg config.AffinityConfig) string {
	if !cfg.Enabled {
		return ""
	}
	if cfg.StreamOnly && !info.Stream {
		return ""
	}
	if id := firstAffinityHeader(headers, cfg.Headers); id != "" {
		return affinityHashKey(model, "id", id)
	}
	if id := firstAffinityBodyField(info.JSONMap, cfg.BodyFields); id != "" {
		return affinityHashKey(model, "id", id)
	}
	if cfg.ContentHash {
		return DeriveAffinityContentKey(info.JSONMap, model)
	}
	return ""
}

type affinityEntry struct {
	key       string
	upstream  string
	expiresAt int64
	elem      *list.Element
}

// AffinityStore 会话 → 上游实例绑定表（内存 LRU + TTL，不持久化）。
type AffinityStore struct {
	mu      sync.Mutex
	enabled bool
	ttlMs   int64
	max     int
	entries map[string]*affinityEntry
	order   *list.List // 队首最近使用，队尾最旧
}

func NewAffinityStore(cfg config.AffinityConfig) *AffinityStore {
	s := &AffinityStore{entries: map[string]*affinityEntry{}, order: list.New()}
	s.Configure(cfg)
	return s
}

func (s *AffinityStore) Configure(cfg config.AffinityConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = cfg.Enabled
	ttl := int64(cfg.TtlMs)
	if float64(ttl) != cfg.TtlMs || ttl < 1000 {
		ttl = affinityKeyTTLDefault
	}
	max := int(cfg.MaxEntries)
	if float64(max) != cfg.MaxEntries || max < 100 {
		max = affinityKeyMaxDefault
	}
	s.ttlMs = ttl
	s.max = max
	if !s.enabled {
		s.entries = map[string]*affinityEntry{}
		s.order.Init()
	} else {
		s.pruneLocked(nowMillis())
	}
}

func nowMillis() int64 {
	return time.Now().UnixMilli()
}

func (s *AffinityStore) pruneLocked(now int64) {
	for e := s.order.Back(); e != nil; {
		prev := e.Prev()
		entry := e.Value.(*affinityEntry)
		if entry.expiresAt <= now {
			s.order.Remove(e)
			delete(s.entries, entry.key)
		}
		e = prev
	}
	for len(s.entries) > s.max {
		back := s.order.Back()
		if back == nil {
			break
		}
		entry := back.Value.(*affinityEntry)
		s.order.Remove(back)
		delete(s.entries, entry.key)
	}
}

func (s *AffinityStore) Get(key string, now int64) string {
	if key == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.enabled {
		return ""
	}
	entry := s.entries[key]
	if entry == nil {
		return ""
	}
	if entry.expiresAt <= now {
		s.order.Remove(entry.elem)
		delete(s.entries, key)
		return ""
	}
	entry.expiresAt = now + s.ttlMs
	s.order.MoveToFront(entry.elem)
	return entry.upstream
}

func (s *AffinityStore) Set(key, upstreamID string, now int64) {
	if key == "" || upstreamID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.enabled {
		return
	}
	if entry := s.entries[key]; entry != nil {
		entry.upstream = upstreamID
		entry.expiresAt = now + s.ttlMs
		s.order.MoveToFront(entry.elem)
	} else {
		entry := &affinityEntry{key: key, upstream: upstreamID, expiresAt: now + s.ttlMs}
		entry.elem = s.order.PushFront(entry)
		s.entries[key] = entry
	}
	if len(s.entries) > s.max {
		s.pruneLocked(now)
	}
}

func (s *AffinityStore) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry := s.entries[key]; entry != nil {
		s.order.Remove(entry.elem)
		delete(s.entries, key)
	}
}

func (s *AffinityStore) Size(now int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	return len(s.entries)
}

func (s *AffinityStore) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = map[string]*affinityEntry{}
	s.order.Init()
}
