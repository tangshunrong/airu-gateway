package config

import (
	"fmt"
	"net/url"
	"strings"
)

// ModelDiscoveryConfig enables periodic probing of upstream /v1/models endpoints and optional auto-routing.
type ModelDiscoveryConfig struct {
	Enabled            bool    `json:"enabled"`
	IntervalMs         float64 `json:"intervalMs"`
	TimeoutMs          float64 `json:"timeoutMs"`
	AutoRoute          bool    `json:"autoRoute"`
	ExposeUnconfigured bool    `json:"exposeUnconfigured"`
}

func DefaultModelDiscovery() ModelDiscoveryConfig {
	return ModelDiscoveryConfig{Enabled: false, IntervalMs: 60000, TimeoutMs: 3000, AutoRoute: true, ExposeUnconfigured: true}
}

func normalizeModelDiscovery(raw any) ModelDiscoveryConfig {
	d := DefaultModelDiscovery()
	src, _ := isMap(raw)
	if src == nil {
		return d
	}
	out := ModelDiscoveryConfig{
		Enabled: d.Enabled, IntervalMs: numOr(src["intervalMs"], d.IntervalMs), TimeoutMs: numOr(src["timeoutMs"], d.TimeoutMs),
		AutoRoute: d.AutoRoute, ExposeUnconfigured: d.ExposeUnconfigured,
	}
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if v, ok := src["autoRoute"].(bool); ok {
		out.AutoRoute = v
	}
	if v, ok := src["exposeUnconfigured"].(bool); ok {
		out.ExposeUnconfigured = v
	}
	if out.IntervalMs < 1000 {
		out.IntervalMs = 1000
	}
	if out.IntervalMs > 86400000 {
		out.IntervalMs = 86400000
	}
	if out.TimeoutMs < 100 {
		out.TimeoutMs = d.TimeoutMs
	}
	if out.TimeoutMs > 60000 {
		out.TimeoutMs = 60000
	}
	return out
}

// HedgingConfig configures same-request hedging across candidate upstreams (non-streaming).
type HedgingConfig struct {
	Enabled     bool    `json:"enabled"`
	DelayMs     float64 `json:"delayMs"`
	MaxParallel float64 `json:"maxParallel"`
}

// CostRoutingConfig routes simple prompts to cheaper upstreams and complex prompts to premium ones.
type CostRoutingConfig struct {
	Enabled               bool     `json:"enabled"`
	SimpleMaxPromptTokens float64  `json:"simpleMaxPromptTokens"`
	ComplexKeywords       []string `json:"complexKeywords,omitempty"`
	SimpleUpstreams       []string `json:"simpleUpstreams,omitempty"`
	ComplexUpstreams      []string `json:"complexUpstreams,omitempty"`
}

// OrgRateLimitConfig configures aggregate limits for an organization across all its API keys.
type OrgRateLimitConfig struct {
	Rpm             float64 `json:"rpm"`
	Tpm             float64 `json:"tpm"`
	Concurrency     float64 `json:"concurrency"`
	DailyRequests   float64 `json:"dailyRequests"`
	DailyTokens     float64 `json:"dailyTokens"`
	MonthlyRequests float64 `json:"monthlyRequests"`
	MonthlyTokens   float64 `json:"monthlyTokens"`
}

// MFAPolicyConfig configures mandatory TOTP enrollment for local/built-in accounts.
type MFAPolicyConfig struct {
	Enforce bool     `json:"enforce"`
	Roles   []string `json:"roles"`
}

func DefaultMFAPolicy() MFAPolicyConfig {
	return MFAPolicyConfig{Enforce: false, Roles: []string{"admin", "superuser", "org_admin"}}
}

func normalizeMFAPolicy(raw any) MFAPolicyConfig {
	d := DefaultMFAPolicy()
	src, _ := isMap(raw)
	if src == nil {
		return d
	}
	out := MFAPolicyConfig{Enforce: d.Enforce, Roles: append([]string(nil), d.Roles...)}
	if v, ok := src["enforce"].(bool); ok {
		out.Enforce = v
	}
	if arr, ok := src["roles"].([]any); ok {
		roles := []string{}
		for _, item := range arr {
			r := strings.ToLower(strings.TrimSpace(toStr(item)))
			if r != "" && !contains(roles, r) {
				roles = append(roles, r)
			}
		}
		if len(roles) > 0 {
			out.Roles = roles
		}
	}
	return out
}

func normalizeOrgRateLimit(raw any) OrgRateLimitConfig {
	src, _ := isMap(raw)
	if src == nil {
		return OrgRateLimitConfig{}
	}
	return OrgRateLimitConfig{
		Rpm: numOr(src["rpm"], 0), Tpm: numOr(src["tpm"], 0), Concurrency: numOr(src["concurrency"], 0),
		DailyRequests: numOr(src["dailyRequests"], 0), DailyTokens: numOr(src["dailyTokens"], 0),
		MonthlyRequests: numOr(src["monthlyRequests"], 0), MonthlyTokens: numOr(src["monthlyTokens"], 0),
	}
}

