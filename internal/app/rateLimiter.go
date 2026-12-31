package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var rateRejectScopes = []string{
	"rpmKey", "rpmGlobal", "tpmKey", "tpmGlobal", "concurrencyKey", "concurrencyGlobal", "promptTokens", "outputTokens",
	"dailyRequestsKey", "dailyRequestsGlobal", "dailyTokensKey", "dailyTokensGlobal",
	"monthlyRequestsKey", "monthlyRequestsGlobal", "monthlyTokensKey", "monthlyTokensGlobal",
}

func emptyRateScopes() map[string]int64 {
	out := make(map[string]int64, len(rateRejectScopes))
	for _, s := range rateRejectScopes {
		out[s] = 0
	}
	return out
}

type RateLimitError struct {
	Status     int
	Type       string
	Code       string
	Scope      string
	Message    string
	RetryAfter int
	KeyID      string
	Limit      int64
	HasLimit   bool
	Remaining  int64
	ResetAt    int64
	HasReset   bool
}

func (e *RateLimitError) Error() string { return e.Message }

type rateWindow struct {
	windowStart int64
	requests    int64
	tokens      int64
}

type quotaCounter struct {
	Requests int64 `json:"requests"`
	Tokens   int64 `json:"tokens"`
}

type rateKeyState struct {
	windowStart   int64
	requests      int64
	tokens        int64
	active        int64
	lastSeenAt    int64
	dayRequests   int64
	dayTokens     int64
	monthRequests int64
	monthTokens   int64
}

type rateLease struct {
	keyHash          string
	keyID            string
	windowMs         int64
	released         bool
	admittedAt       int64
	distributed      bool
	distActiveKey    bool
	distActiveGlobal bool
}

type rateTotals struct {
	allowed         int64
	rejected        int64
	vipBypassed     int64
	rejectedByScope map[string]int64
}

type rateLimitCfg struct {
	Enabled               bool
	KeyHeaders            []string
	KeyFallbackToIP       bool
	WindowMs              int64
	RpmPerKey             int64
	RpmGlobal             int64
	TpmPerKey             int64
	TpmGlobal             int64
	ConcurrencyPerKey     int64
	ConcurrencyGlobal     int64
	MaxPromptTokens       int64
	MaxOutputTokens       int64
	DailyRequestsPerKey   int64
	DailyRequestsGlobal   int64
	DailyTokensPerKey     int64
	DailyTokensGlobal     int64
	MonthlyRequestsPerKey int64
	MonthlyRequestsGlobal int64
	MonthlyTokensPerKey   int64
	MonthlyTokensGlobal   int64
	VipEnabled            bool
	VipBypassRate         bool
	VipBypassCaps         bool
}

type quotaPeriod struct {
	dayKey   string
	monthKey string
	dayEnd   int64
	monthEnd int64
}

func currentQuotaPeriod(now int64) quotaPeriod {
	t := time.UnixMilli(now).In(time.Local)
	y, m, d := t.Date()
	dayEnd := time.Date(y, m, d+1, 0, 0, 0, 0, time.Local).UnixMilli()
	monthEnd := time.Date(y, m+1, 1, 0, 0, 0, 0, time.Local).UnixMilli()
	return quotaPeriod{
		dayKey:   fmt.Sprintf("%04d-%02d-%02d", y, int(m), d),
		monthKey: fmt.Sprintf("%04d-%02d", y, int(m)),
		dayEnd:   dayEnd, monthEnd: monthEnd,
	}
}

type quotaKeyFile struct {
	DayRequests   int64 `json:"dayRequests"`
	DayTokens     int64 `json:"dayTokens"`
	MonthRequests int64 `json:"monthRequests"`
	MonthTokens   int64 `json:"monthTokens"`
	LastSeenAt    int64 `json:"lastSeenAt"`
}

type quotaStateFile struct {
	Version     int                     `json:"version"`
	SavedAt     int64                   `json:"savedAt"`
	DayKey      string                  `json:"dayKey"`
	MonthKey    string                  `json:"monthKey"`
	DayGlobal   quotaCounter            `json:"dayGlobal"`
	MonthGlobal quotaCounter            `json:"monthGlobal"`
	Keys        map[string]quotaKeyFile `json:"keys"`
}

type RateLimiter struct {
	g             *Gateway
	mu            sync.Mutex
	keys          map[string]*rateKeyState
	global        rateWindow
	active        int64
	totals        rateTotals
	lastCleanupAt int64
	dayKey        string
	monthKey      string
	dayGlobal     quotaCounter
	monthGlobal   quotaCounter
	statePath     string
	dirty         bool
	saveTimer     *time.Timer
}

