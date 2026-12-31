package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

type semanticCacheEntry struct {
	scope     string
	model     string
	vector    []float64
	cacheKey  string
	expiresAt int64
	createdAt int64
	keyID     string
	org       string
	prompt    string
}

func cosineSimilarity(a, b []float64) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

func normalizeVector(v []float64) []float64 {
	var sum float64
	for i, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			v[i] = 0
		} else {
			sum += x * x
		}
	}
	if sum <= 0 {
		return v
	}
	n := math.Sqrt(sum)
	for i := range v {
		v[i] /= n
	}
	return v
}

func fnv32(s string) uint32 {
	var h uint32 = 2166136261
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

// localEmbedding builds a deterministic hashed feature vector (words, char trigrams and CJK n-grams).
func localEmbedding(text string, dim int) []float64 {
	if dim <= 0 {
		dim = 256
	}
	vec := make([]float64, dim)
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return vec
	}
	add := func(feature string, weight float64) {
		if feature == "" {
			return
		}
		idx := int(fnv32(feature) % uint32(dim))
		vec[idx] += weight
	}
	var word strings.Builder
	flushWord := func() {
		w := word.String()
		word.Reset()
		if w == "" {
			return
		}
		add("w:"+w, 1.0)
		runes := []rune(w)
		for i := 0; i+2 < len(runes); i++ {
			add("c3:"+string(runes[i:i+3]), 0.35)
		}
	}
	prevCJK := rune(0)
	for _, r := range lower {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if r > 127 {
				// CJK / non-ASCII: emit rune unigram + bigram features immediately.
				flushWord()
				add("u:"+string(r), 1.0)
				if prevCJK != 0 {
					add("b:"+string([]rune{prevCJK, r}), 0.7)
				}
				prevCJK = r
				continue
			}
			prevCJK = 0
			word.WriteRune(r)
		} else {
			prevCJK = 0
			flushWord()
		}
	}
	flushWord()
	return normalizeVector(vec)
}

type semanticEmbeddingProviderCfg struct {
	mode, url, model, apiKey string
	timeoutMs                float64
}

func semanticEmbeddingProviders(cfg config.SemanticCacheConfig) []semanticEmbeddingProviderCfg {
	if len(cfg.EmbeddingProviders) > 0 {
		out := make([]semanticEmbeddingProviderCfg, 0, len(cfg.EmbeddingProviders))
		for _, p := range cfg.EmbeddingProviders {
			out = append(out, semanticEmbeddingProviderCfg{mode: p.Mode, url: p.URL, model: p.Model, apiKey: p.APIKey, timeoutMs: p.TimeoutMs})
		}
		return out
	}
	return []semanticEmbeddingProviderCfg{{mode: cfg.Mode, url: cfg.EmbeddingURL, model: cfg.EmbeddingModel, apiKey: cfg.EmbeddingAPIKey, timeoutMs: cfg.EmbeddingTimeoutMs}}
}

