package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/secretbox"
)

type cacheEntry struct {
	status           int
	headers          http.Header
	body             []byte
	expiresAt        int64
	lastAccess       int64
	completionTokens int
	Model            string
	UpstreamID       string
	UpstreamModel    string
	KeyID            string
	Org              string
}

func (e *cacheEntry) toDisk() *cacheDiskEntry {
	h := map[string][]string{}
	for k, v := range e.headers {
		h[k] = append([]string(nil), v...)
	}
	return &cacheDiskEntry{
		Status: e.status, Headers: h, Body: e.body, ExpiresAt: e.expiresAt,
		LastAccess: e.lastAccess, CompletionTokens: e.completionTokens,
		Model: e.Model, UpstreamID: e.UpstreamID, UpstreamModel: e.UpstreamModel,
		KeyID: e.KeyID, Org: e.Org,
	}
}

func (d *cacheDiskEntry) toEntry() *cacheEntry {
	h := http.Header{}
	for k, v := range d.Headers {
		h[k] = append([]string(nil), v...)
	}
	return &cacheEntry{
		status: d.Status, headers: h, body: d.Body, expiresAt: d.ExpiresAt,
		lastAccess: d.LastAccess, completionTokens: d.CompletionTokens,
		Model: d.Model, UpstreamID: d.UpstreamID, UpstreamModel: d.UpstreamModel,
		KeyID: d.KeyID, Org: d.Org,
	}
}

type cacheDiskEntry struct {
	Status           int                 `json:"status"`
	Headers          map[string][]string `json:"headers"`
	Body             []byte              `json:"body"`
	ExpiresAt        int64               `json:"expiresAt"`
	LastAccess       int64               `json:"lastAccess"`
	CompletionTokens int                 `json:"completionTokens"`
	Model            string              `json:"model,omitempty"`
	UpstreamID       string              `json:"upstreamId,omitempty"`
	UpstreamModel    string              `json:"upstreamModel,omitempty"`
	KeyID            string              `json:"keyId,omitempty"`
	Org              string              `json:"org,omitempty"`
}

type cacheDiskFile struct {
	Version int                        `json:"version"`
	SavedAt int64                      `json:"savedAt"`
	Entries map[string]*cacheDiskEntry `json:"entries"`
}

// responseCache is an optional LRU/TTL response cache for inference responses.
// It supports canonical JSON keys, non-stream and (opt-in) SSE streaming replay, disk persistence,
// and a shared Redis backend (optional). Disabled by default (zero overhead on the request path).
type responseCache struct {
	mu             sync.Mutex
	cfg            config.CacheConfig
	entries        map[string]*cacheEntry
	hits           uint64
	misses         uint64
	stores         uint64
	evictions      uint64
	redisErrors    uint64
	diskPath       string
	diskMaxBytes   int64
	redis          *redisCacheClient
	dirty          bool
	saveTimer      *time.Timer
	saveDelay      time.Duration
	closed         bool
	semantic       []semanticCacheEntry
	semanticHits   uint64
	semanticStores uint64
	semanticErrors uint64
	invalidations  uint64
	coalesced      uint64
	redisErr       string
	fillMu         sync.Mutex
	fills          map[string]*cacheFill
}

// cacheFill coordinates identical concurrent cache-miss requests (singleflight / stampede protection).
type cacheFill struct {
	done chan struct{}
}

func (c *responseCache) beginFill(key string) (bool, *cacheFill) {
	if c == nil || key == "" {
		return true, nil
	}
	c.fillMu.Lock()
	if c.fills == nil {
		c.fills = map[string]*cacheFill{}
	}
	if f := c.fills[key]; f != nil {
		c.fillMu.Unlock()
		return false, f
	}
	f := &cacheFill{done: make(chan struct{})}
	c.fills[key] = f
	c.fillMu.Unlock()
	return true, f
}

func (c *responseCache) endFill(key string, f *cacheFill) {
	if c == nil || key == "" || f == nil {
		return
	}
	c.fillMu.Lock()
	if c.fills[key] == f {
		delete(c.fills, key)
	}
	c.fillMu.Unlock()
	close(f.done)
}

func (c *responseCache) noteCoalesced() {
	if c != nil {
		atomic.AddUint64(&c.coalesced, 1)
	}
}