func NewRateLimiter(g *Gateway) *RateLimiter {
	return &RateLimiter{
		g: g, keys: map[string]*rateKeyState{},
		totals: rateTotals{rejectedByScope: emptyRateScopes()},
	}
}

func (rl *RateLimiter) cfg() (bool, rateLimitCfg) {
	var cfg rateLimitCfg
	c := rl.g.Config()
	if c == nil {
		return false, cfg
	}
	r := c.RateLimit
	clamp := func(v float64, min, max int64) int64 {
		if math.IsNaN(v) {
			return min
		}
		n := int64(math.Trunc(v))
		if n < min {
			return min
		}
		if n > max {
			return max
		}
		return n
	}
	cfg.Enabled = r.Enabled
	cfg.KeyHeaders = r.KeyHeaders
	cfg.KeyFallbackToIP = r.KeyFallbackToIP
	cfg.WindowMs = clamp(r.WindowMs, 1000, 3600000)
	if cfg.WindowMs == 0 {
		cfg.WindowMs = 60000
	}
	cfg.RpmPerKey = clamp(r.RpmPerKey, 0, 100000000)
	cfg.RpmGlobal = clamp(r.RpmGlobal, 0, 100000000)
	cfg.TpmPerKey = clamp(r.TpmPerKey, 0, 1000000000000)
	cfg.TpmGlobal = clamp(r.TpmGlobal, 0, 1000000000000)
	cfg.ConcurrencyPerKey = clamp(r.ConcurrencyPerKey, 0, 100000)
	cfg.ConcurrencyGlobal = clamp(r.ConcurrencyGlobal, 0, 1000000)
	cfg.MaxPromptTokens = clamp(r.MaxPromptTokens, 0, 100000000)
	cfg.MaxOutputTokens = clamp(r.MaxOutputTokens, 0, 100000000)
	cfg.DailyRequestsPerKey = clamp(r.DailyRequestsPerKey, 0, 1000000000)
	cfg.DailyRequestsGlobal = clamp(r.DailyRequestsGlobal, 0, 10000000000)
	cfg.DailyTokensPerKey = clamp(r.DailyTokensPerKey, 0, 1000000000000)
	cfg.DailyTokensGlobal = clamp(r.DailyTokensGlobal, 0, 10000000000000)
	cfg.MonthlyRequestsPerKey = clamp(r.MonthlyRequestsPerKey, 0, 30000000000)
	cfg.MonthlyRequestsGlobal = clamp(r.MonthlyRequestsGlobal, 0, 300000000000)
	cfg.MonthlyTokensPerKey = clamp(r.MonthlyTokensPerKey, 0, 100000000000000)
	cfg.MonthlyTokensGlobal = clamp(r.MonthlyTokensGlobal, 0, 1000000000000000)
	cfg.VipEnabled = c.VIP.Enabled
	cfg.VipBypassRate = c.VIP.BypassRateLimit
	cfg.VipBypassCaps = c.VIP.BypassTokenCaps
	return true, cfg
}

func rateWindowStart(now, windowMs int64) int64 {
	return (now / windowMs) * windowMs
}

func normalizeRateHeaderValue(name string, raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if strings.EqualFold(name, "authorization") {
		parts := strings.Fields(v)
		if len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
			v = strings.TrimSpace(parts[1])
		}
	}
	return v
}