// embedText computes an embedding using the first provider in the configured list that succeeds.
func embedText(ctx context.Context, cfg config.SemanticCacheConfig, text string) ([]float64, error) {
	var lastErr error
	for _, p := range semanticEmbeddingProviders(cfg) {
		mode := strings.ToLower(strings.TrimSpace(p.mode))
		if mode == "" || mode == "local" {
			return localEmbedding(text, 256), nil
		}
		if mode != "http" {
			lastErr = fmt.Errorf("不支持的 semantic embedding mode：%s", mode)
			continue
		}
		vec, err := httpEmbedding(ctx, p, text)
		if err == nil {
			return vec, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("未配置 semantic embedding 提供方")
	}
	return nil, lastErr
}

func httpEmbedding(ctx context.Context, p semanticEmbeddingProviderCfg, text string) ([]float64, error) {
	payload := map[string]any{"input": text}
	if p.model != "" {
		payload["model"] = p.model
	}
	body, _ := json.Marshal(payload)
	timeout := time.Duration(p.timeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, p.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embedding 请求失败：%v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("embedding 服务返回 HTTP %d：%s", resp.StatusCode, msg)
	}
	var out struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
		Embedding []float64 `json:"embedding"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("embedding 响应无效：%v", err)
	}
	var vec []float64
	if len(out.Data) > 0 && len(out.Data[0].Embedding) > 0 {
		vec = out.Data[0].Embedding
	} else if len(out.Embedding) > 0 {
		vec = out.Embedding
	}
	if len(vec) == 0 {
		return nil, errors.New("embedding 响应缺少 embedding 向量")
	}
	return normalizeVector(vec), nil
}

// rerankScores calls an OpenAI/Jina/Cohere-compatible rerank endpoint and returns index -> relevance score.
func rerankScores(ctx context.Context, cfg config.SemanticRerankConfig, query string, docs []string) (map[int]float64, error) {
	if len(docs) == 0 {
		return map[int]float64{}, nil
	}
	payload := map[string]any{"query": query, "documents": docs, "top_n": len(docs)}
	if cfg.Model != "" {
		payload["model"] = cfg.Model
	}
	body, _ := json.Marshal(payload)
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cfg.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	for k, v := range cfg.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rerank 请求失败：%v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("rerank 服务返回 HTTP %d：%s", resp.StatusCode, msg)
	}
	var out struct {
		Results []struct {
			Index          int     `json:"index"`
			RelevanceScore float64 `json:"relevance_score"`
			Score          float64 `json:"score"`
		} `json:"results"`
		Data []struct {
			Index int     `json:"index"`
			Score float64 `json:"score"`
		} `json:"data"`
		Scores []float64 `json:"scores"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("rerank 响应无效：%v", err)
	}
	scores := map[int]float64{}
	for _, r := range out.Results {
		sc := r.RelevanceScore
		if sc == 0 && r.Score != 0 {
			sc = r.Score
		}
		scores[r.Index] = sc
	}
	for _, r := range out.Data {
		scores[r.Index] = r.Score
	}
	for i, sc := range out.Scores {
		scores[i] = sc
	}
	if len(scores) == 0 {
		return nil, errors.New("rerank 响应缺少 scores/results")
	}
	return scores, nil
}

// SemanticLookup embeds/reranks are done by the caller; this picks the best candidate and optionally reranks.
func (c *responseCache) SemanticLookup(ctx context.Context, scope, model string, vec []float64, query string, now int64, cfg config.SemanticCacheConfig) *cacheEntry {
	if c == nil || len(vec) == 0 {
		return nil
	}
	type cand struct {
		entry  *cacheEntry
		key    string
		prompt string
		sim    float64
		idx    int
	}
	threshold := cfg.SimilarityThreshold
	candidates := []cand{}
	c.mu.Lock()
	if !c.cfg.Enabled || !c.cfg.Semantic.Enabled {
		c.mu.Unlock()
		return nil
	}
	if !cfg.Rerank.Enabled {
		bestIdx := -1
		bestSim := -1.0
		for i := range c.semantic {
			se := &c.semantic[i]
			if se.expiresAt <= now || se.scope != scope || se.model != model {
				continue
			}
			sim := cosineSimilarity(vec, se.vector)
			if sim > bestSim {
				bestSim = sim
				bestIdx = i
			}
		}
		if bestIdx < 0 || bestSim < threshold {
			c.mu.Unlock()
			return nil
		}
		key := c.semantic[bestIdx].cacheKey
		e := c.entries[key]
		if e == nil || e.expiresAt <= now {
			c.semantic = append(c.semantic[:bestIdx], c.semantic[bestIdx+1:]...)
			c.mu.Unlock()
			return nil
		}
		e.lastAccess = now
		atomic.AddUint64(&c.hits, 1)
		atomic.AddUint64(&c.semanticHits, 1)
		c.mu.Unlock()
		return e
	}
	minScore := cfg.Rerank.CandidateThreshold
	if minScore <= 0 {
		minScore = threshold - 0.15
		if minScore < 0.05 {
			minScore = 0.05
		}
	}
	for i := range c.semantic {
		se := &c.semantic[i]
		if se.expiresAt <= now || se.scope != scope || se.model != model || se.prompt == "" {
			continue
		}
		sim := cosineSimilarity(vec, se.vector)
		if sim < minScore {
			continue
		}
		e := c.entries[se.cacheKey]
		if e == nil || e.expiresAt <= now {
			continue
		}
		candidates = append(candidates, cand{entry: e, key: se.cacheKey, prompt: se.prompt, sim: sim, idx: i})
	}
	c.mu.Unlock()
	if len(candidates) == 0 {
		return nil
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].sim > candidates[j].sim })
	if topK := int(cfg.Rerank.TopK); topK > 0 && len(candidates) > topK {
		candidates = candidates[:topK]
	}
	docs := make([]string, len(candidates))
	for i := range candidates {
		docs[i] = candidates[i].prompt
	}
	scores, err := rerankScores(ctx, cfg.Rerank, query, docs)
	if err != nil {
		// Rerank failure: fall back to cosine similarity, requiring the normal similarity threshold.
		if candidates[0].sim < threshold {
			return nil
		}
		c.mu.Lock()
		e := c.entries[candidates[0].key]
		if e != nil && e.expiresAt > now {
			e.lastAccess = now
			atomic.AddUint64(&c.hits, 1)
			atomic.AddUint64(&c.semanticHits, 1)
		} else {
			e = nil
		}
		c.mu.Unlock()
		return e
	}
	best := -1
	bestScore := -1.0
	for i := range candidates {
		sc := scores[i]
		// Some rerank APIs return index relative to documents; support both relative and global indices.
		if v, ok := scores[candidates[i].idx]; ok && sc == 0 {
			sc = v
		}
		if sc > bestScore {
			bestScore = sc
			best = i
		}
	}
	if best < 0 || bestScore < cfg.Rerank.MinScore {
		return nil
	}
	chosen := candidates[best]
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[chosen.key]
	if e == nil || e.expiresAt <= now {
		return nil
	}
	e.lastAccess = now
	atomic.AddUint64(&c.hits, 1)
	atomic.AddUint64(&c.semanticHits, 1)
	return e
}

