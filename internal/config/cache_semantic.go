package config

import (
	"fmt"
	"math"
	"net/url"
	"strings"
)

// SemanticEmbeddingProvider is one embedding backend in an ordered failover list.
type SemanticEmbeddingProvider struct {
	Mode      string  `json:"mode"` // local | http
	URL       string  `json:"url,omitempty"`
	Model     string  `json:"model,omitempty"`
	APIKey    string  `json:"apiKey,omitempty"`
	TimeoutMs float64 `json:"timeoutMs,omitempty"`
}

// SemanticRerankConfig optionally reranks semantic cache candidates with an external rerank endpoint.
type SemanticRerankConfig struct {
	Enabled            bool              `json:"enabled"`
	URL                string            `json:"url"`
	Model              string            `json:"model,omitempty"`
	APIKey             string            `json:"apiKey,omitempty"`
	Headers            map[string]string `json:"headers,omitempty"`
	TimeoutMs          float64           `json:"timeoutMs"`
	TopK               float64           `json:"topK"`
	MinScore           float64           `json:"minScore"`
	CandidateThreshold float64           `json:"candidateThreshold"`
}

// SemanticCacheConfig configures embedding-based semantic response caching.
type SemanticCacheConfig struct {
	Enabled             bool    `json:"enabled"`
	Mode                string  `json:"mode"` // local | http
	SimilarityThreshold float64 `json:"similarityThreshold"`
	MaxEntries          float64 `json:"maxEntries"`
	TtlMs               float64 `json:"ttlMs"`
	EmbeddingURL        string  `json:"embeddingUrl"`
	EmbeddingModel      string  `json:"embeddingModel"`
	EmbeddingAPIKey     string  `json:"embeddingApiKey,omitempty"`
	EmbeddingTimeoutMs  float64 `json:"embeddingTimeoutMs"`
	// EmbeddingProviders optionally configures multiple embedding backends tried in order (first success wins).
	EmbeddingProviders []SemanticEmbeddingProvider `json:"embeddingProviders,omitempty"`
	// Rerank optionally reranks candidate cache entries by prompt relevance before returning a hit.
	Rerank SemanticRerankConfig `json:"rerank"`
}

func DefaultSemanticCache() SemanticCacheConfig {
	return SemanticCacheConfig{
		Enabled: false, Mode: "local", SimilarityThreshold: 0.9, MaxEntries: 200, TtlMs: 0,
		EmbeddingURL: "", EmbeddingModel: "", EmbeddingTimeoutMs: 3000,
		Rerank: SemanticRerankConfig{Enabled: false, TimeoutMs: 3000, TopK: 5, MinScore: 0, CandidateThreshold: 0},
	}
}

func normalizeSemanticRerank(raw any) SemanticRerankConfig {
	d := DefaultSemanticCache().Rerank
	src, _ := isMap(raw)
	if src == nil {
		return d
	}
	out := SemanticRerankConfig{
		Enabled: d.Enabled, URL: strings.TrimSpace(toStr(src["url"])), Model: strings.TrimSpace(toStr(src["model"])),
		APIKey: toStr(src["apiKey"]), TimeoutMs: numOr(src["timeoutMs"], d.TimeoutMs), TopK: numOr(src["topK"], d.TopK),
		MinScore: numOr(src["minScore"], d.MinScore), CandidateThreshold: numOr(src["candidateThreshold"], d.CandidateThreshold),
		Headers: map[string]string{},
	}
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if hm, ok := src["headers"].(map[string]any); ok {
		for k, v := range hm {
			kk := strings.TrimSpace(k)
			if kk != "" {
				out.Headers[kk] = toStr(v)
			}
		}
	}
	if out.TimeoutMs < 100 {
		out.TimeoutMs = d.TimeoutMs
	}
	if out.TimeoutMs > 30000 {
		out.TimeoutMs = 30000
	}
	if out.TopK < 1 {
		out.TopK = d.TopK
	}
	if out.TopK > 50 {
		out.TopK = 50
	}
	if out.MinScore < 0 {
		out.MinScore = 0
	}
	if out.MinScore > 1 {
		out.MinScore = 1
	}
	if out.CandidateThreshold < 0 {
		out.CandidateThreshold = 0
	}
	if out.CandidateThreshold > 1 {
		out.CandidateThreshold = 1
	}
	return out
}