func NewResponseCache() *responseCache {
	return &responseCache{cfg: config.DefaultCache(), entries: map[string]*cacheEntry{}, saveDelay: 500 * time.Millisecond}
}

// Configure applies cache options without disk/Redis storage (used by unit tests and defaults).
func (c *responseCache) Configure(cfg config.CacheConfig) {
	c.ConfigureWithDir(cfg, "")
}

func (c *responseCache) encodeEntry(e *cacheDiskEntry, encrypt bool) ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	if encrypt {
		sealed, err := secretbox.SealString(string(b))
		if err != nil {
			return nil, err
		}
		return []byte(sealed), nil
	}
	return b, nil
}

func (c *responseCache) decodeEntry(data []byte) (*cacheDiskEntry, error) {
	if secretbox.IsEncrypted(string(data)) {
		plain, err := secretbox.OpenString(string(data))
		if err != nil {
			return nil, err
		}
		data = []byte(plain)
	}
	var de cacheDiskEntry
	if err := json.Unmarshal(data, &de); err != nil {
		return nil, err
	}
	return &de, nil
}

func (c *responseCache) ConfigureWithDir(cfg config.CacheConfig, dataDir string) {
	if c == nil {
		return
	}
	var oldRedis *redisCacheClient
	var newRedis *redisCacheClient
	hasRedisEndpoint := strings.TrimSpace(cfg.RedisAddr) != "" || len(cfg.RedisAddrs) > 0 || len(cfg.RedisSentinelAddrs) > 0
	redisErrMsg := ""
	if cfg.Enabled && hasRedisEndpoint {
		if opts, oerr := redisOptionsFromCache(cfg); oerr != nil {
			redisErrMsg = oerr.Error()
		} else if len(opts.Addrs) > 0 || len(opts.SentinelAddrs) > 0 {
			newRedis = newRedisClient(opts)
		}
	}
	c.mu.Lock()
	oldRedis = c.redis
	c.closed = false
	c.cfg = cfg
	c.redisErr = redisErrMsg
	if newRedis != nil {
		c.redis = newRedis
	} else {
		c.redis = nil
	}
	if !cfg.Enabled {
		c.entries = map[string]*cacheEntry{}
		c.redis = nil
	}
	if !cfg.Enabled || !cfg.Semantic.Enabled {
		c.semantic = nil
	}
	// Disk persistence path.
	newDiskPath := ""
	if cfg.Enabled && cfg.Persist && strings.TrimSpace(dataDir) != "" {
		newDiskPath = filepath.Join(dataDir, "cache.json")
		c.diskMaxBytes = int64(cfg.DiskMaxMb * 1024 * 1024)
		if c.diskMaxBytes < 1024*1024 {
			c.diskMaxBytes = 32 * 1024 * 1024
		}
	} else {
		c.diskMaxBytes = 0
	}
	if newDiskPath != c.diskPath {
		c.diskPath = newDiskPath
		if newDiskPath != "" {
			c.loadDiskLocked()
		}
	}
	if max := int(cfg.MaxEntries); cfg.Enabled && max > 0 {
		c.evictLocked(max)
	}
	c.mu.Unlock()
	if oldRedis != nil && oldRedis != newRedis {
		oldRedis.Close()
	}
}

// Reset clears memory entries and removes the persisted disk cache file.
func (c *responseCache) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.entries = map[string]*cacheEntry{}
	c.semantic = nil
	if c.saveTimer != nil {
		c.saveTimer.Stop()
		c.saveTimer = nil
	}
	c.dirty = false
	path := c.diskPath
	c.mu.Unlock()
	if path != "" {
		_ = os.Remove(path)
	}
}

func (c *responseCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.entries = map[string]*cacheEntry{}
	c.semantic = nil
	c.mu.Unlock()
}

// InvalidateModel removes cached responses (and semantic indexes) for a model; empty model clears all.
// Returns (exact entries removed, semantic entries removed).
func (c *responseCache) InvalidateModel(model string) (int, int) {
	return c.InvalidateFilter(model, "", "")
}

