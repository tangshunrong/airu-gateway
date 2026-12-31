package config

import (
	"strings"
	"testing"
)

func TestMachineDimensionConfigNormalization(t *testing.T) {
	cfg, err := NormalizeConfig(map[string]any{})
	if err != nil {
		t.Fatalf("default config: %v", err)
	}
	if !cfg.DynamicPool.PerMachine {
		t.Fatalf("dynamicPool.perMachine should default to true")
	}
	cfg, err = NormalizeConfig(map[string]any{
		"dynamicPool": map[string]any{"perMachine": false},
		"upstreams": []any{
			map[string]any{"id": "u1", "name": "U1", "baseUrl": "http://10.0.0.1:8000", "machineCount": 6,
				"monitor": map[string]any{"npuTarget": "10.0.1.1:9100,10.0.1.2:9100"}},
		},
	})
	if err != nil {
		t.Fatalf("normalize perMachine=false/machineCount: %v", err)
	}
	if cfg.DynamicPool.PerMachine {
		t.Fatalf("perMachine=false should be preserved")
	}
	if cfg.Upstreams[0].MachineCount != 6 {
		t.Fatalf("upstream machineCount should be 6, got %v", cfg.Upstreams[0].MachineCount)
	}
	for _, bad := range []any{-1, 1.5, "abc", 1001} {
		_, err := NormalizeConfig(map[string]any{
			"upstreams": []any{
				map[string]any{"id": "u1", "name": "U1", "baseUrl": "http://10.0.0.1:8000", "machineCount": bad},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "机器数") {
			t.Fatalf("bad machineCount %v should be rejected, got %v", bad, err)
		}
	}
}
