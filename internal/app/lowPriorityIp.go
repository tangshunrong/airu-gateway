package app

import (
	"sync"
	"sync/atomic"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

// LowPriorityMatcher 低优先级 IP 段匹配：规则格式与 ipBlock 相同（单个 IPv4/IPv6、CIDR、
// IPv4/IPv6 范围、IPv4 通配）。按客户端 IP（X-Forwarded-For 第一跳 → X-Real-IP → 对端）
// 匹配；命中请求在动态连接池中使用独立低优先级队列（VIP > 普通 > 低优先级），
// 仅在没有普通/VIP 排队且 active < 普通有效上限 limit 时放行（不使用 VIP 预留槽位）。
type LowPriorityMatcher struct {
	g         *Gateway
	mu        sync.RWMutex
	enabled   bool
	rules     []*util.IPRule
	ruleTexts []string
	matched   atomic.Int64
}

func NewLowPriorityMatcher(g *Gateway) *LowPriorityMatcher {
	return &LowPriorityMatcher{g: g}
}

func (m *LowPriorityMatcher) Configure(cfg config.LowPriorityIpsConfig) {
	rules := make([]*util.IPRule, 0, len(cfg.Rules))
	texts := make([]string, 0, len(cfg.Rules))
	for _, raw := range cfg.Rules {
		parsed, err := util.ParseIPRule(raw)
		if err != nil {
			continue
		}
		rules = append(rules, parsed)
		texts = append(texts, parsed.Raw)
	}
	m.mu.Lock()
	m.enabled = cfg.Enabled
	m.rules = rules
	m.ruleTexts = texts
	m.mu.Unlock()
}

func (m *LowPriorityMatcher) Match(ip string) bool {
	if m == nil || ip == "" {
		return false
	}
	m.mu.RLock()
	enabled := m.enabled
	rules := m.rules
	m.mu.RUnlock()
	if !enabled || len(rules) == 0 {
		return false
	}
	for _, r := range rules {
		if r.Match(ip) {
			m.matched.Add(1)
			return true
		}
	}
	return false
}

func (m *LowPriorityMatcher) Snapshot() map[string]any {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	enabled := m.enabled
	rules := append([]string(nil), m.ruleTexts...)
	m.mu.RUnlock()
	return map[string]any{
		"enabled": enabled, "rules": rules, "ruleCount": len(rules), "matched": m.matched.Load(),
	}
}
