package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestP1ConfigFieldsGo(t *testing.T) {
	cfg, err := NormalizeConfig(map[string]any{})
	if err != nil {
		t.Fatalf("defaults: %v", err)
	}
	lg := cfg.Logging
	if lg.Format != "text" || lg.Level != "info" || !lg.AccessLog || lg.AccessFile != "" {
		t.Fatalf("default logging wrong: %+v", lg)
	}
	tr := cfg.Observability.Tracing
	if tr.TimeoutMs != 5000 || tr.BatchSize != 128 || tr.FlushIntervalMs != 2000 || tr.MaxQueueSize != 512 || tr.RetryMax != 3 || tr.RetryBackoffMs != 200 {
		t.Fatalf("default tracing wrong: %+v", tr)
	}

	cfg, err = NormalizeConfig(map[string]any{
		"logging": map[string]any{"format": "JSON", "level": "WARN", "accessLog": false, "accessFile": "access.jsonl"},
		"observability": map[string]any{"tracing": map[string]any{
			"enabled": true, "otlpEndpoint": "https://collector.example:4318", "headers": map[string]any{"Authorization": "Bearer abc", "X-Empty": "", "X-Bad\n": "v"},
			"batchSize": 64, "flushIntervalMs": 500, "maxQueueSize": 100, "retryMax": 2, "retryBackoffMs": 50, "timeoutMs": 3000,
		}},
		"upstreams": []any{map[string]any{
			"id": "u1", "name": "U1", "baseUrl": "https://llm.example.com",
			"apiKey": "k", "apiKeyHeader": "x-api-key", "apiKeyPrefix": "",
			"query":   map[string]any{"api-version": "2024-10-21"},
			"oauth":   map[string]any{"enabled": true, "tokenUrl": "https://id.example.com/token", "clientId": "cid", "clientSecret": "sec", "scope": "s"},
			"monitor": map[string]any{"vllmMode": "off"},
		}},
		"models": []any{map[string]any{"name": "m1", "upstreams": []any{"u1"}}},
	})
	if err != nil {
		t.Fatalf("normalize custom p1 config: %v", err)
	}
	if cfg.Logging.Format != "json" || cfg.Logging.Level != "warn" || cfg.Logging.AccessLog || cfg.Logging.AccessFile != "access.jsonl" {
		t.Fatalf("logging normalized wrong: %+v", cfg.Logging)
	}
	if cfg.CORS.Enabled || cfg.Cache.Enabled {
		t.Fatalf("cors/cache should be disabled by default")
	}
	if cfg.Observability.Tracing.Headers["Authorization"] != "Bearer abc" || cfg.Observability.Tracing.BatchSize != 64 || cfg.Observability.Tracing.RetryMax != 2 {
		t.Fatalf("tracing normalized wrong: %+v", cfg.Observability.Tracing)
	}
	u := cfg.Upstreams[0]
	if u.APIKeyHeader != "x-api-key" || u.APIKeyPrefix != "" || u.Query["api-version"] != "2024-10-21" || u.OAuth == nil || !u.OAuth.Enabled || u.OAuth.ClientID != "cid" {
		t.Fatalf("upstream normalized wrong: %+v oauth=%+v", u, u.OAuth)
	}
	// default apiKeyHeader/prefix preserved for old configs
	cfg2, _ := NormalizeConfig(map[string]any{"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://llm.example.com", "apiKey": "k", "monitor": map[string]any{"vllmMode": "off"}}}})
	if cfg2.Upstreams[0].APIKeyHeader != "Authorization" || cfg2.Upstreams[0].APIKeyPrefix != "Bearer " {
		t.Fatalf("default apiKey header/prefix wrong: %+v", cfg2.Upstreams[0])
	}

	badCases := []map[string]any{
		{"logging": map[string]any{"format": "xml"}},
		{"logging": map[string]any{"level": "verbose"}},
		{"logging": map[string]any{"accessFile": "../secret.log"}},
		{"logging": map[string]any{"accessFile": "/etc/passwd"}},
		{"observability": map[string]any{"tracing": map[string]any{"batchSize": 0}}},
		{"observability": map[string]any{"tracing": map[string]any{"retryMax": 99}}},
		{"observability": map[string]any{"tracing": map[string]any{"headers": map[string]any{"Bad Header": "v"}}}},
		{"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://llm.example.com", "query": "not-a-map", "monitor": map[string]any{"vllmMode": "off"}}}},
		{"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://llm.example.com", "oauth": map[string]any{"enabled": true, "tokenUrl": "ftp://bad", "clientId": "cid"}, "monitor": map[string]any{"vllmMode": "off"}}}},
		{"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://llm.example.com", "tlsClientCertFile": "/tmp/only-cert.pem", "monitor": map[string]any{"vllmMode": "off"}}}},
		{"cors": map[string]any{"enabled": true, "allowOrigins": []any{"*"}, "allowCredentials": true}},
		{"cors": map[string]any{"enabled": true, "allowOrigins": []any{"not-an-origin"}}},
		{"cache": map[string]any{"enabled": true, "ttlMs": 10}},
		{"models": []any{
			map[string]any{"name": "m1", "aliases": []any{"shared"}, "upstreams": []any{"u1"}},
			map[string]any{"name": "m2", "aliases": []any{"shared"}, "upstreams": []any{"u1"}},
		}, "upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://llm.example.com", "monitor": map[string]any{"vllmMode": "off"}}}},
		{"models": []any{map[string]any{"name": "m1", "inputPricePer1M": -1, "upstreams": []any{"u1"}}}, "upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://llm.example.com", "monitor": map[string]any{"vllmMode": "off"}}}},
	}
	for i, raw := range badCases {
		if _, err := NormalizeConfig(raw); err == nil {
			t.Fatalf("bad p1 case %d should be rejected", i)
		}
	}
}

