package config

import (
	"strings"
	"testing"
)

func TestWeightedRoutingConfigValidationGo(t *testing.T) {
	base := func(wr any) map[string]any {
		return map[string]any{
			"upstreams": []any{
				map[string]any{"id": "u1", "name": "U1", "baseUrl": "http://127.0.0.1:8001"},
				map[string]any{"id": "u2", "name": "U2", "baseUrl": "http://127.0.0.1:8002"},
			},
			"models": []any{map[string]any{
				"name": "m1", "upstreams": []any{"u1", "u2"}, "weightedRouting": wr,
			}},
		}
	}
	check := func(raw map[string]any) (*Config, []string) {
		t.Helper()
		cfg, err := NormalizeConfig(raw)
		if err != nil {
			return nil, []string{err.Error()}
		}
		return cfg, ValidateConfig(cfg)
	}

	// Valid strict weights: 70/30 integers, normalized map preserved.
	cfg, errs := check(base(map[string]any{"enabled": true, "weights": map[string]any{"u1": 70, "u2": 30}}))
	if len(errs) != 0 {
		t.Fatalf("valid weightedRouting should pass: %v", errs)
	}
	if !cfg.Models[0].WeightedRouting.Enabled || cfg.Models[0].WeightedRouting.Weights["u1"] != 70 || cfg.Models[0].WeightedRouting.Weights["u2"] != 30 {
		t.Fatalf("weights not normalized: %+v", cfg.Models[0].WeightedRouting)
	}

	// Enabled requires every model upstream to have a weight.
	if _, errs := check(base(map[string]any{"enabled": true, "weights": map[string]any{"u1": 70}})); len(errs) == 0 || !strings.Contains(strings.Join(errs, "；"), "缺少：u2") {
		t.Fatalf("missing upstream weight should be rejected, got %v", errs)
	}
	// Unknown upstream, non-integer, zero/negative and too-large weights are rejected.
	for name, wr := range map[string]map[string]any{
		"unknown":    {"enabled": true, "weights": map[string]any{"u1": 1, "u2": 1, "u3": 1}},
		"fraction":   {"enabled": true, "weights": map[string]any{"u1": 1.5, "u2": 1}},
		"zero":       {"enabled": true, "weights": map[string]any{"u1": 0, "u2": 1}},
		"too-large":  {"enabled": true, "weights": map[string]any{"u1": 1000001, "u2": 1}},
		"bad-object": map[string]any{"enabled": true, "weights": []any{1, 2}},
	} {
		if _, errs := check(base(wr)); len(errs) == 0 {
			t.Fatalf("%s weightedRouting should be rejected", name)
		}
	}

	// Disabled default/empty is valid and backward compatible.
	if _, errs := check(base(nil)); len(errs) != 0 {
		t.Fatalf("missing weightedRouting should remain valid: %v", errs)
	}
}
