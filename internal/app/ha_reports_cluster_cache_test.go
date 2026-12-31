package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/secretbox"
)

func TestSharedReportsStopAndReadOtherReplica(t *testing.T) {
	_, addr := startFullFakeRedis(t, nil)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	mkRaw := func() map[string]any {
		return map[string]any{
			"logging":     map[string]any{"stdout": false, "flushIntervalMs": 50},
			"upstreams":   []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
			"models":      []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
			"report":      map[string]any{"enabled": true, "sampleIntervalMs": 60000, "maxSessions": 10},
			"distributed": map[string]any{"enabled": true, "backend": "redis", "redisAddr": addr, "keyPrefix": "harep2:", "timeoutMs": 1000},
		}
	}
	g1, _, cleanup1 := startFeatureGateway(t, mkRaw(), Options{})
	defer cleanup1()
	g2, _, cleanup2 := startFeatureGateway(t, mkRaw(), Options{})
	defer cleanup2()
	now := time.Now().UnixMilli()
	meta, rerr := g1.Recorder.StartSession("shared-rec", "note", 0, false, "manual", "", 0, now)
	if rerr != nil || meta == nil {
		t.Fatalf("start session on g1: %+v", rerr)
	}
	id, _ := meta["id"].(string)
	g1.Recorder.sample(now+100, true)
	if _, _, serr := g1.Recorder.StopActive(now + 500); serr != nil {
		t.Fatalf("stop session on g1: %+v", serr)
	}
	pub, rep, gerr := g2.Recorder.GetSessionReport(id, now+1000)
	if gerr != nil || pub == nil || rep == nil {
		t.Fatalf("g2 cannot read shared report %s: %+v", id, gerr)
	}
	if pub["name"] != "shared-rec" {
		t.Fatalf("shared report meta wrong: %+v", pub)
	}
	if derr := g2.Recorder.DeleteSession(id); derr != nil {
		t.Fatalf("delete shared report on g2: %+v", derr)
	}
	if _, _, gerr := g1.Recorder.GetSessionReport(id, now+2000); gerr == nil {
		t.Fatalf("deleted shared report still readable on g1")
	}
}

func TestClusterLeaderAndSharedControlPlane(t *testing.T) {
	_, addr := startFullFakeRedis(t, nil)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	mkRaw := func(node string) map[string]any {
		return map[string]any{
			"logging":     map[string]any{"stdout": false, "flushIntervalMs": 50},
			"upstreams":   []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
			"models":      []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "note": "initial"}},
			"cluster":     map[string]any{"enabled": true, "nodeId": node, "peers": []any{}, "syncIntervalMs": 60000, "leaderElection": true, "leaderTtlSec": 15},
			"distributed": map[string]any{"enabled": true, "backend": "redis", "redisAddr": addr, "keyPrefix": "hacl:", "timeoutMs": 1000},
		}
	}
	g1, _, cleanup1 := startFeatureGateway(t, mkRaw("node-1"), Options{ClusterSecret: "cluster-test-secret"})
	defer cleanup1()
	g2, _, cleanup2 := startFeatureGateway(t, mkRaw("node-2"), Options{ClusterSecret: "cluster-test-secret"})
	defer cleanup2()
	if g1.Cluster == nil || g1.Cluster.LeaderStatus()["enabled"] != true {
		t.Fatalf("leader election not enabled: %+v", g1.Cluster.LeaderStatus())
	}
	waitUntil(t, func() bool {
		return g1.Cluster.leader.IsLeader() || g2.Cluster.leader.IsLeader()
	}, 3*time.Second, "leader elected")
	l1 := g1.Cluster.leader.IsLeader()
	l2 := g2.Cluster.leader.IsLeader()
	if l1 == l2 {
		t.Fatalf("expected exactly one leader, got g1=%v g2=%v", l1, l2)
	}
	leader, follower := g1, g2
	if l2 {
		leader, follower = g2, g1
	}
	cm, err := configMarshalMap(leader.Config())
	if err != nil {
		t.Fatal(err)
	}
	models := cm["models"].([]any)
	models[0].(map[string]any)["note"] = "updated-in-shared-control-plane"
	cm["models"] = models
	if _, uerr := leader.UpdateConfig(cm); uerr != nil {
		t.Fatalf("leader update config: %v", uerr)
	}
	leader.broadcastClusterStateMaybe()
	follower.Cluster.applySharedSnapshot()
	if got := follower.Config().Models[0].Note; got != "updated-in-shared-control-plane" {
		t.Fatalf("follower did not apply shared control-plane snapshot, note=%q", got)
	}
	metrics := leader.Metrics.Render(leader.buildSnapshot(), leader.Config())
	if !strings.Contains(metrics, "airu_cluster_leader_enabled 1") || !strings.Contains(metrics, "airu_cluster_leader 1") {
		t.Fatalf("leader metrics missing:\n%s", metrics)
	}
}

