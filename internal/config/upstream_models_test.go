package config

import (
	"testing"
)

func TestUpstreamModelsNormalizationAndValidation(t *testing.T) {
	base := func(um any) map[string]any {
		return map[string]any{
			"upstreams": []any{
				map[string]any{"id": "u1", "name": "U1", "baseUrl": "https://u1.example.com", "monitor": map[string]any{"vllmMode": "off"}},
				map[string]any{"id": "u2", "name": "U2", "baseUrl": "https://u2.example.com", "monitor": map[string]any{"vllmMode": "off"}},
			},
			"models": []any{
				map[string]any{"name": "chat", "upstreams": []any{"u1", "u2"}, "upstreamModels": um},
			},
		}
	}
	cfg, err := NormalizeConfig(base(map[string]any{"u1": " qwen-7b ", "u2": "qwen-14b", "": "ignored", "u3": "ignored"}))
	if err == nil {
		t.Fatalf("unknown upstream key should be rejected, cfg=%+v", cfg.Models)
	}
	for _, str := range []string{"chat", "u3"} {
		if !strContainsError(err.Error(), str) {
			t.Fatalf("error should mention %q: %v", str, err)
		}
	}

	cfg, err = NormalizeConfig(base(map[string]any{"u1": " qwen-7b ", "u2": "", "emptykey": ""}))
	if err != nil {
		t.Fatalf("valid upstreamModels rejected: %v", err)
	}
	um := cfg.Models[0].UpstreamModels
	if len(um) != 1 || um["u1"] != "qwen-7b" {
		t.Fatalf("unexpected normalized upstreamModels: %+v", um)
	}

	if _, err := NormalizeConfig(base(map[string]any{"u1": "bad\nname"})); err == nil {
		t.Fatal("control characters in upstream model name should be rejected")
	}
	if _, err := NormalizeConfig(base([]any{"u1"})); err == nil {
		t.Fatal("non-object upstreamModels should be rejected")
	}
}

func strContainsError(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
