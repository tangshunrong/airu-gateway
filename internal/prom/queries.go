package prom

import (
	"regexp"
	"strings"

	"github.com/tangshunrong/airu-gateway/internal/util"
)

type Queries struct {
	NpuUtil         string `json:"npuUtil"`
	NpuHbm          string `json:"npuHbm"`
	NpuTemp         string `json:"npuTemp"`
	VllmRunning     string `json:"vllmRunning"`
	VllmWaiting     string `json:"vllmWaiting"`
	VllmKvCache     string `json:"vllmKvCache"`
	VllmPrefixCache string `json:"vllmPrefixCache,omitempty"`
}

var QueryKeys = []string{"npuUtil", "npuHbm", "npuTemp", "vllmRunning", "vllmWaiting", "vllmKvCache", "vllmPrefixCache"}
var NPUQueryKeys = []string{"npuUtil", "npuHbm", "npuTemp"}
var VLLMQueryKeys = []string{"vllmRunning", "vllmWaiting", "vllmKvCache", "vllmPrefixCache"}

// DefaultQueries 通用示例模板：
//   - 加速卡指标（npuUtil / npuHbm / npuTemp）使用中性的 accelerator_* 示例指标名，
//     请按实际监控系统（Prometheus exporter 等）的指标名、标签在数据源中修改；
//   - 引擎指标（vllmRunning / vllmWaiting / vllmKvCache）兼容 vLLM 常见的新旧命名，
//     不使用引擎指标时留空即可。
var DefaultQueries = Queries{
	NpuUtil:         `avg(accelerator_utilization{instance="{target}"{chips}})`,
	NpuHbm:          `sum(accelerator_memory_used_bytes{instance="{target}"{chips}}) / sum(accelerator_memory_total_bytes{instance="{target}"{chips}}) * 100`,
	NpuTemp:         `max(accelerator_temperature_celsius{instance="{target}"{chips}})`,
	VllmRunning:     `sum(vllm:num_requests_running{instance="{target}"}) or sum(vllm_num_requests_running{instance="{target}"})`,
	VllmWaiting:     `sum(vllm:num_requests_waiting{instance="{target}"}) or sum(vllm_num_requests_waiting{instance="{target}"})`,
	VllmKvCache:     `avg(vllm:kv_cache_usage_perc{instance="{target}"}) or avg(vllm_kv_cache_usage_perc{instance="{target}"}) or avg(vllm:gpu_cache_usage_perc{instance="{target}"}) or avg(vllm_gpu_cache_usage_perc{instance="{target}"})`,
	VllmPrefixCache: `avg(vllm:gpu_prefix_cache_hit_rate{instance="{target}"}) or avg(vllm_prefix_cache_hit_rate{instance="{target}"}) or avg(vllm:prefix_cache_hit_rate{instance="{target}"})`,
}

// QuerySpec 一条渲染后的 PromQL 查询。
type QuerySpec struct {
	MetricKey   string
	TemplateKey string
	Target      string
	Query       string
	SourceID    string
}

func (q Queries) Get(key string) string {
	switch key {
	case "npuUtil":
		return q.NpuUtil
	case "npuHbm":
		return q.NpuHbm
	case "npuTemp":
		return q.NpuTemp
	case "vllmRunning":
		return q.VllmRunning
	case "vllmWaiting":
		return q.VllmWaiting
	case "vllmKvCache":
		return q.VllmKvCache
	case "vllmPrefixCache":
		return q.VllmPrefixCache
	}
	return ""
}

var safeLabelRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func safeLabel(label string) string {
	if safeLabelRe.MatchString(label) {
		return label
	}
	return ""
}

// BuildChipSelector 生成 PromQL 标签选择器后缀。
func BuildChipSelector(chipLabel string, rawChips any) (string, error) {
	label := safeLabel(chipLabel)
	if label == "" {
		return "", nil
	}
	chips, err := ParseChipList(rawChips)
	if err != nil {
		return "", err
	}
	if len(chips) == 0 {
		return "", nil
	}
	if len(chips) == 1 {
		return `, ` + label + `="` + util.PromLabelEscape(chips[0]) + `"`, nil
	}
	parts := make([]string, len(chips))
	for i, c := range chips {
		parts[i] = util.PromRegexEscape(c)
	}
	return `, ` + label + `=~"` + strings.Join(parts, "|") + `"`, nil
}