func (c *responseCache) SemanticGet(scope, model string, vec []float64, now int64, threshold float64) *cacheEntry {
	if c == nil || len(vec) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cfg.Enabled || !c.cfg.Semantic.Enabled {
		return nil
	}
	bestIdx := -1
	bestSim := -1.0
	for i := range c.semantic {
		se := &c.semantic[i]
		if se.expiresAt <= now || se.scope != scope || se.model != model {
			continue
		}
		sim := cosineSimilarity(vec, se.vector)
		if sim > bestSim {
			bestSim = sim
			bestIdx = i
		}
	}
	if bestIdx < 0 || bestSim < threshold {
		return nil
	}
	key := c.semantic[bestIdx].cacheKey
	e := c.entries[key]
	if e == nil || e.expiresAt <= now {
		// Stale semantic reference: drop it.
		c.semantic = append(c.semantic[:bestIdx], c.semantic[bestIdx+1:]...)
		return nil
	}
	e.lastAccess = now
	atomic.AddUint64(&c.hits, 1)
	atomic.AddUint64(&c.semanticHits, 1)
	return e
}

func (c *responseCache) SetSemantic(scope, model string, vec []float64, cacheKey string, now int64) {
	c.SetSemanticEntry(scope, model, vec, cacheKey, now, 0, "", "", "")
}

// SetSemanticEntry records a semantic index entry with optional TTL override, prompt text and tenant metadata.
func (c *responseCache) SetSemanticEntry(scope, model string, vec []float64, cacheKey string, now, ttlOverrideMs int64, prompt, keyID, org string) {
	if c == nil || len(vec) == 0 || cacheKey == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cfg.Enabled || !c.cfg.Semantic.Enabled || c.closed {
		return
	}
	ttl := ttlOverrideMs
	if ttl <= 0 {
		ttl = int64(c.cfg.Semantic.TtlMs)
	}
	if ttl <= 0 {
		ttl = int64(c.cfg.TtlMs)
	}
	if ttl <= 0 {
		ttl = 60000
	}
	expires := now + ttl
	if e := c.entries[cacheKey]; e != nil && e.expiresAt > 0 && e.expiresAt < expires {
		expires = e.expiresAt
	}
	// prune expired
	kept := c.semantic[:0]
	for _, se := range c.semantic {
		if se.expiresAt > now {
			kept = append(kept, se)
		}
	}
	c.semantic = kept
	// replace same scope+model+cacheKey entry (keep the newest vector)
	for i := range c.semantic {
		if c.semantic[i].scope == scope && c.semantic[i].model == model && c.semantic[i].cacheKey == cacheKey {
			c.semantic[i].vector = append([]float64(nil), vec...)
			c.semantic[i].expiresAt = expires
			c.semantic[i].createdAt = now
			c.semantic[i].prompt = prompt
			c.semantic[i].keyID = keyID
			c.semantic[i].org = org
			atomic.AddUint64(&c.semanticStores, 1)
			return
		}
	}
	c.semantic = append(c.semantic, semanticCacheEntry{
		scope: scope, model: model, vector: append([]float64(nil), vec...), cacheKey: cacheKey, expiresAt: expires, createdAt: now,
		keyID: keyID, org: org, prompt: prompt,
	})
	maxEntries := int(c.cfg.Semantic.MaxEntries)
	if maxEntries < 1 {
		maxEntries = 200
	}
	if len(c.semantic) > maxEntries {
		sort.Slice(c.semantic, func(i, j int) bool { return c.semantic[i].createdAt < c.semantic[j].createdAt })
		c.semantic = c.semantic[len(c.semantic)-maxEntries:]
	}
	atomic.AddUint64(&c.semanticStores, 1)
}