func normalizeSemanticProviders(raw any, legacy SemanticCacheConfig) []SemanticEmbeddingProvider {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]SemanticEmbeddingProvider, 0, len(arr))
	for _, item := range arr {
		if len(out) >= 8 {
			break
		}
		m, ok := isMap(item)
		if !ok {
			continue
		}
		p := SemanticEmbeddingProvider{
			Mode: strings.ToLower(strings.TrimSpace(toStr(m["mode"]))), URL: strings.TrimSpace(toStr(m["url"])),
			Model: strings.TrimSpace(toStr(m["model"])), APIKey: toStr(m["apiKey"]), TimeoutMs: numOr(m["timeoutMs"], legacy.EmbeddingTimeoutMs),
		}
		if p.Mode == "" {
			if p.URL != "" {
				p.Mode = "http"
			} else {
				p.Mode = "local"
			}
		}
		if p.TimeoutMs < 100 {
			p.TimeoutMs = legacy.EmbeddingTimeoutMs
		}
		if p.TimeoutMs > 30000 {
			p.TimeoutMs = 30000
		}
		if p.Mode == "local" {
			p.URL, p.APIKey, p.Model = "", "", ""
		}
		out = append(out, p)
	}
	return out
}

func normalizeSemanticCache(raw any) SemanticCacheConfig {
	d := DefaultSemanticCache()
	src, _ := isMap(raw)
	if src == nil {
		return d
	}
	out := SemanticCacheConfig{
		Enabled: d.Enabled, Mode: strings.ToLower(strings.TrimSpace(toStr(src["mode"]))),
		SimilarityThreshold: numOr(src["similarityThreshold"], d.SimilarityThreshold),
		MaxEntries:          numOr(src["maxEntries"], d.MaxEntries), TtlMs: numOr(src["ttlMs"], d.TtlMs),
		EmbeddingURL: strings.TrimSpace(toStr(src["embeddingUrl"])), EmbeddingModel: strings.TrimSpace(toStr(src["embeddingModel"])),
		EmbeddingAPIKey: toStr(src["embeddingApiKey"]), EmbeddingTimeoutMs: numOr(src["embeddingTimeoutMs"], d.EmbeddingTimeoutMs),
		Rerank: normalizeSemanticRerank(src["rerank"]),
	}
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if out.Mode == "" {
		out.Mode = d.Mode
	}
	if out.SimilarityThreshold <= 0 || out.SimilarityThreshold > 1 {
		out.SimilarityThreshold = d.SimilarityThreshold
	}
	if out.MaxEntries < 1 {
		out.MaxEntries = d.MaxEntries
	}
	if out.TtlMs < 0 {
		out.TtlMs = 0
	}
	if out.EmbeddingTimeoutMs < 100 {
		out.EmbeddingTimeoutMs = d.EmbeddingTimeoutMs
	}
	if out.EmbeddingTimeoutMs > 30000 {
		out.EmbeddingTimeoutMs = 30000
	}
	out.EmbeddingProviders = normalizeSemanticProviders(src["embeddingProviders"], out)
	return out
}

