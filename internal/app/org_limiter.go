package app

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

type orgLimitState struct {
	windowStart int64
	requests    int64
	tokens      int64
	active      int64
	dayKey      string
	monthKey    string
	dayReq      int64
	dayTok      int64
	monthReq    int64
	monthTok    int64
}

type orgRateLease struct {
	org          string
	windowMs     int64
	distributed  bool
	distActive   bool
	released     bool
	distOps      []distOrgOp
	distLeaseTTL int64
}

type distOrgOp struct {
	key   string
	delta int64
}

// OrgLimiter enforces per-organization aggregate rate/quota limits across all keys of the org.
type OrgLimiter struct {
	mu     sync.Mutex
	states map[string]*orgLimitState
}

func NewOrgLimiter() *OrgLimiter {
	return &OrgLimiter{states: map[string]*orgLimitState{}}
}

func findOrgConfig(cfg *config.Config, org string) *config.OrganizationConfig {
	if cfg == nil || org == "" {
		return nil
	}
	for i := range cfg.Organizations {
		if cfg.Organizations[i].Name == org {
			return &cfg.Organizations[i]
		}
	}
	return nil
}

func orgLimitsActive(rl config.OrgRateLimitConfig) bool {
	return rl.Rpm > 0 || rl.Tpm > 0 || rl.Concurrency > 0 || rl.DailyRequests > 0 || rl.DailyTokens > 0 || rl.MonthlyRequests > 0 || rl.MonthlyTokens > 0
}

func limitInt(v float64) int64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	if v > 1e15 {
		return 1e15
	}
	return int64(math.Trunc(v))
}

func orgLimitErr(code, scope, msg string, retryAfter int, limit int64, resetAt int64) *RateLimitError {
	return &RateLimitError{
		Status: 429, Type: "rate_limit_error", Code: code, Scope: scope, Message: msg,
		RetryAfter: retryAfter, Limit: limit, HasLimit: true, ResetAt: resetAt, HasReset: true,
	}
}

// admitOrgRate checks organization aggregate limits and returns a lease that must be released.
func (g *Gateway) admitOrgRate(org string, info AnalyzeResult, now int64, isVip bool) (*orgRateLease, *RateLimitError) {
	if g == nil || org == "" || g.orgLimiter == nil {
		return nil, nil
	}
	cfg := g.Config()
	if cfg == nil {
		return nil, nil
	}
	oc := findOrgConfig(cfg, org)
	if oc == nil || !orgLimitsActive(oc.RateLimit) {
		return nil, nil
	}
	if isVip && cfg.VIP.Enabled && cfg.VIP.BypassRateLimit {
		return nil, nil
	}
	rl := oc.RateLimit
	maxRPM, maxTPM, maxConc := limitInt(rl.Rpm), limitInt(rl.Tpm), limitInt(rl.Concurrency)
	maxDayReq, maxDayTok := limitInt(rl.DailyRequests), limitInt(rl.DailyTokens)
	maxMonthReq, maxMonthTok := limitInt(rl.MonthlyRequests), limitInt(rl.MonthlyTokens)
	prompt := int64(info.PromptTokens)
	if prompt < 0 {
		prompt = 0
	}
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	windowMs := int64(60000)
	ws := rateWindowStart(now, windowMs)
	retryAfter := int(math.Ceil(float64(ws+windowMs-now) / 1000))
	if retryAfter < 1 {
		retryAfter = 1
	}
	resetAt := (ws + windowMs) / 1000
	if (ws+windowMs)%1000 != 0 {
		resetAt++
	}
	period := currentQuotaPeriod(now)
	dayRetry := int(math.Ceil(float64(period.dayEnd-now) / 1000))
	if dayRetry < 1 {
		dayRetry = 1
	}
	monthRetry := int(math.Ceil(float64(period.monthEnd-now) / 1000))
	if monthRetry < 1 {
		monthRetry = 1
	}
	dayReset := ceilDivInt64(period.dayEnd, 1000)
	monthReset := ceilDivInt64(period.monthEnd, 1000)
	if ds := g.Distributed(); ds != nil {
		return g.admitOrgDistributed(ds, org, prompt, now, windowMs, ws, retryAfter, resetAt, dayRetry, dayReset, monthRetry, monthReset,
			maxRPM, maxTPM, maxConc, maxDayReq, maxDayTok, maxMonthReq, maxMonthTok)
	}
	l := g.orgLimiter
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.states[org]
	if st == nil {
		st = &orgLimitState{windowStart: ws, dayKey: period.dayKey, monthKey: period.monthKey}
		l.states[org] = st
	}
	if st.windowStart != ws {
		st.windowStart = ws
		st.requests = 0
		st.tokens = 0
	}
	if st.dayKey != period.dayKey {
		st.dayKey = period.dayKey
		st.dayReq = 0
		st.dayTok = 0
	}
	if st.monthKey != period.monthKey {
		st.monthKey = period.monthKey
		st.monthReq = 0
		st.monthTok = 0
	}
	if maxConc > 0 && st.active >= maxConc {
		return nil, orgLimitErr("org_concurrency_exceeded", "orgConcurrency", fmt.Sprintf("组织「%s」并发已达上限 %d", org, maxConc), 1, maxConc, now/1000+1)
	}
	if maxRPM > 0 && st.requests+1 > maxRPM {
		return nil, orgLimitErr("org_rpm_exceeded", "orgRpm", fmt.Sprintf("组织「%s」每分钟请求上限 %d 已用尽", org, maxRPM), retryAfter, maxRPM, resetAt)
	}
	if maxTPM > 0 && st.tokens+prompt > maxTPM {
		return nil, orgLimitErr("org_tpm_exceeded", "orgTpm", fmt.Sprintf("组织「%s」每分钟 Token 上限 %d 已用尽", org, maxTPM), retryAfter, maxTPM, resetAt)
	}
	if maxDayReq > 0 && st.dayReq+1 > maxDayReq {
		return nil, orgLimitErr("org_daily_request_quota_exceeded", "orgDailyRequests", fmt.Sprintf("组织「%s」每日请求上限 %d 已用尽", org, maxDayReq), dayRetry, maxDayReq, dayReset)
	}
	if maxDayTok > 0 && st.dayTok+prompt > maxDayTok {
		return nil, orgLimitErr("org_daily_token_quota_exceeded", "orgDailyTokens", fmt.Sprintf("组织「%s」每日 Token 上限 %d 已用尽", org, maxDayTok), dayRetry, maxDayTok, dayReset)
	}
	if maxMonthReq > 0 && st.monthReq+1 > maxMonthReq {
		return nil, orgLimitErr("org_monthly_request_quota_exceeded", "orgMonthlyRequests", fmt.Sprintf("组织「%s」每月请求上限 %d 已用尽", org, maxMonthReq), monthRetry, maxMonthReq, monthReset)
	}
	if maxMonthTok > 0 && st.monthTok+prompt > maxMonthTok {
		return nil, orgLimitErr("org_monthly_token_quota_exceeded", "orgMonthlyTokens", fmt.Sprintf("组织「%s」每月 Token 上限 %d 已用尽", org, maxMonthTok), monthRetry, maxMonthTok, monthReset)
	}
	st.active++
	st.requests++
	st.tokens += prompt
	st.dayReq++
	st.dayTok += prompt
	st.monthReq++
	st.monthTok += prompt
	return &orgRateLease{org: org, windowMs: windowMs}, nil
}

