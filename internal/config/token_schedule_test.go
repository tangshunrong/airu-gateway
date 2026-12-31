package config

import (
	"fmt"
	"strings"
	"testing"
)

func TestModelTokenScheduleConfigValidationGo(t *testing.T) {
	base := func(ts any) map[string]any {
		return map[string]any{
			"upstreams": []any{map[string]any{"id": "u1", "name": "U1", "baseUrl": "http://127.0.0.1:8001"}},
			"models": []any{map[string]any{
				"name": "m1", "upstreams": []any{"u1"}, "tokenSchedule": ts,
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

	cfg, errs := check(base(map[string]any{
		"allDayTokens":  []any{" key-id ", "prod-key", "prod-key"},
		"offPeakTokens": []any{"batch-key"},
	}))
	if len(errs) != 0 {
		t.Fatalf("valid tokenSchedule should pass: %v", errs)
	}
	ts := cfg.Models[0].TokenSchedule
	if len(ts.AllDayTokens) != 2 || ts.AllDayTokens[0] != "key-id" || ts.AllDayTokens[1] != "prod-key" || len(ts.OffPeakTokens) != 1 || ts.OffPeakTokens[0] != "batch-key" {
		t.Fatalf("tokenSchedule not normalized: %+v", ts)
	}

	// Empty/missing is valid and means unrestricted.
	if cfg, errs := check(base(nil)); len(errs) != 0 || len(cfg.Models[0].TokenSchedule.AllDayTokens) != 0 {
		t.Fatalf("missing tokenSchedule should be valid/unrestricted: cfg=%+v errs=%v", cfg, errs)
	}

	bad := []struct {
		name string
		ts   any
		want string
	}{
		{"not-object", []any{"k"}, "必须是对象"},
		{"list-not-array", map[string]any{"allDayTokens": "k"}, "必须是字符串数组"},
		{"list-item-not-string", map[string]any{"offPeakTokens": []any{1}}, "必须是字符串数组"},
		{"overlap", map[string]any{"allDayTokens": []any{"k"}, "offPeakTokens": []any{"k"}}, "不能同时出现在全时段与闲时列表中"},
		{"too-long", map[string]any{"allDayTokens": []any{strings.Repeat("a", 129)}}, "中的 Token 无效"},
		{"control", map[string]any{"allDayTokens": []any{"bad\nkey"}}, "中的 Token 无效"},
		{"too-many", map[string]any{"allDayTokens": makeTokenList(1001)}, "最多支持 1000 项"},
	}
	for _, tc := range bad {
		_, errs := check(base(tc.ts))
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "；"), tc.want) {
			t.Fatalf("%s tokenSchedule should fail with %q, got %v", tc.name, tc.want, errs)
		}
	}
}

func makeTokenList(n int) []any {
	out := make([]any, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf("token-%04d", i))
	}
	return out
}