func normalizeCostRouting(raw any) CostRoutingConfig {
	src, _ := isMap(raw)
	if src == nil {
		return CostRoutingConfig{}
	}
	out := CostRoutingConfig{
		SimpleMaxPromptTokens: numOr(src["simpleMaxPromptTokens"], 512),
		SimpleUpstreams:       normalizeStringSliceRaw(src["simpleUpstreams"]),
		ComplexUpstreams:      normalizeStringSliceRaw(src["complexUpstreams"]),
	}
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if arr, ok := src["complexKeywords"].([]any); ok {
		for _, item := range arr {
			kw := strings.TrimSpace(toStr(item))
			if kw != "" && !contains(out.ComplexKeywords, kw) && len(out.ComplexKeywords) < 64 {
				out.ComplexKeywords = append(out.ComplexKeywords, kw)
			}
		}
	}
	return out
}

func normalizeHedging(raw any) HedgingConfig {
	d := HedgingConfig{Enabled: false, DelayMs: 500, MaxParallel: 2}
	src, _ := isMap(raw)
	if src == nil {
		return d
	}
	out := HedgingConfig{Enabled: d.Enabled, DelayMs: numOr(src["delayMs"], d.DelayMs), MaxParallel: numOr(src["maxParallel"], d.MaxParallel)}
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if out.DelayMs < 1 {
		out.DelayMs = d.DelayMs
	}
	if out.DelayMs > 60000 {
		out.DelayMs = 60000
	}
	if out.MaxParallel < 2 {
		out.MaxParallel = 2
	}
	if out.MaxParallel > 4 {
		out.MaxParallel = 4
	}
	return out
}