var templateVarRe = regexp.MustCompile(`\{(target|chips|model)\}`)

// RenderTemplate 只替换 {target} / {chips} / {model}，避免二次替换。
func RenderTemplate(tpl, target, chips, model string) string {
	return templateVarRe.ReplaceAllStringFunc(tpl, func(m string) string {
		switch m {
		case "{target}":
			return target
		case "{chips}":
			return chips
		case "{model}":
			return model
		}
		return m
	})
}

// RenderTemplate 直接替换传入字符串（调用方负责传已转义的值）。
func ResolveNPUQueries(sourceID, chipLabel string, q Queries, npuEnabled bool, rawTarget, rawChips any) ([]QuerySpec, error) {
	if !npuEnabled {
		return nil, nil
	}
	targets, err := ParseTargetListAny(rawTarget)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, nil
	}
	chips, err := BuildChipSelector(chipLabel, rawChips)
	if err != nil {
		return nil, err
	}
	out := make([]QuerySpec, 0, len(targets)*len(NPUQueryKeys))
	for _, target := range targets {
		for _, key := range NPUQueryKeys {
			tpl := strings.TrimSpace(q.Get(key))
			if tpl == "" {
				continue
			}
			query := strings.TrimSpace(RenderTemplate(tpl, util.PromLabelEscape(target), chips, ""))
			if query == "" {
				continue
			}
			out = append(out, QuerySpec{MetricKey: key, TemplateKey: key, Target: target, Query: query, SourceID: sourceID})
		}
	}
	return out, nil
}

// ResolveVllmQueries instance 模式：vllmTarget 留空时默认取 baseUrl 的 host:port；多 target / IP 段展开。
func ResolveVllmQueries(sourceID string, q Queries, rawTarget any, baseURL string) ([]QuerySpec, error) {
	targets, err := ParseTargetListAny(rawTarget)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		if def := util.DefaultVllmTarget(baseURL); def != "" {
			targets = []string{def}
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	out := make([]QuerySpec, 0, len(targets)*len(VLLMQueryKeys))
	for _, target := range targets {
		for _, key := range VLLMQueryKeys {
			tpl := strings.TrimSpace(q.Get(key))
			if tpl == "" {
				continue
			}
			query := strings.TrimSpace(RenderTemplate(tpl, util.PromLabelEscape(target), "", ""))
			if query == "" {
				continue
			}
			out = append(out, QuerySpec{MetricKey: key, TemplateKey: key, Target: target, Query: query, SourceID: sourceID})
		}
	}
	return out, nil
}

func modelLabelAgg(fn, metricName, target string) string {
	escaped := util.PromLabelEscape(target)
	parts := make([]string, len(VLLMModelLabels))
	for i, label := range VLLMModelLabels {
		parts[i] = metricName + `{` + label + `="` + escaped + `"}`
	}
	return fn + `(` + strings.Join(parts, " or ") + `)`
}

// BuildVllmModelQuery 按模型名写死的 vLLM 查询（兼容常见模型标签与新旧指标名）。
func BuildVllmModelQuery(metricKey, target string) string {
	var metrics []string
	var fn string
	switch metricKey {
	case "vllmRunning":
		metrics = VLLMRunningMetrics
		fn = "sum"
	case "vllmWaiting":
		metrics = VLLMWaitingMetrics
		fn = "sum"
	case "vllmPrefixCache":
		metrics = VLLMPrefixCacheMetrics
		fn = "avg"
	default:
		metrics = VLLMKVCacheMetrics
		fn = "avg"
	}
	parts := make([]string, len(metrics))
	for i, m := range metrics {
		parts[i] = modelLabelAgg(fn, m, target)
	}
	return strings.Join(parts, " or ")
}

// ResolveVllmModelQueries model 模式：只填模型名，使用内置查询。
func ResolveVllmModelQueries(sourceID string, rawTarget any) ([]QuerySpec, error) {
	targets, err := ParseTargetListAny(rawTarget)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, nil
	}
	out := make([]QuerySpec, 0, len(targets)*len(VLLMQueryKeys))
	for _, target := range targets {
		for _, key := range VLLMQueryKeys {
			out = append(out, QuerySpec{
				MetricKey: key, TemplateKey: key, Target: target,
				Query: BuildVllmModelQuery(key, target), SourceID: sourceID,
			})
		}
	}
	return out, nil
}
