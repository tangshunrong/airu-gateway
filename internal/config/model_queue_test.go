package config

import (
	"strings"
	"testing"
)

func TestModelMaxQueueNormalization(t *testing.T) {
	raw := map[string]any{
		"models": []any{
			map[string]any{"name": "mA", "upstreams": []any{"u1"}, "maxQueue": 1},
			map[string]any{"name": "mB", "upstreams": []any{"u1"}, "maxQueue": "0"},
			map[string]any{"name": "mC", "upstreams": []any{"u1"}},
		},
		"upstreams": []any{
			map[string]any{"id": "u1", "name": "U1", "baseUrl": "http://127.0.0.1:8000"},
		},
	}
	cfg, err := NormalizeConfig(raw)
	if err != nil {
		t.Fatalf("normalize model maxQueue: %v", err)
	}
	if cfg.Models[0].MaxQueue == nil || *cfg.Models[0].MaxQueue != 1 {
		t.Fatalf("mA maxQueue should be 1, got %+v", cfg.Models[0].MaxQueue)
	}
	if cfg.Models[1].MaxQueue == nil || *cfg.Models[1].MaxQueue != 0 {
		t.Fatalf("mB maxQueue should be 0, got %+v", cfg.Models[1].MaxQueue)
	}
	if cfg.Models[2].MaxQueue != nil {
		t.Fatalf("mC maxQueue should be nil (inherit global), got %+v", cfg.Models[2].MaxQueue)
	}
	for _, bad := range []any{-1, 1.5, "abc", 100001} {
		r := map[string]any{
			"models":    []any{map[string]any{"name": "mA", "upstreams": []any{"u1"}, "maxQueue": bad}},
			"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "http://127.0.0.1:8000"}},
		}
		if _, err := NormalizeConfig(r); err == nil || !strings.Contains(err.Error(), "模型「mA」排队上限无效") {
			t.Fatalf("bad maxQueue %v should be rejected, got %v", bad, err)
		}
	}
}