func TestCacheSingleFlightPerModelTTLAndFilteredInvalidation(t *testing.T) {
	// 1) Singleflight / anti-stampede
	var hits int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up.Close()
	raw := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
		"cache":     map[string]any{"enabled": true, "ttlMs": 60000, "maxEntries": 100, "normalize": true},
	}
	g, base, cleanup := startFeatureGateway(t, raw, Options{})
	defer cleanup()
	body := map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": "same prompt"}}}
	start := make(chan struct{})
	var wg sync.WaitGroup
	statuses := make([]int, 6)
	coalesced := int32(0)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			st, hdr, _ := doHTTP(t, http.MethodPost, base+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, body)
			statuses[idx] = st
			if strings.EqualFold(hdr.Get("X-Gateway-Cache-Coalesced"), "true") {
				atomic.AddInt32(&coalesced, 1)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	for i, st := range statuses {
		if st != 200 {
			t.Fatalf("request %d status=%d", i, st)
		}
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("identical concurrent requests should hit upstream once, got %d", got)
	}
	if atomic.LoadInt32(&coalesced) < 1 {
		t.Fatalf("expected at least one coalesced response header")
	}
	snap := g.Cache.Snapshot()
	if c, _ := snap["coalesced"].(uint64); c < 1 {
		t.Fatalf("coalesced metric missing: %+v", snap)
	}
	metrics := g.Metrics.Render(g.buildSnapshot(), g.Config())
	if !strings.Contains(metrics, "airu_cache_coalesced_total") {
		t.Fatalf("cache coalesced metric missing")
	}

	// 2) Per-model TTL override
	var ttlHits int32
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&ttlHits, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(chatJSON(200))
	}))
	defer up2.Close()
	raw2 := map[string]any{
		"logging":   map[string]any{"stdout": false, "flushIntervalMs": 50},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": up2.URL, "monitor": map[string]any{"vllmMode": "off"}}},
		"models":    []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}, "cacheTtlMs": 120}},
		"cache":     map[string]any{"enabled": true, "ttlMs": 60000, "maxEntries": 100, "normalize": true},
	}
	_, base2, cleanup2 := startFeatureGateway(t, raw2, Options{})
	defer cleanup2()
	st, _, _ := doHTTP(t, http.MethodPost, base2+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, body)
	if st != 200 {
		t.Fatalf("ttl req1 failed: %d", st)
	}
	time.Sleep(220 * time.Millisecond)
	st, _, _ = doHTTP(t, http.MethodPost, base2+"/v1/chat/completions", map[string]string{"Content-Type": "application/json"}, body)
	if st != 200 {
		t.Fatalf("ttl req2 failed: %d", st)
	}
	if got := atomic.LoadInt32(&ttlHits); got != 2 {
		t.Fatalf("per-model cacheTtlMs should expire entry after 120ms, upstream hits=%d", got)
	}

	// 3) Filtered invalidation by model / key / org
	c := NewResponseCache()
	ccfg := config.DefaultCache()
	ccfg.Enabled = true
	ccfg.TtlMs = 60000
	ccfg.Semantic = config.SemanticCacheConfig{Enabled: true, SimilarityThreshold: 0.9, MaxEntries: 10}
	c.Configure(ccfg)
	now := time.Now().UnixMilli()
	mk := func(k, model, keyID, org string) *cacheEntry {
		return &cacheEntry{status: 200, headers: http.Header{}, body: []byte(k), expiresAt: now + 60000, lastAccess: now, Model: model, KeyID: keyID, Org: org}
	}
	c.Set("k1", mk("k1", "m1", "key1", "acme"))
	c.Set("k2", mk("k2", "m1", "key2", "beta"))
	c.Set("k3", mk("k3", "m2", "key1", "acme"))
	c.SetSemanticEntry("sc", "m1|s", []float64{1, 0}, "k1", now, 60000, "prompt1", "key1", "acme")
	removed, sem := c.InvalidateFilter("m1", "key1", "")
	if removed != 1 || sem != 1 {
		t.Fatalf("filter invalidation model+key wrong: removed=%d sem=%d", removed, sem)
	}
	if c.Get("k1", now) != nil || c.Get("k2", now) == nil || c.Get("k3", now) == nil {
		t.Fatalf("filtered invalidation removed wrong entries")
	}
	removed, _ = c.InvalidateFilter("", "", "acme")
	if removed != 1 || c.Get("k3", now) != nil || c.Get("k2", now) == nil {
		t.Fatalf("org invalidation wrong: removed=%d", removed)
	}
	removed, _ = c.InvalidateFilter("", "", "")
	if removed != 1 || c.Get("k2", now) != nil {
		t.Fatalf("clear-all invalidation wrong: removed=%d", removed)
	}
}