func (g *Gateway) admitOrgDistributed(ds *DistributedStore, org string, prompt, now, windowMs, ws int64, retryAfter int, resetAt int64, dayRetry int, dayReset int64, monthRetry int, monthReset int64,
	maxRPM, maxTPM, maxConc, maxDayReq, maxDayTok, maxMonthReq, maxMonthTok int64) (*orgRateLease, *RateLimitError) {
	period := currentQuotaPeriod(now)
	windowSec := ceilDivInt64(windowMs, 1000) + 5
	dayTTL := secondsUntil(period.dayEnd, now)
	monthTTL := secondsUntil(period.monthEnd, now)
	prefix := "orgrl:"
	var ops []distOrgOp
	rollback := func() {
		for i := len(ops) - 1; i >= 0; i-- {
			_, _ = ds.AddInt(ops[i].key, -ops[i].delta, 0)
		}
	}
	fail := func() (*orgRateLease, *RateLimitError) {
		rollback()
		if ds.failOpen {
			return nil, nil
		}
		return nil, &RateLimitError{Status: 503, Type: "api_error", Code: "distributed_unavailable", Scope: "distributed", Message: "分布式限流后端（Redis）暂不可用，请稍后重试"}
	}
	incr := func(name string, delta, limit, ttl int64, code, scope, msg string, retry int, reset int64) (*RateLimitError, bool) {
		if limit <= 0 || delta <= 0 {
			return nil, true
		}
		key := ds.key(prefix + stringsOrgKey(name, org))
		v, err := ds.AddInt(key, delta, ttl)
		if err != nil {
			return nil, false
		}
		ops = append(ops, distOrgOp{key: key, delta: delta})
		if v > limit {
			rollback()
			ops = nil
			return orgLimitErr(code, scope, msg, retry, limit, reset), true
		}
		return nil, true
	}
	activeKey := ds.key(prefix + stringsOrgKey("active", org))
	activeAcquired := false
	if maxConc > 0 {
		v, err := ds.AddInt(activeKey, 1, ds.leaseTTL)
		if err != nil {
			return fail()
		}
		if v > maxConc {
			// Roll back the rejected concurrency increment; otherwise every rejected request leaks a slot.
			_, _ = ds.AddInt(activeKey, -1, ds.leaseTTL)
			return nil, orgLimitErr("org_concurrency_exceeded", "orgConcurrency", fmt.Sprintf("组织「%s」并发已达上限 %d", org, maxConc), 1, maxConc, now/1000+1)
		}
		ops = append(ops, distOrgOp{key: activeKey, delta: 1})
		activeAcquired = true
	}
	wBucket := strconv.FormatInt(ws, 10)
	checks := []struct {
		name  string
		delta int64
		limit int64
		ttl   int64
		code  string
		scope string
		msg   string
		retry int
		reset int64
		need  bool
	}{
		{"w:" + wBucket + ":req", 1, maxRPM, windowSec, "org_rpm_exceeded", "orgRpm", fmt.Sprintf("组织「%s」每分钟请求上限 %d 已用尽", org, maxRPM), retryAfter, resetAt, maxRPM > 0},
		{"w:" + wBucket + ":tok", prompt, maxTPM, windowSec, "org_tpm_exceeded", "orgTpm", fmt.Sprintf("组织「%s」每分钟 Token 上限 %d 已用尽", org, maxTPM), retryAfter, resetAt, maxTPM > 0 && prompt > 0},
		{"d:" + period.dayKey + ":req", 1, maxDayReq, dayTTL, "org_daily_request_quota_exceeded", "orgDailyRequests", fmt.Sprintf("组织「%s」每日请求上限 %d 已用尽", org, maxDayReq), dayRetry, dayReset, maxDayReq > 0},
		{"d:" + period.dayKey + ":tok", prompt, maxDayTok, dayTTL, "org_daily_token_quota_exceeded", "orgDailyTokens", fmt.Sprintf("组织「%s」每日 Token 上限 %d 已用尽", org, maxDayTok), dayRetry, dayReset, maxDayTok > 0 && prompt > 0},
		{"m:" + period.monthKey + ":req", 1, maxMonthReq, monthTTL, "org_monthly_request_quota_exceeded", "orgMonthlyRequests", fmt.Sprintf("组织「%s」每月请求上限 %d 已用尽", org, maxMonthReq), monthRetry, monthReset, maxMonthReq > 0},
		{"m:" + period.monthKey + ":tok", prompt, maxMonthTok, monthTTL, "org_monthly_token_quota_exceeded", "orgMonthlyTokens", fmt.Sprintf("组织「%s」每月 Token 上限 %d 已用尽", org, maxMonthTok), monthRetry, monthReset, maxMonthTok > 0 && prompt > 0},
	}
	for _, c := range checks {
		if !c.need {
			continue
		}
		if e, ok := incr(c.name, c.delta, c.limit, c.ttl, c.code, c.scope, c.msg, c.retry, c.reset); e != nil {
			return nil, e
		} else if !ok {
			return fail()
		}
	}
	return &orgRateLease{org: org, windowMs: windowMs, distributed: true, distActive: activeAcquired, distLeaseTTL: ds.leaseTTL}, nil
}