func validateSemanticCacheConfig(cfg *Config) []string {
	s := cfg.Cache.Semantic
	if !cfg.Cache.Enabled || !s.Enabled {
		return nil
	}
	var errs []string
	validURL := func(raw string) bool {
		u, err := url.Parse(raw)
		return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
	}
	if len(s.EmbeddingProviders) > 0 {
		for i, p := range s.EmbeddingProviders {
			if p.Mode != "local" && p.Mode != "http" {
				errs = append(errs, fmt.Sprintf("cache.semantic.embeddingProviders[%d].mode 只能是 local 或 http", i))
			}
			if p.Mode == "http" && !validURL(p.URL) {
				errs = append(errs, fmt.Sprintf("cache.semantic.embeddingProviders[%d].url 必须是有效的 http(s) URL", i))
			}
		}
	} else {
		if s.Mode != "local" && s.Mode != "http" {
			errs = append(errs, "cache.semantic.mode 只能是 local 或 http")
		}
		if s.Mode == "http" {
			if s.EmbeddingURL == "" {
				errs = append(errs, "cache.semantic.mode=http 时必须配置 embeddingUrl（OpenAI 兼容 /v1/embeddings 地址）或 embeddingProviders")
			} else if !validURL(s.EmbeddingURL) {
				errs = append(errs, "cache.semantic.embeddingUrl 必须是有效的 http(s) URL")
			}
		}
	}
	rr := s.Rerank
	if rr.Enabled {
		if !validURL(rr.URL) {
			errs = append(errs, "cache.semantic.rerank.url 必须是有效的 http(s) URL")
		}
		if rr.TopK < 1 || rr.TopK > 50 {
			errs = append(errs, "cache.semantic.rerank.topK 应在 1-50 之间")
		}
		if rr.MinScore < 0 || rr.MinScore > 1 {
			errs = append(errs, "cache.semantic.rerank.minScore 应在 0-1 之间")
		}
		if rr.CandidateThreshold < 0 || rr.CandidateThreshold > 1 {
			errs = append(errs, "cache.semantic.rerank.candidateThreshold 应在 0-1 之间")
		}
	}
	if math.IsNaN(s.SimilarityThreshold) || s.SimilarityThreshold <= 0 || s.SimilarityThreshold > 1 {
		errs = append(errs, "cache.semantic.similarityThreshold 应在 0-1 之间")
	}
	if s.MaxEntries < 1 || s.MaxEntries > 10000 {
		errs = append(errs, "cache.semantic.maxEntries 应在 1-10000 之间")
	}
	return errs
}

// ModerationConfig configures an external content-safety/moderation provider integrated with guardrails.
type ModerationConfig struct {
	Enabled     bool              `json:"enabled"`
	URL         string            `json:"url"`
	APIKey      string            `json:"apiKey,omitempty"`
	Model       string            `json:"model,omitempty"`
	TimeoutMs   float64           `json:"timeoutMs"`
	FailureMode string            `json:"failureMode"` // open | closed
	Headers     map[string]string `json:"headers,omitempty"`
	Action      string            `json:"action"` // block | log
	CheckInput  bool              `json:"checkInput"`
	CheckOutput bool              `json:"checkOutput"`
}

func DefaultModeration() ModerationConfig {
	return ModerationConfig{
		Enabled: false, TimeoutMs: 3000, FailureMode: "open", Headers: map[string]string{},
		Action: "block", CheckInput: true, CheckOutput: false,
	}
}

func normalizeModeration(raw any) ModerationConfig {
	d := DefaultModeration()
	src, _ := isMap(raw)
	if src == nil {
		return d
	}
	out := ModerationConfig{
		Enabled: d.Enabled, URL: strings.TrimSpace(toStr(src["url"])), APIKey: toStr(src["apiKey"]),
		Model: strings.TrimSpace(toStr(src["model"])), TimeoutMs: numOr(src["timeoutMs"], d.TimeoutMs),
		FailureMode: strings.ToLower(strings.TrimSpace(toStr(src["failureMode"]))),
		Headers:     map[string]string{}, Action: strings.ToLower(strings.TrimSpace(toStr(src["action"]))),
		CheckInput: d.CheckInput, CheckOutput: d.CheckOutput,
	}
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if v, ok := src["checkInput"].(bool); ok {
		out.CheckInput = v
	}
	if v, ok := src["checkOutput"].(bool); ok {
		out.CheckOutput = v
	}
	if rawHeaders, ok := isMap(src["headers"]); ok {
		for k, v := range rawHeaders {
			name := strings.TrimSpace(k)
			if name != "" && len(out.Headers) < 64 {
				out.Headers[name] = toStr(v)
			}
		}
	}
	if out.FailureMode != "closed" {
		out.FailureMode = "open"
	}
	if out.Action != "log" {
		out.Action = "block"
	}
	if out.TimeoutMs < 100 {
		out.TimeoutMs = d.TimeoutMs
	}
	if out.TimeoutMs > 30000 {
		out.TimeoutMs = 30000
	}
	return out
}

