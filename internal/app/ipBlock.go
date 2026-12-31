package app

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

// IPBlocker IP 段屏蔽：命中规则时静默断开连接，不返回任何 HTTP 状态码/响应体/报错。
type IPBlocker struct {
	g          *Gateway
	mu         sync.RWMutex
	enabled    bool
	rules      []*util.IPRule
	ruleTexts  []string
	blocked    atomic.Int64
	recentLogs map[string]int64
}

func NewIPBlocker(g *Gateway) *IPBlocker {
	return &IPBlocker{g: g, recentLogs: map[string]int64{}}
}

func (b *IPBlocker) Configure(cfg config.IPBlockConfig) {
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
	b.mu.Lock()
	b.enabled = cfg.Enabled
	b.rules = rules
	b.ruleTexts = texts
	b.mu.Unlock()
}

func (b *IPBlocker) match(ip string, rules []*util.IPRule) bool {
	if ip == "" || len(rules) == 0 {
		return false
	}
	for _, r := range rules {
		if r.Match(ip) {
			return true
		}
	}
	return false
}

// Blocked 同时检查 TCP 对端 IP 与 X-Forwarded-For/X-Real-IP 客户端 IP，避免直连伪造 XFF 绕过。
func (b *IPBlocker) Blocked(peerIP, clientIP string) bool {
	b.mu.RLock()
	enabled := b.enabled
	rules := b.rules
	b.mu.RUnlock()
	if !enabled || len(rules) == 0 {
		return false
	}
	if b.match(peerIP, rules) {
		return true
	}
	if clientIP != "" && clientIP != peerIP && b.match(clientIP, rules) {
		return true
	}
	return false
}

func (b *IPBlocker) Record(ip string) {
	b.blocked.Add(1)
	now := time.Now().UnixMilli()
	b.mu.Lock()
	last := b.recentLogs[ip]
	shouldLog := now-last >= 60000
	if shouldLog {
		if len(b.recentLogs) > 1000 {
			for key, ts := range b.recentLogs {
				if now-ts > 5*60000 {
					delete(b.recentLogs, key)
				}
			}
			if len(b.recentLogs) > 1000 {
				b.recentLogs = map[string]int64{}
			}
		}
		b.recentLogs[ip] = now
	}
	b.mu.Unlock()
	if shouldLog && b.g != nil && b.g.Logger != nil {
		label := ip
		if label == "" {
			label = "未知 IP"
		}
		var extra map[string]any
		if ip != "" {
			extra = map[string]any{"ip": ip}
		}
		b.g.Logger.Proxy("warn", fmt.Sprintf("[IP屏蔽] 已静默断开来自 %s 的请求（不返回任何 HTTP 响应）", label), extra)
	}
}

func (b *IPBlocker) Snapshot() map[string]any {
	b.mu.RLock()
	enabled := b.enabled
	rules := append([]string(nil), b.ruleTexts...)
	b.mu.RUnlock()
	return map[string]any{
		"enabled": enabled, "rules": rules, "ruleCount": len(rules), "blocked": b.blocked.Load(),
	}
}
