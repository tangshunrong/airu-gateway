package prom

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/tangshunrong/airu-gateway/internal/util"
)

// vLLM 新旧指标名兼容列表（冒号/下划线两套命名）。
var (
	VLLMRunningMetrics = []string{"vllm:num_requests_running", "vllm_num_requests_running"}
	VLLMWaitingMetrics = []string{"vllm:num_requests_waiting", "vllm_num_requests_waiting"}
	VLLMKVCacheMetrics = []string{
		"vllm:kv_cache_usage_perc",
		"vllm_kv_cache_usage_perc",
		"vllm:gpu_cache_usage_perc",
		"vllm_gpu_cache_usage_perc",
	}
	VLLMPrefixCacheHitRateMetrics = []string{
		"vllm:gpu_prefix_cache_hit_rate",
		"vllm_gpu_prefix_cache_hit_rate",
		"vllm:prefix_cache_hit_rate",
		"vllm_prefix_cache_hit_rate",
	}
	VLLMPrefixCacheMetrics = []string{
		"vllm:gpu_prefix_cache_hit_rate",
		"vllm_gpu_prefix_cache_hit_rate",
		"vllm:prefix_cache_hit_rate",
		"vllm_prefix_cache_hit_rate",
	}
	VLLMPrefixCacheQueryMetrics = []string{
		"vllm:prefix_cache_queries_total", "vllm_prefix_cache_queries_total",
		"vllm:prefix_cache_queries", "vllm_prefix_cache_queries",
		"vllm:gpu_prefix_cache_queries_total", "vllm_gpu_prefix_cache_queries_total",
	}
	VLLMPrefixCacheHitsMetrics = []string{
		"vllm:prefix_cache_hits_total", "vllm_prefix_cache_hits_total",
		"vllm:prefix_cache_hits", "vllm_prefix_cache_hits",
		"vllm:gpu_prefix_cache_hits_total", "vllm_gpu_prefix_cache_hits_total",
	}
	VLLMModelLabels = []string{"model_name", "model", "served_model_name", "modelName", "model_id", "deployment"}
)

// NormalizePercent vLLM KV Cache 可能上报 0~1 比例，统一换算成 0~100 百分比；>1 视为已是百分比。
func NormalizePercent(value float64) (float64, bool) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	pct := value
	if value <= 1.000001 {
		pct = value * 100
	}
	return util.Clamp(pct, 0, 100), true
}

// ParsedVllmMetrics 解析 /metrics 文本得到的 vLLM 引擎指标。
type ParsedVllmMetrics struct {
	Running        *float64
	Waiting        *float64
	KVCache        *float64
	PrefixCacheHit *float64 // 0-100 percentage (higher = better prefix cache reuse)
	Metrics        map[string]string
	Found          bool
}

var metricLineRe = regexp.MustCompile(`^([A-Za-z_:][A-Za-z0-9_:]*)(?:\{[^}]*\})?\s+(\S+)`)

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// ParseVllmMetrics 解析 vLLM /metrics 文本：running/waiting 多条序列求和，KV Cache 取最高占用。
func ParseVllmMetrics(text string) ParsedVllmMetrics {
	type sumItem struct {
		sum   float64
		count int
	}
	sums := map[string]*sumItem{}
	kvRaw := map[string][]float64{}
	prefixRateRaw := map[string][]float64{}
	prefixCounters := map[string]float64{}
	add := func(name string, value float64) {
		it := sums[name]
		if it == nil {
			it = &sumItem{}
			sums[name] = it
		}
		it.sum += value
		it.count++
	}

	lines := strings.Split(text, "\n")
	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		c0 := line[0]
		if c0 == '#' || c0 == ' ' || c0 == '\t' {
			continue
		}
		if !strings.Contains(line, "vllm") {
			continue
		}
		m := metricLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name := m[1]
		value, err := strconv.ParseFloat(m[2], 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			continue
		}
		if contains(VLLMRunningMetrics, name) || contains(VLLMWaitingMetrics, name) {
			add(name, math.Max(0, value))
		} else if contains(VLLMKVCacheMetrics, name) {
			kvRaw[name] = append(kvRaw[name], math.Max(0, value))
		} else if contains(VLLMPrefixCacheHitRateMetrics, name) {
			prefixRateRaw[name] = append(prefixRateRaw[name], math.Max(0, value))
		} else if contains(VLLMPrefixCacheQueryMetrics, name) || contains(VLLMPrefixCacheHitsMetrics, name) {
			prefixCounters[name] += math.Max(0, value)
		}
	}

	pickSum := func(candidates []string) (*float64, string) {
		for _, name := range candidates {
			if it := sums[name]; it != nil && it.count > 0 {
				v := util.Round(it.sum, 2)
				return &v, name
			}
		}
		return nil, ""
	}
	pickKV := func() (*float64, string) {
		for _, name := range VLLMKVCacheMetrics {
			arr := kvRaw[name]
			if len(arr) == 0 {
				continue
			}
			maxRaw := arr[0]
			for _, v := range arr[1:] {
				if v > maxRaw {
					maxRaw = v
				}
			}
			pct := maxRaw
			if maxRaw <= 1.000001 {
				pct = maxRaw * 100
			}
			v := util.Round(util.Clamp(pct, 0, 100), 2)
			return &v, name
		}
		return nil, ""
	}

	running, rName := pickSum(VLLMRunningMetrics)
	waiting, wName := pickSum(VLLMWaitingMetrics)
	kv, kName := pickKV()
	var prefixHit *float64
	prefixName := ""
	for _, name := range VLLMPrefixCacheHitRateMetrics {
		arr := prefixRateRaw[name]
		if len(arr) == 0 {
			continue
		}
		sum := 0.0
		for _, v := range arr {
			sum += v
		}
		avg := sum / float64(len(arr))
		if avg <= 1.000001 {
			avg *= 100
		}
		v := util.Round(util.Clamp(avg, 0, 100), 2)
		prefixHit = &v
		prefixName = name
		break
	}
	if prefixHit == nil {
		var queries, hits float64
		for _, name := range VLLMPrefixCacheQueryMetrics {
			if v, ok := prefixCounters[name]; ok && v > 0 {
				queries = v
				break
			}
		}
		for _, name := range VLLMPrefixCacheHitsMetrics {
			if v, ok := prefixCounters[name]; ok {
				hits = v
				break
			}
		}
		if queries > 0 {
			v := util.Round(util.Clamp(hits/queries*100, 0, 100), 2)
			prefixHit = &v
			prefixName = "prefix_cache_hit_rate(counter)"
		}
	}
	metrics := map[string]string{"running": rName, "waiting": wName, "kvCache": kName, "prefixCacheHit": prefixName}
	return ParsedVllmMetrics{
		Running:        running,
		Waiting:        waiting,
		KVCache:        kv,
		PrefixCacheHit: prefixHit,
		Metrics:        metrics,
		Found:          running != nil || waiting != nil || kv != nil || prefixHit != nil,
	}
}
