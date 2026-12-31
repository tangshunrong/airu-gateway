package config

import (
	"strings"
	"testing"
)

func TestInferenceAwareConfigDefaultsAndValidateGo(t *testing.T) {
	cfg, err := NormalizeConfig(map[string]any{})
	if err != nil {
		t.Fatalf("defaults: %v", err)
	}
	w := cfg.Scheduler.Weights
	if w.Queue != 0.8 || w.PrefixCache != 0.15 {
		t.Fatalf("new weight defaults wrong: %+v", w)
	}
	pc := cfg.Scheduler.PrefixCache
	if pc.Enabled || pc.TtlMs != 600000 || pc.MaxEntries != 20000 || pc.PrefixChars != 1024 || pc.MinChars != 128 || pc.Weight != 0.5 {
		t.Fatalf("prefixCache defaults wrong: %+v", pc)
	}

	cfg, err = NormalizeConfig(map[string]any{
		"scheduler": map[string]any{
			"weights":     map[string]any{"queue": 1.2, "prefixCache": 0.3},
			"prefixCache": map[string]any{"enabled": true, "ttlMs": 120000, "maxEntries": 500, "prefixChars": 512, "minChars": 64, "weight": 0.75},
		},
		"datasources": []any{map[string]any{
			"id": "ds1", "name": "DS1", "url": "http://127.0.0.1:9090",
			"queries": map[string]any{"npuUtil": "up", "vllmPrefixCache": "avg(vllm:gpu_prefix_cache_hit_rate)"},
		}},
		"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "http://127.0.0.1:8000", "monitor": map[string]any{"vllmMode": "off"}}},
		"models": []any{map[string]any{
			"name": "m1", "upstreams": []any{"u1"},
			"maxConcurrency": 4, "requestTimeoutMs": 30000, "idleTimeoutMs": 5000,
		}},
	})
	if err != nil {
		t.Fatalf("normalize inference-aware config: %v", err)
	}
	if cfg.Scheduler.Weights.Queue != 1.2 || cfg.Scheduler.Weights.PrefixCache != 0.3 || !cfg.Scheduler.PrefixCache.Enabled ||
		cfg.Scheduler.PrefixCache.PrefixChars != 512 || cfg.Scheduler.PrefixCache.MinChars != 64 || cfg.Scheduler.PrefixCache.Weight != 0.75 {
		t.Fatalf("normalized scheduler wrong: %+v", cfg.Scheduler)
	}
	if cfg.Datasources[0].Queries.VllmPrefixCache != "avg(vllm:gpu_prefix_cache_hit_rate)" {
		t.Fatalf("vllmPrefixCache query not preserved: %+v", cfg.Datasources[0].Queries)
	}
	m := cfg.Models[0]
	if m.MaxConcurrency == nil || *m.MaxConcurrency != 4 || m.RequestTimeoutMs == nil || *m.RequestTimeoutMs != 30000 || m.IdleTimeoutMs == nil || *m.IdleTimeoutMs != 5000 {
		t.Fatalf("model policy normalized wrong: %+v", m)
	}

	baseModel := func(extra map[string]any) map[string]any {
		m := map[string]any{"name": "m1", "upstreams": []any{"u1"}}
		for k, v := range extra {
			m[k] = v
		}
		return map[string]any{
			"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "http://127.0.0.1:8000", "monitor": map[string]any{"vllmMode": "off"}}},
			"models":    []any{m},
		}
	}
	badCases := []map[string]any{
		{"scheduler": map[string]any{"weights": map[string]any{"queue": -1}}},
		{"scheduler": map[string]any{"prefixCache": map[string]any{"ttlMs": 100}}},
		{"scheduler": map[string]any{"prefixCache": map[string]any{"maxEntries": 10}}},
		{"scheduler": map[string]any{"prefixCache": map[string]any{"prefixChars": 16}}},
		{"scheduler": map[string]any{"prefixCache": map[string]any{"prefixChars": 128, "minChars": 256}}},
		{"scheduler": map[string]any{"prefixCache": map[string]any{"weight": -0.1}}},
		baseModel(map[string]any{"maxConcurrency": 1.5}),
		baseModel(map[string]any{"maxConcurrency": -1}),
		baseModel(map[string]any{"requestTimeoutMs": -5}),
		baseModel(map[string]any{"requestTimeoutMs": 9999999}),
		baseModel(map[string]any{"idleTimeoutMs": 500}),
	}
	for i, raw := range badCases {
		if _, err := NormalizeConfig(raw); err == nil {
			t.Fatalf("bad inference-aware case %d should be rejected", i)
		} else if strings.TrimSpace(err.Error()) == "" {
			t.Fatalf("empty error for case %d", i)
		}
	}
}
