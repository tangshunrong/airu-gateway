package app

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func normalizeVipToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	parts := strings.Fields(s)
	if len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
		s = strings.TrimSpace(parts[1])
	}
	return s
}

func hashVipToken(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// VipMatcher VIP 优先放行匹配器：config.vip.tokens 精确匹配（Authorization 自动去 Bearer 前缀，
// 支持 rateLimit.keyHeaders 中配置的所有请求头）；内存只保存 token 的 SHA-256。
type VipMatcher struct {
	g               *Gateway
	mu              sync.RWMutex
	enabled         bool
	hashes          map[string]bool
	headers         []string
	tokenCount      int
	bypassRateLimit bool
	bypassTokenCaps bool
	poolPriority    bool
	poolReserve     int
	matched         atomic.Int64
}

func NewVipMatcher(g *Gateway) *VipMatcher {
	return &VipMatcher{g: g, hashes: map[string]bool{}, headers: []string{"authorization", "x-api-key", "x-user-id"}}
}

func (v *VipMatcher) Configure(cfg *config.Config) {
	if v == nil || cfg == nil {
		return
	}
	hashes := map[string]bool{}
	for _, raw := range cfg.VIP.Tokens {
		norm := normalizeVipToken(raw)
		if norm != "" {
			hashes[hashVipToken(norm)] = true
		}
	}
	headers := append([]string(nil), cfg.RateLimit.KeyHeaders...)
	if len(headers) == 0 {
		headers = []string{"authorization", "x-api-key", "x-user-id"}
	}
	reserve := int(cfg.VIP.PoolReserve)
	if reserve < 0 {
		reserve = 0
	}
	v.mu.Lock()
	v.hashes = hashes
	v.tokenCount = len(hashes)
	v.enabled = cfg.VIP.Enabled && len(hashes) > 0
	v.headers = headers
	v.bypassRateLimit = cfg.VIP.BypassRateLimit
	v.bypassTokenCaps = cfg.VIP.BypassTokenCaps
	v.poolPriority = cfg.VIP.PoolPriority
	v.poolReserve = reserve
	v.mu.Unlock()
}

func (v *VipMatcher) Match(h http.Header) bool {
	if v == nil || h == nil {
		return false
	}
	v.mu.RLock()
	enabled := v.enabled
	hashes := v.hashes
	headers := v.headers
	v.mu.RUnlock()
	if !enabled {
		return false
	}
	for _, name := range headers {
		norm := normalizeRateHeaderValue(name, getHeaderCaseInsensitive(h, name))
		if norm != "" && hashes[hashVipToken(norm)] {
			v.matched.Add(1)
			return true
		}
	}
	return false
}

func (v *VipMatcher) Snapshot() map[string]any {
	if v == nil {
		return nil
	}
	v.mu.RLock()
	enabled := v.enabled
	tokenCount := v.tokenCount
	bypassRate := v.bypassRateLimit
	bypassCaps := v.bypassTokenCaps
	poolPriority := v.poolPriority
	poolReserve := v.poolReserve
	v.mu.RUnlock()
	return map[string]any{
		"enabled": enabled, "tokenCount": tokenCount, "matched": v.matched.Load(),
		"bypassRateLimit": bypassRate, "bypassTokenCaps": bypassCaps,
		"poolPriority": poolPriority, "poolReserve": poolReserve,
	}
}
