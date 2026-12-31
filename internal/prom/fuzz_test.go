package prom

import "testing"

func FuzzParseTargetList(f *testing.F) {
	f.Add("10.0.1.11-14:9100")
	f.Add("10.0.0.0/29:9100,llm-01:9100")
	f.Add("a.b.c.11-a.b.c.14")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		out, err := ParseTargetList(s)
		if err == nil {
			for _, target := range out {
				if target == "" {
					t.Fatalf("empty target from %q", s)
				}
			}
		}
		_, _ = ParseChipList(s)
	})
}

func FuzzParseVllmMetrics(f *testing.F) {
	f.Add("vllm:num_requests_running{model_name=\"m\"} 3\nvllm:num_requests_waiting{model_name=\"m\"} 1\n")
	f.Add("garbage {{{")
	f.Add("vllm:kv_cache_usage_perc 0.5\n")
	f.Fuzz(func(t *testing.T, text string) {
		_ = ParseVllmMetrics(text)
	})
}