func TestCacheEncryptionAtRestAndReload(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	codec, err := secretbox.NewLocalCodec(key)
	if err != nil {
		t.Fatal(err)
	}
	secretbox.SetCodec(codec)
	t.Cleanup(func() { secretbox.SetCodec(nil) })
	dir := t.TempDir()
	cfg := config.DefaultCache()
	cfg.Enabled = true
	cfg.Persist = true
	cfg.Encrypt = true
	cfg.TtlMs = 60000
	cfg.MaxEntries = 10
	c1 := NewResponseCache()
	c1.ConfigureWithDir(cfg, dir)
	now := time.Now().UnixMilli()
	marker := "ENCRYPTED_CACHE_BODY_MARKER_12345"
	c1.Set("enc-key", &cacheEntry{status: 200, headers: http.Header{"X-Test": []string{"1"}}, body: []byte(marker), expiresAt: now + 60000, lastAccess: now, Model: "m1"})
	if err := c1.Flush(); err != nil {
		t.Fatalf("flush encrypted cache: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cache.json"))
	if err != nil {
		t.Fatalf("read cache.json: %v", err)
	}
	if strings.Contains(string(raw), marker) {
		t.Fatalf("cache.json contains plaintext body despite cache.encrypt")
	}
	if !strings.Contains(string(raw), secretbox.PrefixLocal) {
		t.Fatalf("cache.json should contain encrypted payload prefix")
	}
	c2 := NewResponseCache()
	c2.ConfigureWithDir(cfg, dir)
	e := c2.Get("enc-key", now+1000)
	if e == nil || string(e.body) != marker {
		t.Fatalf("encrypted cache reload failed: %+v", e)
	}
}

func TestSemanticMultiProviderAndRerank(t *testing.T) {
	var badCalls, goodCalls int32
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&badCalls, 1)
		http.Error(w, "upstream down", 500)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&goodCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"embedding":[1,0,0]}]}`))
	}))
	defer good.Close()
	embedCfg := config.SemanticCacheConfig{
		Mode: "http", EmbeddingTimeoutMs: 1000,
		EmbeddingProviders: []config.SemanticEmbeddingProvider{
			{Mode: "http", URL: bad.URL, TimeoutMs: 1000},
			{Mode: "http", URL: good.URL, TimeoutMs: 1000},
		},
	}
	vec, err := embedText(context.Background(), embedCfg, "hello providers")
	if err != nil || len(vec) != 3 || vec[0] != 1 {
		t.Fatalf("multi-provider embed failed: vec=%v err=%v", vec, err)
	}
	if atomic.LoadInt32(&badCalls) != 1 || atomic.LoadInt32(&goodCalls) != 1 {
		t.Fatalf("provider fallback counts wrong: bad=%d good=%d", badCalls, goodCalls)
	}

	var rerankDocs []string
	var rerankQuery string
	rerank := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query     string   `json:"query"`
			Documents []string `json:"documents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		rerankQuery = body.Query
		rerankDocs = body.Documents
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"index":0,"relevance_score":0.1},{"index":1,"relevance_score":0.95}]}`)
	}))
	defer rerank.Close()
	c := NewResponseCache()
	ccfg := config.DefaultCache()
	ccfg.Enabled = true
	ccfg.TtlMs = 60000
	ccfg.Semantic = config.SemanticCacheConfig{Enabled: true, SimilarityThreshold: 0.5, MaxEntries: 10}
	c.Configure(ccfg)
	now := time.Now().UnixMilli()
	c.Set("ck1", &cacheEntry{status: 200, headers: http.Header{}, body: []byte("doc-one"), expiresAt: now + 60000, lastAccess: now, Model: "m1"})
	c.Set("ck2", &cacheEntry{status: 200, headers: http.Header{}, body: []byte("doc-two"), expiresAt: now + 60000, lastAccess: now, Model: "m1"})
	c.SetSemanticEntry("scope", "m1|s", []float64{1, 0}, "ck1", now, 60000, "first candidate prompt", "k", "o")
	c.SetSemanticEntry("scope", "m1|s", []float64{0.99, 0.14}, "ck2", now, 60000, "second candidate prompt", "k", "o")
	semCfg := config.SemanticCacheConfig{
		Enabled: true, SimilarityThreshold: 0.5,
		Rerank: config.SemanticRerankConfig{Enabled: true, URL: rerank.URL, TopK: 5, MinScore: 0.5, CandidateThreshold: 0.1, TimeoutMs: 2000},
	}
	entry := c.SemanticLookup(context.Background(), "scope", "m1|s", []float64{1, 0}, "my rerank query", now+10, semCfg)
	if entry == nil || string(entry.body) != "doc-two" {
		t.Fatalf("rerank should choose second candidate (doc-two), got %+v", entry)
	}
	if rerankQuery != "my rerank query" || len(rerankDocs) != 2 {
		t.Fatalf("rerank request wrong: query=%q docs=%+v", rerankQuery, rerankDocs)
	}
	// Rerank score below minScore => miss
	semCfg.Rerank.MinScore = 0.99
	if e := c.SemanticLookup(context.Background(), "scope", "m1|s", []float64{1, 0}, "q", now+20, semCfg); e != nil {
		t.Fatalf("rerank minScore should reject, got %+v", e)
	}
}