// InvalidateFilter removes cached responses matching optional model/keyId/org filters (empty = no filter).
// Returns (exact entries removed, semantic entries removed). With all filters empty, clears everything.
func (c *responseCache) InvalidateFilter(model, keyID, org string) (int, int) {
	if c == nil {
		return 0, 0
	}
	model = strings.TrimSpace(model)
	keyID = strings.TrimSpace(keyID)
	org = strings.TrimSpace(org)
	removed, semRemoved := 0, 0
	var redisKeys []string
	prefix := ""
	var redis *redisCacheClient
	c.mu.Lock()
	redis = c.redis
	prefix = c.cfg.RedisKeyPrefix
	for k, e := range c.entries {
		if e == nil {
			continue
		}
		if model != "" && e.Model != model {
			continue
		}
		if keyID != "" && e.KeyID != keyID {
			continue
		}
		if org != "" && e.Org != org {
			continue
		}
		delete(c.entries, k)
		removed++
		redisKeys = append(redisKeys, prefix+k)
	}
	if len(c.semantic) > 0 {
		kept := c.semantic[:0]
		for _, se := range c.semantic {
			matchModel := model == "" || se.model == model || strings.HasPrefix(se.model, model+"|")
			matchKey := keyID == "" || se.keyID == keyID
			matchOrg := org == "" || se.org == org
			if matchModel && matchKey && matchOrg {
				semRemoved++
				continue
			}
			kept = append(kept, se)
		}
		c.semantic = kept
	}
	if removed > 0 || semRemoved > 0 {
		atomic.AddUint64(&c.invalidations, 1)
		c.markDirtyLocked()
	}
	c.mu.Unlock()
	if redis != nil && len(redisKeys) > 0 {
		redis.Del(redisKeys...)
	}
	return removed, semRemoved
}

func (c *responseCache) loadDiskLocked() {
	if c.diskPath == "" {
		return
	}
	data, err := os.ReadFile(c.diskPath)
	if err != nil {
		return
	}
	if secretbox.IsEncrypted(string(data)) {
		plain, derr := secretbox.OpenString(string(data))
		if derr != nil {
			return
		}
		data = []byte(plain)
	}
	var f cacheDiskFile
	if json.Unmarshal(data, &f) != nil || f.Entries == nil {
		return
	}
	now := time.Now().UnixMilli()
	c.entries = map[string]*cacheEntry{}
	for k, de := range f.Entries {
		if de == nil || de.ExpiresAt <= now {
			continue
		}
		c.entries[k] = de.toEntry()
	}
}

func (c *responseCache) markDirtyLocked() {
	if c.diskPath == "" || c.closed {
		return
	}
	c.dirty = true
	if c.saveTimer != nil {
		return
	}
	delay := c.saveDelay
	if delay <= 0 {
		delay = 500 * time.Millisecond
	}
	c.saveTimer = time.AfterFunc(delay, func() {
		c.mu.Lock()
		c.saveTimer = nil
		if c.dirty && !c.closed {
			_ = c.saveDiskLocked()
		}
		c.mu.Unlock()
	})
}

func (c *responseCache) saveDiskLocked() error {
	if c.diskPath == "" {
		c.dirty = false
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(c.diskPath), 0o750); err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	// Drop expired entries and persist up to diskMaxBytes (oldest access evicted first from the persisted copy).
	type item struct {
		key string
		e   *cacheEntry
	}
	items := make([]item, 0, len(c.entries))
	total := int64(0)
	for k, e := range c.entries {
		if e == nil || e.expiresAt <= now {
			continue
		}
		items = append(items, item{k, e})
		total += int64(len(e.body))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].e.lastAccess < items[j].e.lastAccess })
	keep := len(items)
	if c.diskMaxBytes > 0 && total > c.diskMaxBytes {
		keep = 0
		acc := int64(0)
		for _, it := range items {
			if acc+int64(len(it.e.body)) > c.diskMaxBytes {
				break
			}
			acc += int64(len(it.e.body))
			keep++
		}
	}
	// Persist the newest entries that fit within the byte budget.
	f := cacheDiskFile{Version: 1, SavedAt: now, Entries: map[string]*cacheDiskEntry{}}
	for i := len(items) - 1; i >= 0 && len(f.Entries) < keep; i-- {
		it := items[i]
		f.Entries[it.key] = it.e.toDisk()
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if c.cfg.Encrypt {
		sealed, serr := secretbox.SealString(string(data))
		if serr != nil {
			return serr
		}
		data = []byte(sealed)
	}
	tmp := c.diskPath + ".tmp-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, c.diskPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(c.diskPath, 0o600)
	c.dirty = false
	return nil
}