func validateAdvancedV2(cfg *Config) []string {
	var errs []string
	md := cfg.ModelDiscovery
	if md.IntervalMs < 1000 || md.IntervalMs > 86400000 {
		errs = append(errs, "modelDiscovery.intervalMs 应在 1000-86400000 之间")
	}
	if md.TimeoutMs < 100 || md.TimeoutMs > 60000 {
		errs = append(errs, "modelDiscovery.timeoutMs 应在 100-60000 之间")
	}
	j := cfg.JWTAuth
	if j.Enabled && (j.JWKSRefreshSec < 30 || j.JWKSRefreshSec > 86400) {
		errs = append(errs, "jwtAuth.jwksRefreshSec 应在 30-86400 秒之间")
	}
	sr := cfg.Scheduler.SmartRouting
	if sr.SloWeight < 0 || sr.SloWeight > 100 {
		errs = append(errs, "scheduler.smartRouting.sloWeight 应在 0-100 之间")
	}
	if sr.SloMinSamples < 1 || sr.SloMinSamples > 10000 {
		errs = append(errs, "scheduler.smartRouting.sloMinSamples 应在 1-10000 之间")
	}
	h := cfg.Scheduler.Hedging
	if h.Enabled && (h.DelayMs < 1 || h.DelayMs > 60000 || h.MaxParallel < 2 || h.MaxParallel > 4) {
		errs = append(errs, "scheduler.hedging.delayMs 应在 1-60000 且 maxParallel 在 2-4 之间")
	}
	mp := cfg.MFAPolicy
	if mp.Enforce && len(mp.Roles) == 0 {
		errs = append(errs, "mfaPolicy.enforce=true 时 roles 不能为空")
	}
	for _, r := range mp.Roles {
		if r != "viewer" && r != "admin" && r != "org_admin" && r != "superuser" {
			errs = append(errs, fmt.Sprintf("mfaPolicy.roles 中存在无效角色：%s", r))
		}
	}
	for i := range cfg.Organizations {
		rl := cfg.Organizations[i].RateLimit
		for _, item := range []struct {
			name string
			val  float64
		}{{"rpm", rl.Rpm}, {"tpm", rl.Tpm}, {"concurrency", rl.Concurrency}, {"dailyRequests", rl.DailyRequests}, {"dailyTokens", rl.DailyTokens}, {"monthlyRequests", rl.MonthlyRequests}, {"monthlyTokens", rl.MonthlyTokens}} {
			if item.val < 0 {
				errs = append(errs, fmt.Sprintf("组织「%s」rateLimit.%s 不能为负数", cfg.Organizations[i].Name, item.name))
			}
		}
	}
	for i := range cfg.Upstreams {
		up := &cfg.Upstreams[i]
		if len([]rune(up.Org)) > 100 || hasControl(up.Org) {
			errs = append(errs, fmt.Sprintf("服务实例「%s」org 无效（最长 100 字符且不能包含控制字符）", up.Name))
		}
		if len([]rune(up.Region)) > 64 || hasControl(up.Region) || strings.ContainsAny(up.Region, " \t") {
			errs = append(errs, fmt.Sprintf("服务实例「%s」region 无效（最长 64 字符且不能包含空白/控制字符）", up.Name))
		}
		if up.LatencySloMs < 0 || up.LatencySloMs > 3600000 {
			errs = append(errs, fmt.Sprintf("服务实例「%s」latencySloMs 应在 0-3600000 之间", up.Name))
		}
	}
	orgNames := map[string]bool{}
	for _, o := range cfg.Organizations {
		orgNames[o.Name] = true
	}
	upByID := map[string]*Upstream{}
	for i := range cfg.Upstreams {
		upByID[cfg.Upstreams[i].ID] = &cfg.Upstreams[i]
	}
	routeByName := map[string]*ModelRoute{}
	for i := range cfg.Models {
		routeByName[cfg.Models[i].Name] = &cfg.Models[i]
	}
	for i := range cfg.Models {
		m := &cfg.Models[i]
		if len([]rune(m.Org)) > 100 || hasControl(m.Org) {
			errs = append(errs, fmt.Sprintf("模型「%s」org 无效（最长 100 字符且不能包含控制字符）", m.Name))
		}
		if m.Org != "" && len(orgNames) > 0 && !orgNames[m.Org] {
			errs = append(errs, fmt.Sprintf("模型「%s」引用了不存在的组织：%s", m.Name, m.Org))
		}
		if len(m.Regions) > 16 {
			errs = append(errs, fmt.Sprintf("模型「%s」regions 最多 16 个", m.Name))
		}
		seenRegion := map[string]bool{}
		for _, rg := range m.Regions {
			if rg == "" || len([]rune(rg)) > 64 || hasControl(rg) || strings.ContainsAny(rg, " \t") {
				errs = append(errs, fmt.Sprintf("模型「%s」regions 中存在无效区域名", m.Name))
				continue
			}
			if seenRegion[rg] {
				errs = append(errs, fmt.Sprintf("模型「%s」regions 区域重复：%s", m.Name, rg))
			}
			seenRegion[rg] = true
		}
		for _, uid := range m.Upstreams {
			up := upByID[uid]
			if up == nil {
				continue
			}
			if up.Org != "" && up.Org != m.Org {
				errs = append(errs, fmt.Sprintf("模型「%s」（组织 %q）引用了其他组织的服务实例 %s（组织 %q）", m.Name, m.Org, uid, up.Org))
			}
		}
		for _, fb := range m.FallbackModels {
			if fb == m.Name {
				continue
			}
			if fr := routeByName[fb]; fr != nil && fr.Org != m.Org {
				errs = append(errs, fmt.Sprintf("模型「%s」（组织 %q）的 fallbackModels 不能跨组织引用 %s（组织 %q）", m.Name, m.Org, fb, fr.Org))
			}
		}
		c := m.Canary
		if c.Enabled {
			switch c.StickyBy {
			case "", "user", "request", "api_key", "team", "org", "client_ip", "header":
			default:
				errs = append(errs, fmt.Sprintf("模型「%s」canary.stickyBy 无效（可选 user/request/api_key/team/org/client_ip/header）", m.Name))
			}
			if c.StickyBy == "header" && (c.Header == "" || len(c.Header) > 128 || hasControl(c.Header)) {
				errs = append(errs, fmt.Sprintf("模型「%s」canary.stickyBy=header 时必须配置有效 header 名称", m.Name))
			}
		}
		cr := m.CostRouting
		if cr.Enabled {
			if cr.SimpleMaxPromptTokens < 1 || cr.SimpleMaxPromptTokens > 10000000 {
				errs = append(errs, fmt.Sprintf("模型「%s」costRouting.simpleMaxPromptTokens 应在 1-10000000 之间", m.Name))
			}
			for _, uid := range append(append([]string(nil), cr.SimpleUpstreams...), cr.ComplexUpstreams...) {
				if !contains(m.Upstreams, uid) {
					errs = append(errs, fmt.Sprintf("模型「%s」costRouting 引用的实例 %s 不在该模型的 upstreams 中", m.Name, uid))
				}
			}
			for _, kw := range cr.ComplexKeywords {
				if len([]rune(kw)) > 128 || hasControl(kw) {
					errs = append(errs, fmt.Sprintf("模型「%s」costRouting.complexKeywords 中存在无效关键词", m.Name))
				}
			}
		}
	}
	return errs
}

// validateHTTPURLs used by tests to ensure helper works for newly added URL fields.
func validateHTTPURLs(field, raw string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
