package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func affinityInfo(jsonStr string, stream bool) AnalyzeResult {
	res := analyzeRequest([]byte(jsonStr))
	res.Stream = stream
	return res
}

func TestDeriveAffinityKey(t *testing.T) {
	cfg := config.DefaultAffinity()
	// 请求头
	h1 := http.Header{}
	h1.Set("X-Session-Id", "s1")
	info := affinityInfo(`{"model":"m","messages":[{"role":"user","content":"第一条用户消息"}],"system":"sys"}`, false)
	k1 := DeriveAffinityKey(h1, info, "m", cfg)
	if len(k1) != 64 {
		t.Fatalf("affinity key should be sha256 hex, got %q", k1)
	}
	h2 := http.Header{}
	h2.Set("X-Conversation-Id", "s1")
	if k2 := DeriveAffinityKey(h2, info, "m", cfg); k2 != k1 {
		t.Fatalf("same id via different header should produce same key")
	}
	hOther := http.Header{}
	hOther.Set("X-Session-Id", "s2")
	if k := DeriveAffinityKey(hOther, info, "m", cfg); k == k1 {
		t.Fatalf("different session should produce different key")
	}
	if k := DeriveAffinityKey(h1, info, "m2", cfg); k == k1 {
		t.Fatalf("different model should produce different key")
	}
	// 请求体字段与 metadata 嵌套路径
	body := affinityInfo(`{"model":"m","session_id":"s1","messages":[{"role":"user","content":"第一条用户消息"}]}`, false)
	if k := DeriveAffinityKey(http.Header{}, body, "m", cfg); k != k1 {
		t.Fatalf("body session_id should match header key")
	}
	meta := affinityInfo(`{"model":"m","metadata":{"session_id":"s1"}}`, false)
	if k := DeriveAffinityKey(http.Header{}, meta, "m", cfg); k != k1 {
		t.Fatalf("metadata.session_id should match header key")
	}
	// 内容指纹：后续轮次变化仍同键；首条用户消息不同则不同键
	c1 := affinityInfo(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`, false)
	c2 := affinityInfo(`{"model":"m","messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"user","content":"next"}]}`, false)
	c3 := affinityInfo(`{"model":"m","messages":[{"role":"user","content":"other"}]}`, false)
	ck1 := DeriveAffinityKey(http.Header{}, c1, "m", cfg)
	ck2 := DeriveAffinityKey(http.Header{}, c2, "m", cfg)
	ck3 := DeriveAffinityKey(http.Header{}, c3, "m", cfg)
	if ck1 == "" || ck1 != ck2 || ck1 == ck3 {
		t.Fatalf("content affinity wrong: %q %q %q", ck1, ck2, ck3)
	}
	// 只有 system 没有用户消息 → 不生成内容键（避免把不同空会话粘一起）
	if k := DeriveAffinityKey(http.Header{}, affinityInfo(`{"model":"m","system":"only system","messages":[]}`, false), "m", cfg); k != "" {
		t.Fatalf("system-only should not produce content key, got %q", k)
	}
	// 请求头优先于请求体字段
	both := affinityInfo(`{"model":"m","session_id":"s1","messages":[{"role":"user","content":"x"}]}`, false)
	hp := http.Header{}
	hp.Set("X-Session-Id", "priority")
	if kp := DeriveAffinityKey(hp, both, "m", cfg); kp == k1 {
		t.Fatalf("header should take priority over body field")
	}
	// streamOnly / enabled=false
	scfg := cfg
	scfg.StreamOnly = true
	if k := DeriveAffinityKey(h1, info, "m", scfg); k != "" {
		t.Fatalf("streamOnly should ignore non-stream request")
	}
	if k := DeriveAffinityKey(h1, affinityInfo(`{"model":"m","messages":[{"role":"user","content":"x"}]}`, true), "m", scfg); k == "" {
		t.Fatalf("streamOnly should derive key for stream request")
	}
	dcfg := cfg
	dcfg.Enabled = false
	if k := DeriveAffinityKey(h1, info, "m", dcfg); k != "" {
		t.Fatalf("disabled affinity should return empty key")
	}
}

func TestAffinityStoreTTLAndLRU(t *testing.T) {
	cfg := config.DefaultAffinity()
	cfg.TtlMs = 1000
	cfg.MaxEntries = 100
	s := NewAffinityStore(cfg)
	s.Set("a", "ua", 1000)
	if got := s.Get("a", 1500); got != "ua" {
		t.Fatalf("expected ua, got %q", got)
	}
	// 命中刷新 TTL 到 2500；2600 已过期
	if got := s.Get("a", 2600); got != "" {
		t.Fatalf("expected expired empty, got %q", got)
	}
	for i := 0; i < 100; i++ {
		key := "k" + string(rune('A'+i%26)) + string(rune('0'+i/26))
		s.Set(key, "u", 5000)
	}
	if n := s.Size(5000); n != 100 {
		t.Fatalf("size = %d, want 100", n)
	}
	s.Set("k-new", "u-new", 5000)
	if n := s.Size(5000); n != 100 {
		t.Fatalf("size after evict = %d, want 100", n)
	}
	if got := s.Get("k-new", 5000); got != "u-new" {
		t.Fatalf("new key missing")
	}
	// 最旧条目应已被淘汰（k0 是第一个写入的）
	if got := s.Get("kA0", 5000); got != "" {
		t.Fatalf("oldest entry should be evicted, got %q", got)
	}
	// 关闭后清空
	cfg.Enabled = false
	s.Configure(cfg)
	if n := s.Size(5000); n != 0 {
		t.Fatalf("disabled store should be empty, got %d", n)
	}
}

func TestDeriveAffinityContentKeyDeterministic(t *testing.T) {
	// 验证会话内容指纹的哈希输入格式：model \0 content \0 sys \0 userText
	m := map[string]any{}
	_ = json.Unmarshal([]byte(`{"system":"sys","messages":[{"role":"user","content":"hello"}]}`), &m)
	got := DeriveAffinityContentKey(m, "m")
	want := affinityHashKey("m", "content", "sys\x00hello")
	if got != want || !strings.HasPrefix(got, "") {
		t.Fatalf("content key mismatch: got %s want %s", got, want)
	}
}
