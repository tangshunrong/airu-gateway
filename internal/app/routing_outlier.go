package app

import (
	"fmt"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
)

// recordUpstreamOutcome maintains a sliding success/failure window and ejects upstreams whose
// error rate reaches scheduler.smartRouting.outlierErrorRate.
func (g *Gateway) recordUpstreamOutcome(rt *scheduler.Runtime, success bool, cfg *config.Config, clientIP string) {
	if g == nil || rt == nil || cfg == nil {
		return
	}
	sr := cfg.Scheduler.SmartRouting
	if !sr.OutlierEnabled {
		return
	}
	now := time.Now().UnixMilli()
	win := int(sr.OutlierWindow)
	if win < 2 {
		win = 20
	}
	minReq := int(sr.OutlierMinRequests)
	if minReq < 1 {
		minReq = 1
	}
	cooldown := int64(sr.OutlierCooldownMs)
	if cooldown < 100 {
		cooldown = 30000
	}
	threshold := sr.OutlierErrorRate
	if threshold <= 0 {
		threshold = 50
	}
	ejected := false
	rate, total, fails := 0.0, 0, 0
	g.mu.Lock()
	rt.RecentOutcomes = append(rt.RecentOutcomes, success)
	if len(rt.RecentOutcomes) > win {
		rt.RecentOutcomes = rt.RecentOutcomes[len(rt.RecentOutcomes)-win:]
	}
	total = len(rt.RecentOutcomes)
	if total >= minReq {
		for _, ok := range rt.RecentOutcomes {
			if !ok {
				fails++
			}
		}
		rate = float64(fails) * 100 / float64(total)
		if rate >= threshold {
			until := now + cooldown
			if until > rt.CooldownUntil {
				rt.CooldownUntil = until
			}
			rt.OutlierUntil = until
			rt.LastError = fmt.Sprintf("outlier ejection: error rate %.0f%% (%d/%d)", rate, fails, total)
			rt.LastErrorAt = now
			rt.RecentOutcomes = nil
			ejected = true
		}
	}
	name := ""
	if rt.Cfg != nil {
		name = rt.Cfg.Name
	}
	g.mu.Unlock()
	if ejected && g.Logger != nil {
		extra := map[string]any{"upstreamId": rt.ID, "errorRate": rate, "cooldownMs": cooldown}
		if clientIP != "" {
			extra["ip"] = clientIP
		}
		g.Logger.Proxy("warn", fmt.Sprintf("[熔断] 实例「%s」错误率 %.0f%%（%d/%d）达到离群阈值，冷却 %dms", name, rate, fails, total, cooldown), extra)
	}
}