func validateModerationConfig(cfg *Config) []string {
	m := cfg.Guardrails.Moderation
	if !m.Enabled {
		return nil
	}
	var errs []string
	if m.URL == "" {
		errs = append(errs, "guardrails.moderation.enabled=true 时必须配置 url")
	} else if u, err := url.Parse(m.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, fmt.Sprintf("guardrails.moderation.url 必须是有效的 http(s) URL：%s", m.URL))
	}
	if m.FailureMode != "open" && m.FailureMode != "closed" {
		errs = append(errs, "guardrails.moderation.failureMode 只能是 open 或 closed")
	}
	if m.Action != "block" && m.Action != "log" {
		errs = append(errs, "guardrails.moderation.action 只能是 block 或 log")
	}
	if m.TimeoutMs < 100 || m.TimeoutMs > 30000 {
		errs = append(errs, "guardrails.moderation.timeoutMs 应在 100-30000 毫秒之间")
	}
	return errs
}

// validateCacheConfig validates response cache Redis/TLS/encryption and per-model TTL settings.
func validateCacheConfig(cfg *Config) []string {
	c := cfg.Cache
	var errs []string
	if c.Encrypt && !cfg.Encryption.Enabled {
		errs = append(errs, "cache.encrypt=true 需要同时启用 encryption（提供主密钥）")
	}
	if c.RedisTLSSkipVerify && !c.RedisTLS {
		errs = append(errs, "cache.redisTlsSkipVerify=true 需要同时设置 cache.redisTls=true")
	}
	hasRedis := strings.TrimSpace(c.RedisAddr) != "" || len(c.RedisAddrs) > 0 || len(c.RedisSentinelAddrs) > 0
	if c.Enabled && len(c.RedisSentinelAddrs) > 0 && strings.TrimSpace(c.RedisMasterName) == "" {
		errs = append(errs, "cache.redisSentinelAddrs 非空时必须配置 cache.redisMasterName")
	}
	if c.Enabled && c.RedisCluster && c.RedisDB != 0 {
		errs = append(errs, "cache.redisCluster=true 时 redisDb 必须为 0（Redis Cluster 仅支持 DB 0）")
	}
	if c.Enabled && c.RedisCluster && len(c.RedisAddrs) == 0 && strings.TrimSpace(c.RedisAddr) == "" {
		errs = append(errs, "cache.redisCluster=true 时必须配置 redisAddrs（集群种子节点）")
	}
	if c.Enabled && hasRedis {
		for _, a := range append(append([]string(nil), c.RedisAddrs...), c.RedisSentinelAddrs...) {
			if strings.TrimSpace(a) == "" || hasControlOrSpace(a) {
				errs = append(errs, "cache.redisAddrs/redisSentinelAddrs 中存在无效地址")
				break
			}
		}
	}
	for i := range cfg.Models {
		v := cfg.Models[i].CacheTtlMs
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 86400000 || (v > 0 && v < 100) {
			errs = append(errs, fmt.Sprintf("模型「%s」cacheTtlMs 应为 0（沿用全局）或 100-86400000 的毫秒数", cfg.Models[i].Name))
		}
	}
	return errs
}