// Flush persists pending cache entries to disk.
func (c *responseCache) Flush() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.saveTimer != nil {
		c.saveTimer.Stop()
		c.saveTimer = nil
	}
	if c.dirty {
		return c.saveDiskLocked()
	}
	return nil
}

// Close flushes disk state and closes Redis connections.
func (c *responseCache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	if c.saveTimer != nil {
		c.saveTimer.Stop()
		c.saveTimer = nil
	}
	if c.dirty {
		_ = c.saveDiskLocked()
	}
	redis := c.redis
	c.redis = nil
	c.mu.Unlock()
	if redis != nil {
		redis.Close()
	}
}

func (c *responseCache) evictLocked(max int) {
	for len(c.entries) > max {
		oldKey := ""
		var oldAt int64 = 1<<62 - 1
		for k, e := range c.entries {
			if e.lastAccess < oldAt {
				oldAt = e.lastAccess
				oldKey = k
			}
		}
		if oldKey == "" {
			break
		}
		delete(c.entries, oldKey)
		atomic.AddUint64(&c.evictions, 1)
	}
}

func (c *responseCache) Get(key string, now int64) *cacheEntry {
	if c == nil || key == "" {
		return nil
	}
	c.mu.Lock()
	if !c.cfg.Enabled {
		c.mu.Unlock()
		return nil
	}
	e := c.entries[key]
	if e != nil {
		if e.expiresAt <= now {
			delete(c.entries, key)
			c.markDirtyLocked()
		} else {
			e.lastAccess = now
			atomic.AddUint64(&c.hits, 1)
			c.mu.Unlock()
			return e
		}
	}
	redis := c.redis
	prefix := c.cfg.RedisKeyPrefix
	c.mu.Unlock()

	if redis != nil {
		if data, ok := redis.Get(prefix + key); ok {
			if de, derr := c.decodeEntry(data); derr == nil && de.ExpiresAt > now {
				ce := de.toEntry()
				ce.lastAccess = now
				c.mu.Lock()
				if c.cfg.Enabled {
					c.entries[key] = ce
					if max := int(c.cfg.MaxEntries); max > 0 {
						c.evictLocked(max)
					}
				}
				c.mu.Unlock()
				atomic.AddUint64(&c.hits, 1)
				return ce
			}
		} else {
			atomic.AddUint64(&c.redisErrors, 1)
		}
	}
	atomic.AddUint64(&c.misses, 1)
	return nil
}

func (c *responseCache) Set(key string, entry *cacheEntry) {
	if c == nil || key == "" || entry == nil {
		return
	}
	now := time.Now().UnixMilli()
	if entry.lastAccess == 0 {
		entry.lastAccess = now
	}
	c.mu.Lock()
	if !c.cfg.Enabled || c.closed {
		c.mu.Unlock()
		return
	}
	_ = now
	max := int(c.cfg.MaxEntries)
	if max < 1 {
		max = 1
	}
	c.entries[key] = entry
	atomic.AddUint64(&c.stores, 1)
	c.evictLocked(max)
	c.markDirtyLocked()
	redis := c.redis
	prefix := c.cfg.RedisKeyPrefix
	encrypt := c.cfg.Encrypt
	c.mu.Unlock()
	if redis != nil {
		if data, err := c.encodeEntry(entry.toDisk(), encrypt); err == nil {
			ttl := entry.expiresAt - now
			if ttl > 0 {
				redis.Set(prefix+key, data, ttl)
			}
		}
	}
}

func (c *responseCache) Snapshot() map[string]any {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	n := len(c.entries)
	enabled := c.cfg.Enabled
	maxEntries := c.cfg.MaxEntries
	persist := c.diskPath != ""
	redis := c.redis != nil
	redisErrMsg := c.redisErr
	c.mu.Unlock()
	c.mu.Lock()
	semEntries := len(c.semantic)
	semEnabled := c.cfg.Semantic.Enabled
	c.mu.Unlock()
	return map[string]any{
		"enabled": enabled, "entries": n, "maxEntries": maxEntries, "persist": persist, "redis": redis,
		"hits": atomic.LoadUint64(&c.hits), "misses": atomic.LoadUint64(&c.misses),
		"stores": atomic.LoadUint64(&c.stores), "evictions": atomic.LoadUint64(&c.evictions),
		"redisErrors":     atomic.LoadUint64(&c.redisErrors),
		"semanticEnabled": semEnabled, "semanticEntries": semEntries, "semanticHits": atomic.LoadUint64(&c.semanticHits),
		"semanticStores": atomic.LoadUint64(&c.semanticStores), "semanticErrors": atomic.LoadUint64(&c.semanticErrors),
		"invalidations": atomic.LoadUint64(&c.invalidations), "coalesced": atomic.LoadUint64(&c.coalesced),
		"encrypted": c.cfg.Encrypt, "perModelTtl": true, "redisError": redisErrMsg,
	}
}