func (c *responseCache) noteSemanticError() {
	if c != nil {
		atomic.AddUint64(&c.semanticErrors, 1)
	}
}

// semanticPromptText extracts user-visible prompt text for embedding (messages / prompt / input).
func semanticPromptText(info AnalyzeResult, fallbackBody []byte) string {
	if info.JSONMap != nil {
		var parts []string
		collectText := func(v any) {
			switch x := v.(type) {
			case string:
				parts = append(parts, x)
			case []any:
				for _, it := range x {
					if im, ok := it.(map[string]any); ok {
						if t, ok := im["text"].(string); ok {
							parts = append(parts, t)
						}
					} else if s, ok := it.(string); ok {
						parts = append(parts, s)
					}
				}
			}
		}
		if msgs, ok := info.JSONMap["messages"].([]any); ok {
			for _, mm := range msgs {
				if m, ok := mm.(map[string]any); ok {
					collectText(m["content"])
				}
			}
		}
		if p, exists := info.JSONMap["prompt"]; exists {
			collectText(p)
		}
		if in, exists := info.JSONMap["input"]; exists {
			collectText(in)
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
	}
	if len(fallbackBody) > 32768 {
		fallbackBody = fallbackBody[:32768]
	}
	return string(fallbackBody)
}

// routeCacheModelScope identifies the actual upstream model(s) behind a route so caches never mix different models.
func routeCacheModelScope(route *config.ModelRoute) string {
	if route == nil {
		return ""
	}
	models := make([]string, 0, len(route.Upstreams))
	seen := map[string]bool{}
	for _, id := range route.Upstreams {
		m := routeUpstreamModelName(route, id)
		if m != "" && !seen[m] {
			seen[m] = true
			models = append(models, m)
		}
	}
	if len(models) == 0 {
		models = append(models, routeUpstreamModelName(route, ""))
	}
	sort.Strings(models)
	return strings.Join(models, ",")
}

func routeHasHeterogeneousModels(route *config.ModelRoute) bool {
	if route == nil {
		return false
	}
	seen := map[string]bool{}
	for _, id := range route.Upstreams {
		seen[routeUpstreamModelName(route, id)] = true
	}
	return len(seen) > 1
}

func (g *Gateway) storeSemanticCache(ctx context.Context, r *http.Request, cfg *config.Config, route *config.ModelRoute, cacheKey string, info AnalyzeResult, fallbackBody []byte, clientIP string) {
	if g == nil || g.Cache == nil || cfg == nil || !cfg.Cache.Enabled || !cfg.Cache.Semantic.Enabled || cacheKey == "" || route == nil {
		return
	}
	text := semanticPromptText(info, fallbackBody)
	if strings.TrimSpace(text) == "" {
		return
	}
	vec, err := embedText(ctx, cfg.Cache.Semantic, text)
	if err != nil {
		g.Cache.noteSemanticError()
		if g.Logger != nil {
			g.Logger.Proxy("warn", fmt.Sprintf("[语义缓存] embedding 失败（%v），跳过语义缓存", err), map[string]any{"ip": clientIP})
		}
		return
	}
	scope := cacheKeyFor(r, route.Name, "__semantic_scope__", clientIP)
	modelScope := route.Name + "|" + routeCacheModelScope(route)
	keyID, org := "", ""
	if rec, ok := r.Context().Value(apiKeyRecordCtxKey{}).(APIKeyRecord); ok {
		keyID = rec.ID
		org = resolveKeyOrg(cfg, rec)
	}
	g.Cache.SetSemanticEntry(scope, modelScope, vec, cacheKey, time.Now().UnixMilli(), cacheTTLFor(cfg, route), text, keyID, org)
}