func getHeaderCaseInsensitive(h http.Header, name string) string {
	if v := h.Get(name); v != "" {
		return v
	}
	for k, vals := range h {
		if strings.EqualFold(k, name) && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

func (rl *RateLimiter) extractKey(h http.Header, ip string, cfgKeyHeaders []string, fallbackToIP bool) (string, string) {
	for _, name := range cfgKeyHeaders {
		norm := normalizeRateHeaderValue(name, getHeaderCaseInsensitive(h, name))
		if norm != "" {
			return norm, strings.ToLower(name)
		}
	}
	if fallbackToIP {
		if ip == "" {
			ip = "unknown"
		}
		return "ip:" + ip, "ip"
	}
	return "anonymous", "anonymous"
}

func (rl *RateLimiter) rejectLocked(e *RateLimitError) *RateLimitError {
	rl.totals.rejected++
	if e.Scope != "" {
		if _, ok := rl.totals.rejectedByScope[e.Scope]; ok {
			rl.totals.rejectedByScope[e.Scope]++
		}
	}
	return e
}

func (rl *RateLimiter) rollPeriodLocked(now int64) quotaPeriod {
	p := currentQuotaPeriod(now)
	changed := false
	if rl.dayKey != p.dayKey {
		rl.dayKey = p.dayKey
		rl.dayGlobal = quotaCounter{}
		for _, st := range rl.keys {
			st.dayRequests = 0
			st.dayTokens = 0
		}
		changed = true
	}
	if rl.monthKey != p.monthKey {
		rl.monthKey = p.monthKey
		rl.monthGlobal = quotaCounter{}
		for _, st := range rl.keys {
			st.monthRequests = 0
			st.monthTokens = 0
		}
		changed = true
	}
	if changed {
		rl.markDirtyLocked()
	}
	return p
}

func (rl *RateLimiter) markDirtyLocked() {
	if rl.statePath == "" {
		return
	}
	rl.dirty = true
	if rl.saveTimer != nil {
		return
	}
	rl.saveTimer = time.AfterFunc(time.Second, func() {
		rl.mu.Lock()
		rl.saveTimer = nil
		if rl.dirty {
			rl.saveLocked()
		}
		rl.mu.Unlock()
	})
}

// Load 启动时加载上次保存的每日/每月额度使用量（避免重启绕过限额）。
func (rl *RateLimiter) Load() {
	if rl == nil || rl.g == nil || rl.g.DataDir == "" {
		return
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.statePath = filepath.Join(rl.g.DataDir, "quota-state.json")
	data, err := os.ReadFile(rl.statePath)
	if err == nil {
		var f quotaStateFile
		if json.Unmarshal(data, &f) == nil {
			rl.dayKey = f.DayKey
			rl.monthKey = f.MonthKey
			if f.DayGlobal.Requests >= 0 && f.DayGlobal.Tokens >= 0 {
				rl.dayGlobal = f.DayGlobal
			}
			if f.MonthGlobal.Requests >= 0 && f.MonthGlobal.Tokens >= 0 {
				rl.monthGlobal = f.MonthGlobal
			}
			for hash, kf := range f.Keys {
				if len(hash) < 8 || len(hash) > 64 || !isHexString(hash) {
					continue
				}
				st := rl.keys[hash]
				if st == nil {
					st = &rateKeyState{lastSeenAt: kf.LastSeenAt}
				}
				if kf.DayRequests > 0 {
					st.dayRequests = kf.DayRequests
				}
				if kf.DayTokens > 0 {
					st.dayTokens = kf.DayTokens
				}
				if kf.MonthRequests > 0 {
					st.monthRequests = kf.MonthRequests
				}
				if kf.MonthTokens > 0 {
					st.monthTokens = kf.MonthTokens
				}
				if kf.LastSeenAt > st.lastSeenAt {
					st.lastSeenAt = kf.LastSeenAt
				}
				rl.keys[hash] = st
			}
		}
	}
	rl.rollPeriodLocked(time.Now().UnixMilli())
}

func (rl *RateLimiter) saveLocked() {
	if rl.statePath == "" {
		return
	}
	keys := map[string]quotaKeyFile{}
	for hash, st := range rl.keys {
		if st.dayRequests == 0 && st.dayTokens == 0 && st.monthRequests == 0 && st.monthTokens == 0 {
			continue
		}
		keys[hash] = quotaKeyFile{
			DayRequests: st.dayRequests, DayTokens: st.dayTokens,
			MonthRequests: st.monthRequests, MonthTokens: st.monthTokens,
			LastSeenAt: st.lastSeenAt,
		}
	}
	f := quotaStateFile{
		Version: 1, SavedAt: time.Now().UnixMilli(), DayKey: rl.dayKey, MonthKey: rl.monthKey,
		DayGlobal: rl.dayGlobal, MonthGlobal: rl.monthGlobal, Keys: keys,
	}
	data, err := json.Marshal(f)
	if err != nil {
		return
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(rl.statePath), 0o755); err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.tmp-%d-%d", rl.statePath, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, rl.statePath); err != nil {
		_ = os.Remove(rl.statePath)
		if err2 := os.Rename(tmp, rl.statePath); err2 != nil {
			_ = os.Remove(tmp)
			return
		}
	}
	rl.dirty = false
}

// Flush 停止时落盘未保存的每日/每月额度使用量。
func (rl *RateLimiter) Flush() {
	if rl == nil {
		return
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.saveTimer != nil {
		rl.saveTimer.Stop()
		rl.saveTimer = nil
	}
	if rl.dirty {
		rl.saveLocked()
	}
}

func isHexString(s string) bool {
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func (rl *RateLimiter) cleanupLocked(now, windowMs int64) {
	if now-rl.lastCleanupAt < 30000 && len(rl.keys) <= 100000 {
		return
	}
	rl.lastCleanupAt = now
	ws := rateWindowStart(now, windowMs)
	for hash, st := range rl.keys {
		hasQuota := st.dayRequests != 0 || st.dayTokens != 0 || st.monthRequests != 0 || st.monthTokens != 0
		if !hasQuota && st.active <= 0 && st.windowStart < ws && now-st.lastSeenAt > 10*60000 {
			delete(rl.keys, hash)
		}
	}
	if len(rl.keys) > 100000 {
		type cand struct {
			hash string
			seen int64
		}
		list := []cand{}
		for hash, st := range rl.keys {
			if st.active <= 0 {
				list = append(list, cand{hash, st.lastSeenAt})
			}
		}
		sort.Slice(list, func(i, j int) bool { return list[i].seen < list[j].seen })
		remove := len(rl.keys) - 100000
		for _, c := range list {
			if remove <= 0 {
				break
			}
			delete(rl.keys, c.hash)
			remove--
		}
	}
}

func (rl *RateLimiter) rollRateWindow(w *rateWindow, ws int64) {
	if w.windowStart != ws {
		w.windowStart = ws
		w.requests = 0
		w.tokens = 0
	}
}

// Admit 尝试放行一次模型请求；成功后返回的 lease 必须在请求结束时 Release。
func (rl *RateLimiter) Admit(h http.Header, ip string, info AnalyzeResult, now int64) (*rateLease, *RateLimitError) {
	return rl.AdmitWithVip(h, ip, info, now, false)
}

// AdmitWithVip 与 Admit 相同，但支持 VIP 优先放行（按 config.vip 开关跳过限流/限额）。
func (rl *RateLimiter) AdmitWithVip(h http.Header, ip string, info AnalyzeResult, now int64, vip bool) (*rateLease, *RateLimitError) {
	return rl.AdmitWithVipAndOverride(h, ip, info, now, vip, nil)
}

// AdmitWithVipAndOverride is AdmitWithVip with optional per-API-key limit overrides.
// Nil override fields inherit rateLimit.*PerKey; 0 means unlimited for that key.
func (rl *RateLimiter) AdmitWithVipAndOverride(h http.Header, ip string, info AnalyzeResult, now int64, vip bool, override *APIKeyRateLimit) (*rateLease, *RateLimitError) {
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	ok, cfg := rl.cfg()
	if !ok {
		return nil, nil
	}
	if override != nil {
		apply := func(p *float64, cur int64) int64 {
			if p == nil {
				return cur
			}
			v := math.Trunc(*p)
			if math.IsNaN(v) || v < 0 {
				return 0
			}
			if v > 1e15 {
				v = 1e15
			}
			return int64(v)
		}
		if override.Rpm != nil || override.Tpm != nil || override.Concurrency != nil || override.DailyRequests != nil || override.DailyTokens != nil || override.MonthlyRequests != nil || override.MonthlyTokens != nil {
			cfg.Enabled = true
		}
		cfg.RpmPerKey = apply(override.Rpm, cfg.RpmPerKey)
		cfg.TpmPerKey = apply(override.Tpm, cfg.TpmPerKey)
		cfg.ConcurrencyPerKey = apply(override.Concurrency, cfg.ConcurrencyPerKey)
		cfg.DailyRequestsPerKey = apply(override.DailyRequests, cfg.DailyRequestsPerKey)
		cfg.DailyTokensPerKey = apply(override.DailyTokens, cfg.DailyTokensPerKey)
		cfg.MonthlyRequestsPerKey = apply(override.MonthlyRequests, cfg.MonthlyRequestsPerKey)
		cfg.MonthlyTokensPerKey = apply(override.MonthlyTokens, cfg.MonthlyTokensPerKey)
	}
	if !cfg.Enabled {
		return nil, nil
	}
	vipExempt := vip && cfg.VipEnabled
	skipTokenCaps := vipExempt && cfg.VipBypassCaps
	windowMs := cfg.WindowMs
	ws := rateWindowStart(now, windowMs)
	retryAfter := int(math.Ceil(float64(ws+windowMs-now) / 1000))
	if retryAfter < 1 {
		retryAfter = 1
	}
	promptTokens := int64(info.PromptTokens)
	if promptTokens < 0 {
		promptTokens = 0
	}
	raw, _ := rl.extractKey(h, ip, cfg.KeyHeaders, cfg.KeyFallbackToIP)
	sum := sha256.Sum256([]byte(raw))
	keyHash := hex.EncodeToString(sum[:])
	keyID := keyHash[:8]
	resetAt := (ws + windowMs) / 1000
	if (ws+windowMs)%1000 != 0 {
		resetAt++
	}

	if ds := rl.g.Distributed(); ds != nil {
		if !skipTokenCaps && cfg.MaxPromptTokens > 0 && promptTokens > cfg.MaxPromptTokens {
			rl.noteRejected()
			return nil, &RateLimitError{
				Status: 400, Type: "invalid_request_error", Code: "prompt_tokens_exceeded", Scope: "promptTokens", KeyID: keyID,
				Message: fmt.Sprintf("输入 Token 估算 %d 超过单请求上限 %d", promptTokens, cfg.MaxPromptTokens),
			}
		}
		if !skipTokenCaps && cfg.MaxOutputTokens > 0 && info.MaxTokens != nil && *info.MaxTokens > float64(cfg.MaxOutputTokens) {
			rl.noteRejected()
			return nil, &RateLimitError{
				Status: 400, Type: "invalid_request_error", Code: "max_output_tokens_exceeded", Scope: "outputTokens", KeyID: keyID,
				Message: fmt.Sprintf("请求声明的 max_tokens=%d 超过单请求输出上限 %d", int(*info.MaxTokens), cfg.MaxOutputTokens),
			}
		}
		if vipExempt && cfg.VipBypassRate {
			rl.mu.Lock()
			rl.totals.vipBypassed++
			rl.mu.Unlock()
			return nil, nil
		}
		cfg.MaxPromptTokens = 0
		cfg.MaxOutputTokens = 0
		lease, rerr, _ := rl.admitDistributed(ds, cfg, keyHash, keyID, promptTokens, now, windowMs, ws, retryAfter, info)
		return lease, rerr
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()
	if cfg.MaxPromptTokens > 0 && !skipTokenCaps && promptTokens > cfg.MaxPromptTokens {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 400, Type: "invalid_request_error", Code: "prompt_tokens_exceeded", Scope: "promptTokens", KeyID: keyID,
			Message: fmt.Sprintf("输入 Token 估算 %d 超过单请求上限 %d", promptTokens, cfg.MaxPromptTokens),
		})
	}
	if cfg.MaxOutputTokens > 0 && !skipTokenCaps && info.MaxTokens != nil && *info.MaxTokens > float64(cfg.MaxOutputTokens) {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 400, Type: "invalid_request_error", Code: "max_output_tokens_exceeded", Scope: "outputTokens", KeyID: keyID,
			Message: fmt.Sprintf("请求声明的 max_tokens=%d 超过单请求输出上限 %d", int(*info.MaxTokens), cfg.MaxOutputTokens),
		})
	}

	// VIP 优先放行：默认跳过全部 RPM/TPM/并发/日/月限额，不占用普通用户额度
	if vipExempt && cfg.VipBypassRate {
		rl.totals.vipBypassed++
		return nil, nil
	}
	st := rl.keys[keyHash]
	if st == nil {
		st = &rateKeyState{windowStart: ws, lastSeenAt: now}
	} else {
		if st.windowStart != ws {
			st.windowStart = ws
			st.requests = 0
			st.tokens = 0
		}
		st.lastSeenAt = now
	}
	rl.rollRateWindow(&rl.global, ws)
	period := rl.rollPeriodLocked(now)
	dayRetryAfter := int(math.Ceil(float64(period.dayEnd-now) / 1000))
	if dayRetryAfter < 1 {
		dayRetryAfter = 1
	}
	monthRetryAfter := int(math.Ceil(float64(period.monthEnd-now) / 1000))
	if monthRetryAfter < 1 {
		monthRetryAfter = 1
	}
	dayResetSec := ceilDivInt64(period.dayEnd, 1000)
	monthResetSec := ceilDivInt64(period.monthEnd, 1000)

	if cfg.ConcurrencyPerKey > 0 && st.active >= cfg.ConcurrencyPerKey {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "rate_limit_concurrency_exceeded", Scope: "concurrencyKey", KeyID: keyID,
			RetryAfter: 1, Message: fmt.Sprintf("用户并发超限：每个 key 最多 %d 个在途请求（当前 %d）", cfg.ConcurrencyPerKey, st.active),
			Limit: cfg.ConcurrencyPerKey, HasLimit: true, ResetAt: now/1000 + 1, HasReset: true,
		})
	}
	if cfg.ConcurrencyGlobal > 0 && rl.active >= cfg.ConcurrencyGlobal {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "rate_limit_global_concurrency_exceeded", Scope: "concurrencyGlobal", KeyID: keyID,
			RetryAfter: 1, Message: fmt.Sprintf("网关总并发超限：最多 %d 个在途请求（当前 %d）", cfg.ConcurrencyGlobal, rl.active),
			Limit: cfg.ConcurrencyGlobal, HasLimit: true, ResetAt: now/1000 + 1, HasReset: true,
		})
	}
	if cfg.RpmPerKey > 0 && st.requests+1 > cfg.RpmPerKey {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "rate_limit_rpm_exceeded", Scope: "rpmKey", KeyID: keyID,
			RetryAfter: retryAfter, Limit: cfg.RpmPerKey, HasLimit: true, ResetAt: resetAt, HasReset: true,
			Message: fmt.Sprintf("请求频率超限：每个 key 每 %d 秒最多 %d 次请求（当前窗口已用 %d 次）", windowMs/1000, cfg.RpmPerKey, st.requests),
		})
	}
	if cfg.RpmGlobal > 0 && rl.global.requests+1 > cfg.RpmGlobal {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "rate_limit_global_rpm_exceeded", Scope: "rpmGlobal", KeyID: keyID,
			RetryAfter: retryAfter, Limit: cfg.RpmGlobal, HasLimit: true, ResetAt: resetAt, HasReset: true,
			Message: fmt.Sprintf("网关总请求频率超限：每 %d 秒最多 %d 次请求（当前窗口已用 %d 次）", windowMs/1000, cfg.RpmGlobal, rl.global.requests),
		})
	}
	if cfg.TpmPerKey > 0 && st.tokens+promptTokens > cfg.TpmPerKey {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "rate_limit_tpm_exceeded", Scope: "tpmKey", KeyID: keyID,
			RetryAfter: retryAfter, Limit: cfg.TpmPerKey, HasLimit: true, ResetAt: resetAt, HasReset: true,
			Message: fmt.Sprintf("Token 频率超限：每个 key 每 %d 秒最多 %d Token（当前窗口已用 %d，本次输入估算 %d）", windowMs/1000, cfg.TpmPerKey, st.tokens, promptTokens),
		})
	}
	if cfg.TpmGlobal > 0 && rl.global.tokens+promptTokens > cfg.TpmGlobal {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "rate_limit_global_tpm_exceeded", Scope: "tpmGlobal", KeyID: keyID,
			RetryAfter: retryAfter, Limit: cfg.TpmGlobal, HasLimit: true, ResetAt: resetAt, HasReset: true,
			Message: fmt.Sprintf("网关总 Token 频率超限：每 %d 秒最多 %d Token（当前窗口已用 %d，本次输入估算 %d）", windowMs/1000, cfg.TpmGlobal, rl.global.tokens, promptTokens),
		})
	}
	if cfg.DailyRequestsPerKey > 0 && st.dayRequests+1 > cfg.DailyRequestsPerKey {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "daily_request_quota_exceeded", Scope: "dailyRequestsKey", KeyID: keyID,
			RetryAfter: dayRetryAfter, Limit: cfg.DailyRequestsPerKey, HasLimit: true, ResetAt: dayResetSec, HasReset: true,
			Message: fmt.Sprintf("每日请求限额超限：每个 key 每天最多 %d 次请求（今日已用 %d 次，%s）", cfg.DailyRequestsPerKey, st.dayRequests, period.dayKey),
		})
	}
	if cfg.DailyRequestsGlobal > 0 && rl.dayGlobal.Requests+1 > cfg.DailyRequestsGlobal {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "daily_global_request_quota_exceeded", Scope: "dailyRequestsGlobal", KeyID: keyID,
			RetryAfter: dayRetryAfter, Limit: cfg.DailyRequestsGlobal, HasLimit: true, ResetAt: dayResetSec, HasReset: true,
			Message: fmt.Sprintf("网关每日请求限额超限：每天最多 %d 次请求（今日已用 %d 次，%s）", cfg.DailyRequestsGlobal, rl.dayGlobal.Requests, period.dayKey),
		})
	}
	if cfg.DailyTokensPerKey > 0 && st.dayTokens+promptTokens > cfg.DailyTokensPerKey {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "daily_token_quota_exceeded", Scope: "dailyTokensKey", KeyID: keyID,
			RetryAfter: dayRetryAfter, Limit: cfg.DailyTokensPerKey, HasLimit: true, ResetAt: dayResetSec, HasReset: true,
			Message: fmt.Sprintf("每日 Token 限额超限：每个 key 每天最多 %d Token（今日已用 %d，本次输入估算 %d，%s）", cfg.DailyTokensPerKey, st.dayTokens, promptTokens, period.dayKey),
		})
	}
	if cfg.DailyTokensGlobal > 0 && rl.dayGlobal.Tokens+promptTokens > cfg.DailyTokensGlobal {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "daily_global_token_quota_exceeded", Scope: "dailyTokensGlobal", KeyID: keyID,
			RetryAfter: dayRetryAfter, Limit: cfg.DailyTokensGlobal, HasLimit: true, ResetAt: dayResetSec, HasReset: true,
			Message: fmt.Sprintf("网关每日 Token 限额超限：每天最多 %d Token（今日已用 %d，本次输入估算 %d，%s）", cfg.DailyTokensGlobal, rl.dayGlobal.Tokens, promptTokens, period.dayKey),
		})
	}
	if cfg.MonthlyRequestsPerKey > 0 && st.monthRequests+1 > cfg.MonthlyRequestsPerKey {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "monthly_request_quota_exceeded", Scope: "monthlyRequestsKey", KeyID: keyID,
			RetryAfter: monthRetryAfter, Limit: cfg.MonthlyRequestsPerKey, HasLimit: true, ResetAt: monthResetSec, HasReset: true,
			Message: fmt.Sprintf("每月请求限额超限：每个 key 每月最多 %d 次请求（本月已用 %d 次，%s）", cfg.MonthlyRequestsPerKey, st.monthRequests, period.monthKey),
		})
	}
	if cfg.MonthlyRequestsGlobal > 0 && rl.monthGlobal.Requests+1 > cfg.MonthlyRequestsGlobal {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "monthly_global_request_quota_exceeded", Scope: "monthlyRequestsGlobal", KeyID: keyID,
			RetryAfter: monthRetryAfter, Limit: cfg.MonthlyRequestsGlobal, HasLimit: true, ResetAt: monthResetSec, HasReset: true,
			Message: fmt.Sprintf("网关每月请求限额超限：每月最多 %d 次请求（本月已用 %d 次，%s）", cfg.MonthlyRequestsGlobal, rl.monthGlobal.Requests, period.monthKey),
		})
	}
	if cfg.MonthlyTokensPerKey > 0 && st.monthTokens+promptTokens > cfg.MonthlyTokensPerKey {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "monthly_token_quota_exceeded", Scope: "monthlyTokensKey", KeyID: keyID,
			RetryAfter: monthRetryAfter, Limit: cfg.MonthlyTokensPerKey, HasLimit: true, ResetAt: monthResetSec, HasReset: true,
			Message: fmt.Sprintf("每月 Token 限额超限：每个 key 每月最多 %d Token（本月已用 %d，本次输入估算 %d，%s）", cfg.MonthlyTokensPerKey, st.monthTokens, promptTokens, period.monthKey),
		})
	}
	if cfg.MonthlyTokensGlobal > 0 && rl.monthGlobal.Tokens+promptTokens > cfg.MonthlyTokensGlobal {
		return nil, rl.rejectLocked(&RateLimitError{
			Status: 429, Type: "rate_limit_error", Code: "monthly_global_token_quota_exceeded", Scope: "monthlyTokensGlobal", KeyID: keyID,
			RetryAfter: monthRetryAfter, Limit: cfg.MonthlyTokensGlobal, HasLimit: true, ResetAt: monthResetSec, HasReset: true,
			Message: fmt.Sprintf("网关每月 Token 限额超限：每月最多 %d Token（本月已用 %d，本次输入估算 %d，%s）", cfg.MonthlyTokensGlobal, rl.monthGlobal.Tokens, promptTokens, period.monthKey),
		})
	}

	rl.cleanupLocked(now, windowMs)
	st.active++
	st.requests++
	st.tokens += promptTokens
	st.dayRequests++
	st.dayTokens += promptTokens
	st.monthRequests++
	st.monthTokens += promptTokens
	rl.keys[keyHash] = st
	rl.active++
	rl.global.requests++
	rl.global.tokens += promptTokens
	rl.dayGlobal.Requests++
	rl.dayGlobal.Tokens += promptTokens
	rl.monthGlobal.Requests++
	rl.monthGlobal.Tokens += promptTokens
	rl.totals.allowed++
	rl.markDirtyLocked()
	return &rateLease{keyHash: keyHash, keyID: keyID, windowMs: windowMs, admittedAt: now}, nil
}

