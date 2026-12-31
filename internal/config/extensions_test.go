package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtensionConfigDefaultsNormalizeValidate(t *testing.T) {
	cfg, err := NormalizeConfig(map[string]any{})
	if err != nil {
		t.Fatalf("normalize defaults: %v", err)
	}
	if !cfg.Observability.MetricsEnabled || cfg.Observability.MetricsPath != "/metrics" {
		t.Fatalf("default metrics config wrong: %+v", cfg.Observability)
	}
	if !cfg.Observability.Audit.Enabled || cfg.Observability.Audit.MaxEntries != 5000 {
		t.Fatalf("default audit config wrong: %+v", cfg.Observability.Audit)
	}
	if cfg.APIKeys.RequireForInference || cfg.Cluster.Enabled || len(cfg.Cluster.Peers) != 0 {
		t.Fatalf("default apiKeys/cluster wrong: %+v %+v", cfg.APIKeys, cfg.Cluster)
	}

	cfg, err = NormalizeConfig(map[string]any{
		"observability": map[string]any{
			"metricsEnabled": true, "metricsPath": "/custom-metrics", "metricsRequireAuth": true,
			"tracing": map[string]any{"enabled": true, "otlpEndpoint": "http://collector:4318", "sampleRate": 0.5, "serviceName": "my-gw"},
			"audit":   map[string]any{"enabled": true, "maxEntries": 1000, "maxFileMb": 5},
		},
		"apiKeys": map[string]any{"requireForInference": true},
		"cluster": map[string]any{"enabled": true, "nodeId": "n1", "peers": []any{"http://gw2:8080/", "http://gw3:8080"}, "syncIntervalMs": 2000},
	})
	if err != nil {
		t.Fatalf("normalize custom extensions: %v", err)
	}
	if cfg.Observability.MetricsPath != "/custom-metrics" || !cfg.Observability.MetricsRequireAuth ||
		!cfg.Observability.Tracing.Enabled || cfg.Observability.Tracing.SampleRate != 0.5 ||
		cfg.Observability.Tracing.ServiceName != "my-gw" || cfg.Observability.Audit.MaxEntries != 1000 ||
		!cfg.APIKeys.RequireForInference || cfg.Cluster.NodeID != "n1" || len(cfg.Cluster.Peers) != 2 ||
		cfg.Cluster.Peers[0] != "http://gw2:8080" || cfg.Cluster.SyncIntervalMs != 2000 {
		t.Fatalf("custom extensions normalized wrong: %+v %+v %+v", cfg.Observability, cfg.APIKeys, cfg.Cluster)
	}

	badCases := []map[string]any{
		{"observability": map[string]any{"metricsPath": "metrics"}},
		{"observability": map[string]any{"tracing": map[string]any{"enabled": true}}},
		{"observability": map[string]any{"tracing": map[string]any{"enabled": true, "otlpEndpoint": "ftp://bad"}}},
		{"observability": map[string]any{"tracing": map[string]any{"sampleRate": 1.5}}},
		{"observability": map[string]any{"audit": map[string]any{"enabled": true, "maxEntries": 10}}},
		{"cluster": map[string]any{"enabled": true, "peers": []any{"not-a-url"}}},
		{"cluster": map[string]any{"enabled": true, "syncIntervalMs": 200}},
	}
	for i, raw := range badCases {
		if _, err := NormalizeConfig(raw); err == nil {
			t.Fatalf("bad case %d should be rejected", i)
		}
	}

	// save/load roundtrip with extensions
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	if err := SaveConfigAtomic(p, cfg); err != nil {
		t.Fatalf("save: %v", err)
	}
	data, _ := os.ReadFile(p)
	loaded, err := ParseConfigJSON(data)
	if err != nil || loaded.Observability.Tracing.OTLPEndpoint != "http://collector:4318" || !loaded.Cluster.Enabled {
		t.Fatalf("roundtrip failed: err=%v loaded=%+v", err, loaded)
	}
	if !strings.Contains(string(data), `"observability"`) || !strings.Contains(string(data), `"cluster"`) {
		t.Fatalf("saved config missing extensions")
	}
}