func stringsOrgKey(name, org string) string { return name + ":" + org }

func (g *Gateway) releaseOrgRate(lease *orgRateLease, tokensOut int, now int64) {
	if g == nil || lease == nil {
		return
	}
	out := int64(tokensOut)
	if out < 0 {
		out = 0
	}
	if lease.distributed {
		if lease.released {
			return
		}
		lease.released = true
		if ds := g.Distributed(); ds != nil {
			if lease.distActive {
				_, _ = ds.AddInt(ds.key("orgrl:"+stringsOrgKey("active", lease.org)), -1, lease.distLeaseTTL)
			}
			if out > 0 {
				ws := rateWindowStart(now, lease.windowMs)
				period := currentQuotaPeriod(now)
				windowSec := ceilDivInt64(lease.windowMs, 1000) + 5
				dayTTL := secondsUntil(period.dayEnd, now)
				monthTTL := secondsUntil(period.monthEnd, now)
				_, _ = ds.AddInt(ds.key("orgrl:"+stringsOrgKey("w:"+strconv.FormatInt(ws, 10)+":tok", lease.org)), out, windowSec)
				_, _ = ds.AddInt(ds.key("orgrl:"+stringsOrgKey("d:"+period.dayKey+":tok", lease.org)), out, dayTTL)
				_, _ = ds.AddInt(ds.key("orgrl:"+stringsOrgKey("m:"+period.monthKey+":tok", lease.org)), out, monthTTL)
			}
		}
		return
	}
	l := g.orgLimiter
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if lease.released {
		return
	}
	lease.released = true
	st := l.states[lease.org]
	if st == nil {
		return
	}
	if st.active > 0 {
		st.active--
	}
	if out > 0 {
		ws := rateWindowStart(now, lease.windowMs)
		period := currentQuotaPeriod(now)
		if st.windowStart != ws {
			st.windowStart = ws
			st.requests = 0
			st.tokens = 0
		}
		if st.dayKey != period.dayKey {
			st.dayKey = period.dayKey
			st.dayReq, st.dayTok = 0, 0
		}
		if st.monthKey != period.monthKey {
			st.monthKey = period.monthKey
			st.monthReq, st.monthTok = 0, 0
		}
		st.tokens += out
		st.dayTok += out
		st.monthTok += out
	}
}

var _ = http.MethodGet