func cacheableInferencePath(path string) bool {
	switch path {
	case "/v1/chat/completions", "/v1/completions", "/v1/embeddings", "/v1/responses":
		return true
	}
	return false
}

// canonicalCacheBody normalizes JSON key order/whitespace and removes configured volatile fields so
// semantically identical requests share a cache entry.
func canonicalCacheBody(raw []byte, ignoreFields []string) string {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return string(raw)
	}
	if m, ok := v.(map[string]any); ok {
		for _, f := range ignoreFields {
			delete(m, strings.TrimSpace(f))
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}
	return string(b)
}

func cacheKeyFor(r *http.Request, routeName, body, clientIP string) string {
	tenant := ""
	if rec, ok := r.Context().Value(apiKeyRecordCtxKey{}).(APIKeyRecord); ok && rec.ID != "" {
		tenant = "key:" + rec.ID
	} else if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		sum := sha256.Sum256([]byte(auth))
		tenant = "auth:" + hex.EncodeToString(sum[:8])
	} else if xk := strings.TrimSpace(r.Header.Get("x-api-key")); xk != "" {
		sum := sha256.Sum256([]byte(xk))
		tenant = "auth:" + hex.EncodeToString(sum[:8])
	} else {
		tenant = "ip:" + clientIP
	}
	sum := sha256.Sum256([]byte(routeName + "\x00" + tenant + "\x00" + body))
	return hex.EncodeToString(sum[:])
}

// bufferedResponseWriter captures a non-stream upstream response so it can be cached and replayed.
type bufferedResponseWriter struct {
	header http.Header
	status int
	body   []byte
}

func newBufferedResponseWriter() *bufferedResponseWriter {
	return &bufferedResponseWriter{header: http.Header{}}
}

func (w *bufferedResponseWriter) Header() http.Header { return w.header }

func (w *bufferedResponseWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *bufferedResponseWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.body = append(w.body, b...)
	return len(b), nil
}

func (w *bufferedResponseWriter) Flush() {}

// teeResponseWriter forwards a streaming response to the client while capturing a bounded copy for caching.
type teeResponseWriter struct {
	w        http.ResponseWriter
	status   int
	body     []byte
	max      int
	overflow bool
}

func (w *teeResponseWriter) Header() http.Header { return w.w.Header() }

func (w *teeResponseWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.w.WriteHeader(code)
}

func (w *teeResponseWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if !w.overflow {
		if w.max > 0 && len(w.body)+len(b) > w.max {
			w.overflow = true
			w.body = nil
		} else {
			w.body = append(w.body, b...)
		}
	}
	return w.w.Write(b)
}

func (w *teeResponseWriter) Flush() {
	if f, ok := w.w.(http.Flusher); ok {
		f.Flush()
	}
}

func copyBufferedResponse(w http.ResponseWriter, src *bufferedResponseWriter, cacheStatus string) error {
	for k, vals := range src.header {
		w.Header()[k] = append([]string(nil), vals...)
	}
	if cacheStatus != "" {
		w.Header().Set("X-Gateway-Cache", cacheStatus)
	}
	w.Header().Set("Content-Length", strconvItoa(len(src.body)))
	status := src.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, err := w.Write(src.body)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	return err
}

func strconvItoa(n int) string { return strconv.Itoa(n) }

// cacheTTLFor returns the effective response-cache TTL for a model (models[].cacheTtlMs overrides cache.ttlMs).
func cacheTTLFor(cfg *config.Config, route *config.ModelRoute) int64 {
	ttl := int64(60000)
	if cfg != nil {
		ttl = int64(cfg.Cache.TtlMs)
	}
	if route != nil && route.CacheTtlMs > 0 {
		ttl = int64(route.CacheTtlMs)
	}
	if ttl <= 0 {
		ttl = 60000
	}
	return ttl
}