func TestExampleConfigsNormalizeGo(t *testing.T) {
	for _, name := range []string{"minimal.json", "airu.example.json"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "configs", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		cfg, err := ParseConfigJSON(data)
		if err != nil {
			t.Fatalf("parse example %s: %v", name, err)
		}
		if cfg.Observability.MetricsPath != "/metrics" || !cfg.Logging.AccessLog {
			t.Fatalf("%s defaults wrong: %+v", name, cfg.Observability)
		}
		for _, u := range cfg.Upstreams {
			if u.Monitor.VllmMode == "auto" {
				t.Fatalf("%s should default vllmMode to off/non-auto, got %s", name, u.ID)
			}
		}
	}
}

func FuzzNormalizeConfigJSON(f *testing.F) {
	minimal, _ := os.ReadFile(filepath.Join("..", "..", "configs", "minimal.json"))
	f.Add(minimal)
	f.Add([]byte(`{"logging":{"format":"json","level":"warn"},"observability":{"tracing":{"headers":{"A":"b"}}},"upstreams":[{"id":"u1","name":"U1","baseUrl":"http://127.0.0.1:8000","query":{"a":"b"},"oauth":{"enabled":true,"tokenUrl":"http://id/token","clientId":"c"},"monitor":{"vllmMode":"off"}}],"models":[{"name":"m","upstreams":["u1"]}]}`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`null`))
	f.Add([]byte(`{"models":[{"name":"x","upstreams":[]}],"vip":{"tokens":["a"]}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var raw any
		if err := dec.Decode(&raw); err != nil {
			return
		}
		if _, ok := raw.(map[string]any); !ok {
			return
		}
		_, _ = NormalizeConfig(raw)
	})
}

func FuzzCheckPasswordStrength(f *testing.F) {
	f.Add("Admin@123456")
	f.Add("")
	f.Add("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	f.Fuzz(func(t *testing.T, password string) {
		ok, errs, msg := CheckPasswordStrength(password)
		if ok && (len(errs) != 0 || msg != "") {
			t.Fatalf("ok password with errors: %v %s", errs, msg)
		}
		if !ok && (len(errs) == 0 || !strings.Contains(msg, "密码强度不足")) {
			t.Fatalf("bad password without errors: %v %q", errs, msg)
		}
	})
}

func TestConfigSchemaCoversTopLevelGo(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "config.schema.json"))
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	var schema struct {
		Properties map[string]any `json:"properties"`
		Defs       map[string]any `json:"$defs"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("schema JSON invalid: %v", err)
	}
	typ := reflect.TypeOf(Config{})
	for i := 0; i < typ.NumField(); i++ {
		tag := typ.Field(i).Tag.Get("json")
		name := strings.Split(tag, ",")[0]
		if name == "" || name == "-" {
			continue
		}
		if _, ok := schema.Properties[name]; !ok {
			t.Fatalf("config schema missing top-level property %q", name)
		}
	}
	for _, def := range []string{"auth", "scheduler", "collector", "proxy", "logging", "watchdog", "affinity", "dynamicPool", "rateLimit", "report", "ipBlock", "lowPriorityIps", "vip", "observability", "tracing", "apiKeys", "cluster", "listener", "datasource", "upstream", "monitor", "oauth", "modelRoute"} {
		if _, ok := schema.Defs[def]; !ok {
			t.Fatalf("config schema missing definition %q", def)
		}
	}
}
