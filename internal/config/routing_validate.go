package config

import (
	"fmt"
	"math"
)

func validateSmartRoutingConfig(cfg *Config) []string {
	var errs []string
	sr := cfg.Scheduler.SmartRouting
	numCheck := func(label string, v, min, max float64, integer bool) {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < min || v > max || (integer && v != math.Trunc(v)) {
			errs = append(errs, fmt.Sprintf("%s 无效（应在 %v-%v 之间%s）", label, min, max, map[bool]string{true: "且为整数"}[integer]))
		}
	}
	if sr.LatencyWeight != 0 {
		numCheck("scheduler.smartRouting.latencyWeight", sr.LatencyWeight, 0, 100, false)
	}
	if sr.CostWeight != 0 {
		numCheck("scheduler.smartRouting.costWeight", sr.CostWeight, 0, 100, false)
	}
	numCheck("scheduler.smartRouting.outlierWindow", sr.OutlierWindow, 2, 1000, true)
	numCheck("scheduler.smartRouting.outlierErrorRate", sr.OutlierErrorRate, 1, 100, false)
	numCheck("scheduler.smartRouting.outlierMinRequests", sr.OutlierMinRequests, 1, 1000, true)
	numCheck("scheduler.smartRouting.outlierCooldownMs", sr.OutlierCooldownMs, 100, 3600000, true)

	for i := range cfg.Upstreams {
		up := &cfg.Upstreams[i]
		label := up.Name
		if label == "" {
			label = up.ID
		}
		if up.InputCostPer1M < 0 || up.InputCostPer1M > 1e6 || math.IsNaN(up.InputCostPer1M) || math.IsInf(up.InputCostPer1M, 0) {
			errs = append(errs, fmt.Sprintf("服务实例「%s」inputCostPer1M 应为 0-1000000 的数字", label))
		}
		if up.OutputCostPer1M < 0 || up.OutputCostPer1M > 1e6 || math.IsNaN(up.OutputCostPer1M) || math.IsInf(up.OutputCostPer1M, 0) {
			errs = append(errs, fmt.Sprintf("服务实例「%s」outputCostPer1M 应为 0-1000000 的数字", label))
		}
		if up.MaxRPM < 0 || up.MaxRPM > 1e9 || up.MaxRPM != math.Trunc(up.MaxRPM) || math.IsNaN(up.MaxRPM) {
			errs = append(errs, fmt.Sprintf("服务实例「%s」maxRpm 应为 0-1000000000 的整数", label))
		}
		if up.MaxTPM < 0 || up.MaxTPM > 1e13 || up.MaxTPM != math.Trunc(up.MaxTPM) || math.IsNaN(up.MaxTPM) {
			errs = append(errs, fmt.Sprintf("服务实例「%s」maxTpm 应为 0-10000000000000 的整数", label))
		}
		if up.MaxConcurrency < 0 || up.MaxConcurrency > 1e6 || up.MaxConcurrency != math.Trunc(up.MaxConcurrency) || math.IsNaN(up.MaxConcurrency) {
			errs = append(errs, fmt.Sprintf("服务实例「%s」maxConcurrency 应为 0-1000000 的整数（0=不限）", label))
		}
		if up.RequestTimeoutMs != nil {
			v := *up.RequestTimeoutMs
			if math.IsNaN(v) || v != math.Trunc(v) || v < 0 || v > 3600000 {
				errs = append(errs, fmt.Sprintf("服务实例「%s」requestTimeoutMs 应为 0-3600000 的整数（0=沿用模型/全局）", label))
			}
		}
		if up.IdleTimeoutMs != nil {
			v := *up.IdleTimeoutMs
			if math.IsNaN(v) || v != math.Trunc(v) || v < 0 || v > 3600000 || (v > 0 && v < 1000) {
				errs = append(errs, fmt.Sprintf("服务实例「%s」idleTimeoutMs 应为 0（沿用模型/全局）或 1000-3600000 的整数", label))
			}
		}
	}

	orgNames := map[string]bool{}
	for _, o := range cfg.Organizations {
		if o.Name == "" || len([]rune(o.Name)) > 100 || hasControl(o.Name) {
			errs = append(errs, "organizations 中存在无效组织名称")
			continue
		}
		if orgNames[o.Name] {
			errs = append(errs, "organizations 组织名称重复："+o.Name)
		}
		orgNames[o.Name] = true
		if o.DailyBudgetUsd < 0 || o.MonthlyBudgetUsd < 0 || math.IsNaN(o.DailyBudgetUsd) || math.IsNaN(o.MonthlyBudgetUsd) {
			errs = append(errs, fmt.Sprintf("组织「%s」预算必须是非负数字", o.Name))
		}
	}
	for _, tm := range cfg.Teams {
		if tm.DailyBudgetUsd < 0 || tm.MonthlyBudgetUsd < 0 {
			errs = append(errs, fmt.Sprintf("团队「%s」预算必须是非负数字", tm.Name))
		}
		if tm.Org != "" && len(orgNames) > 0 && !orgNames[tm.Org] {
			errs = append(errs, fmt.Sprintf("团队「%s」引用了不存在的组织：%s", tm.Name, tm.Org))
		}
	}

	for i := range cfg.Models {
		m := &cfg.Models[i]
		if m.CachedInputPricePer1M != nil {
			v := *m.CachedInputPricePer1M
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1e6 {
				errs = append(errs, fmt.Sprintf("模型「%s」cachedInputPricePer1M 应为 0-1000000 的数字", m.Name))
			}
		}
		for _, item := range []struct {
			label string
			val   float64
		}{{"audioInputPricePer1M", m.AudioInputPricePer1M}, {"audioOutputPricePer1M", m.AudioOutputPricePer1M}, {"imagePrice", m.ImagePrice}} {
			if math.IsNaN(item.val) || math.IsInf(item.val, 0) || item.val < 0 || item.val > 1e6 {
				errs = append(errs, fmt.Sprintf("模型「%s」%s 应为 0-1000000 的数字", m.Name, item.label))
			}
		}
		c := m.Canary
		if !c.Enabled {
			continue
		}
		if math.IsNaN(c.Percent) || c.Percent < 0 || c.Percent > 100 {
			errs = append(errs, fmt.Sprintf("模型「%s」canary.percent 应在 0-100 之间", m.Name))
		}
		if len(c.Upstreams) == 0 {
			errs = append(errs, fmt.Sprintf("模型「%s」canary.enabled=true 时必须配置 canary.upstreams", m.Name))
		}
		for _, uid := range c.Upstreams {
			if !contains(m.Upstreams, uid) {
				errs = append(errs, fmt.Sprintf("模型「%s」canary.upstreams 引用的实例 %s 不在该模型的 upstreams 中", m.Name, uid))
			}
		}
	}
	return errs
}