func ceilDivInt64(a, b int64) int64 {
	if a%b == 0 {
		return a / b
	}
	if a >= 0 {
		return a/b + 1
	}
	return a / b
}

func (rl *RateLimiter) Release(lease *rateLease, tokensOut int, now int64) {
	if lease == nil {
		return
	}
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	if lease.distributed {
		rl.releaseDistributed(rl.g.Distributed(), lease, tokensOut, now)
		return
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if lease.released {
		return
	}
	lease.released = true
	windowMs := lease.windowMs
	if windowMs <= 0 {
		windowMs = 60000
	}
	ws := rateWindowStart(now, windowMs)
	out := int64(tokensOut)
	if out < 0 {
		out = 0
	}
	rl.rollPeriodLocked(now)
	if st := rl.keys[lease.keyHash]; st != nil {
		if st.windowStart != ws {
			st.windowStart = ws
			st.requests = 0
			st.tokens = 0
		}
		if st.active > 0 {
			st.active--
		}
		st.tokens += out
		st.dayTokens += out
		st.monthTokens += out
		st.lastSeenAt = now
	}
	rl.rollRateWindow(&rl.global, ws)
	if rl.active > 0 {
		rl.active--
	}
	rl.global.tokens += out
	rl.dayGlobal.Tokens += out
	rl.monthGlobal.Tokens += out
	if out > 0 {
		rl.markDirtyLocked()
	}
}

func (rl *RateLimiter) Snapshot(now int64) map[string]any {
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	ok, cfg := rl.cfg()
	if !ok {
		cfg.Enabled = false
		cfg.WindowMs = 60000
	}
	windowMs := cfg.WindowMs
	if windowMs <= 0 {
		windowMs = 60000
	}
	ws := rateWindowStart(now, windowMs)
	rl.mu.Lock()
	defer rl.mu.Unlock()
	period := rl.rollPeriodLocked(now)
	totals := map[string]any{
		"allowed": rl.totals.allowed, "rejected": rl.totals.rejected,
		"vipBypassed":     rl.totals.vipBypassed,
		"rejectedByScope": cloneStringInt64Map(rl.totals.rejectedByScope),
	}
	limits := map[string]any{
		"rpmPerKey": cfg.RpmPerKey, "rpmGlobal": cfg.RpmGlobal,
		"tpmPerKey": cfg.TpmPerKey, "tpmGlobal": cfg.TpmGlobal,
		"concurrencyPerKey": cfg.ConcurrencyPerKey, "concurrencyGlobal": cfg.ConcurrencyGlobal,
		"maxPromptTokens": cfg.MaxPromptTokens, "maxOutputTokens": cfg.MaxOutputTokens,
		"dailyRequestsPerKey": cfg.DailyRequestsPerKey, "dailyRequestsGlobal": cfg.DailyRequestsGlobal,
		"dailyTokensPerKey": cfg.DailyTokensPerKey, "dailyTokensGlobal": cfg.DailyTokensGlobal,
		"monthlyRequestsPerKey": cfg.MonthlyRequestsPerKey, "monthlyRequestsGlobal": cfg.MonthlyRequestsGlobal,
		"monthlyTokensPerKey": cfg.MonthlyTokensPerKey, "monthlyTokensGlobal": cfg.MonthlyTokensGlobal,
	}
	quotas := map[string]any{
		"dayKey": rl.dayKey, "monthKey": rl.monthKey,
		"dayEnd": period.dayEnd, "monthEnd": period.monthEnd,
		"dayRequests": rl.dayGlobal.Requests, "dayTokens": rl.dayGlobal.Tokens,
		"monthRequests": rl.monthGlobal.Requests, "monthTokens": rl.monthGlobal.Tokens,
	}
	out := map[string]any{
		"enabled": cfg.Enabled, "windowMs": windowMs, "windowStart": ws,
		"limits": limits, "totals": totals, "quotas": quotas,
	}
	if !cfg.Enabled {
		out["activeKeys"] = int64(0)
		out["trackedKeys"] = int64(0)
		out["activeRequests"] = int64(0)
		out["windowRequests"] = int64(0)
		out["windowTokens"] = int64(0)
		return out
	}
	rl.rollRateWindow(&rl.global, ws)
	var activeKeys, activeKeyRequests int64
	for _, st := range rl.keys {
		if st.active > 0 {
			activeKeys++
			activeKeyRequests += st.active
		}
	}
	out["windowEnd"] = ws + windowMs
	out["activeKeys"] = activeKeys
	out["activeKeyRequests"] = activeKeyRequests
	out["trackedKeys"] = int64(len(rl.keys))
	out["activeRequests"] = rl.active
	out["windowRequests"] = rl.global.requests
	out["windowTokens"] = rl.global.tokens
	return out
}

func cloneStringInt64Map(src map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}
