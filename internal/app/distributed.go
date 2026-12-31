package app

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

// DistributedStore shares rate-limit counters, quotas and spend budgets across replicas via Redis.
type DistributedStore struct {
	client   *redisCacheClient
	prefix   string
	failOpen bool
	leaseTTL int64
	errors   uint64
}

// NewDistributedStore builds a Redis-backed shared state store; returns nil when disabled.
func NewDistributedStore(cfg config.DistributedConfig) (*DistributedStore, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if cfg.Backend != "" && cfg.Backend != "redis" {
		return nil, fmt.Errorf("不支持的 distributed.backend：%s", cfg.Backend)
	}
	opts, oerr := redisOptionsFromDistributed(cfg)
	if oerr != nil {
		return nil, oerr
	}
	if len(opts.Addrs) == 0 && len(opts.SentinelAddrs) == 0 {
		return nil, fmt.Errorf("distributed 需要配置 redisAddr / redisAddrs / redisSentinelAddrs")
	}
	lease := int64(cfg.LeaseTtlSec)
	if lease < 30 {
		lease = 3600
	}
	return &DistributedStore{
		client:   newRedisClient(opts),
		prefix:   cfg.KeyPrefix,
		failOpen: cfg.FailOpen,
		leaseTTL: lease,
	}, nil
}

func (d *DistributedStore) Close() {
	if d == nil || d.client == nil {
		return
	}
	d.client.Close()
}

func (d *DistributedStore) key(parts ...string) string { return d.prefix + strings.Join(parts, ":") }

func (d *DistributedStore) Errors() uint64 {
	if d == nil {
		return 0
	}
	return atomic.LoadUint64(&d.errors)
}

func (d *DistributedStore) recordError() { atomic.AddUint64(&d.errors, 1) }

func parseRedisInt(reply []byte) (int64, error) {
	if reply == nil {
		return 0, nil
	}
	return strconv.ParseInt(strings.TrimSpace(string(reply)), 10, 64)
}

func parseRedisFloat(reply []byte) (float64, error) {
	if reply == nil {
		return 0, nil
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(string(reply)), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("redis float 响应无效")
	}
	return v, nil
}

func (d *DistributedStore) ensureTTL(key string, ttlSec int64) error {
	if ttlSec <= 0 {
		return nil
	}
	_, err := d.client.Do("SET", key, "0", "EX", strconv.FormatInt(ttlSec, 10), "NX")
	return err
}

// AddInt atomically increments an integer counter, creating it with TTL on first use.
func (d *DistributedStore) AddInt(key string, delta, ttlSec int64) (int64, error) {
	if d == nil || d.client == nil {
		return 0, fmt.Errorf("distributed store disabled")
	}
	if err := d.ensureTTL(key, ttlSec); err != nil {
		d.recordError()
		return 0, err
	}
	reply, err := d.client.Do("INCRBY", key, strconv.FormatInt(delta, 10))
	if err != nil {
		d.recordError()
		return 0, err
	}
	return parseRedisInt(reply)
}

func (d *DistributedStore) GetInt(key string) (int64, error) {
	if d == nil || d.client == nil {
		return 0, fmt.Errorf("distributed store disabled")
	}
	reply, err := d.client.Do("GET", key)
	if err != nil {
		d.recordError()
		return 0, err
	}
	return parseRedisInt(reply)
}

// AddFloat atomically increments a float counter, creating it with TTL on first use (ttl<=0 = persistent).
func (d *DistributedStore) AddFloat(key string, delta float64, ttlSec int64) error {
	if d == nil || d.client == nil {
		return fmt.Errorf("distributed store disabled")
	}
	if delta == 0 {
		return nil
	}
	if err := d.ensureTTL(key, ttlSec); err != nil {
		d.recordError()
		return err
	}
	_, err := d.client.Do("INCRBYFLOAT", key, strconv.FormatFloat(delta, 'f', -1, 64))
	if err != nil {
		d.recordError()
	}
	return err
}

func (d *DistributedStore) GetFloat(key string) (float64, error) {
	if d == nil || d.client == nil {
		return 0, fmt.Errorf("distributed store disabled")
	}
	reply, err := d.client.Do("GET", key)
	if err != nil {
		d.recordError()
		return 0, err
	}
	return parseRedisFloat(reply)
}

func (d *DistributedStore) windowKey(kind, bucket, scope, hash, name string) string {
	if scope == "g" {
		return d.key("rl", kind, bucket, "g", name)
	}
	return d.key("rl", kind, bucket, "k", hash, name)
}

// SpendSnapshot holds cross-replica spend totals for budgets.
type SpendSnapshot struct {
	KeyTotal   float64
	KeyDaily   float64
	KeyMonthly float64
	TeamDaily  float64
	TeamMonth  float64
	OrgDaily   float64
	OrgMonth   float64
}

func (d *DistributedStore) spendKey(scope, id, period, dayKey, monthKey string) string {
	switch period {
	case "total":
		return d.key("budget", scope, id, "total")
	case "d":
		return d.key("budget", scope, id, "d", dayKey)
	default:
		return d.key("budget", scope, id, "m", monthKey)
	}
}

func secondsUntil(ms int64, now int64) int64 {
	sec := (ms - now + 999) / 1000
	if sec < 60 {
		sec = 60
	}
	return sec + 60
}

// Spend retrieves distributed spend totals for the key/team/org.
func (d *DistributedStore) Spend(keyID, team, org string, now int64) (SpendSnapshot, error) {
	var out SpendSnapshot
	if d == nil || d.client == nil {
		return out, fmt.Errorf("distributed store disabled")
	}
	period := currentQuotaPeriod(now)
	read := func(scope, id, kind string) (float64, error) {
		if id == "" {
			return 0, nil
		}
		return d.GetFloat(d.spendKey(scope, id, kind, period.dayKey, period.monthKey))
	}
	var err error
	if out.KeyTotal, err = read("key", keyID, "total"); err != nil {
		return out, err
	}
	if out.KeyDaily, err = read("key", keyID, "d"); err != nil {
		return out, err
	}
	if out.KeyMonthly, err = read("key", keyID, "m"); err != nil {
		return out, err
	}
	if out.TeamDaily, err = read("team", team, "d"); err != nil {
		return out, err
	}
	if out.TeamMonth, err = read("team", team, "m"); err != nil {
		return out, err
	}
	if out.OrgDaily, err = read("org", org, "d"); err != nil {
		return out, err
	}
	if out.OrgMonth, err = read("org", org, "m"); err != nil {
		return out, err
	}
	return out, nil
}

// AddSpend accumulates cost into distributed key/team/org budget counters.
func (d *DistributedStore) AddSpend(keyID, team, org string, cost float64, now int64) error {
	if d == nil || d.client == nil || cost <= 0 {
		return nil
	}
	period := currentQuotaPeriod(now)
	dayTTL := secondsUntil(period.dayEnd, now)
	monthTTL := secondsUntil(period.monthEnd, now)
	var firstErr error
	add := func(scope, id, kind string, ttl int64) {
		if id == "" || firstErr != nil {
			return
		}
		if err := d.AddFloat(d.spendKey(scope, id, kind, period.dayKey, period.monthKey), cost, ttl); err != nil {
			firstErr = err
		}
	}
	add("key", keyID, "total", 0)
	add("key", keyID, "d", dayTTL)
	add("key", keyID, "m", monthTTL)
	add("team", team, "d", dayTTL)
	add("team", team, "m", monthTTL)
	add("org", org, "d", dayTTL)
	add("org", org, "m", monthTTL)
	return firstErr
}

// ---------------- distributed rate limiter path ----------------

type distOp struct {
	key   string
	delta int64
}

func (rl *RateLimiter) admitDistributed(ds *DistributedStore, cfg rateLimitCfg, keyHash, keyID string, promptTokens int64, now, windowMs, ws int64, retryAfter int, info AnalyzeResult) (*rateLease, *RateLimitError, bool) {
	// Stateless per-request caps are enforced before touching Redis.
	if cfg.MaxPromptTokens > 0 && promptTokens > cfg.MaxPromptTokens {
		rl.noteRejected()
		return nil, &RateLimitError{Status: 400, Type: "invalid_request_error", Code: "prompt_tokens_exceeded", Scope: "promptTokens", KeyID: keyID,
			Message: fmt.Sprintf("输入 Token 估算 %d 超过单请求上限 %d", promptTokens, cfg.MaxPromptTokens)}, true
	}
	if cfg.MaxOutputTokens > 0 && info.MaxTokens != nil && *info.MaxTokens > float64(cfg.MaxOutputTokens) {
		rl.noteRejected()
		return nil, &RateLimitError{Status: 400, Type: "invalid_request_error", Code: "max_output_tokens_exceeded", Scope: "outputTokens", KeyID: keyID,
			Message: fmt.Sprintf("请求声明的 max_tokens=%d 超过单请求输出上限 %d", int(*info.MaxTokens), cfg.MaxOutputTokens)}, true
	}
	period := currentQuotaPeriod(now)
	dayTTL := secondsUntil(period.dayEnd, now)
	monthTTL := secondsUntil(period.monthEnd, now)
	windowSec := ceilDivInt64(windowMs, 1000) + 5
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
	resetAt := (ws + windowMs) / 1000
	if (ws+windowMs)%1000 != 0 {
		resetAt++
	}

	var ops []distOp
	rollback := func() {
		for i := len(ops) - 1; i >= 0; i-- {
			_, _ = ds.AddInt(ops[i].key, -ops[i].delta, 0)
		}
	}
	fail := func(err error) (*rateLease, *RateLimitError, bool) {
		_ = err
		rollback()
		if ds.failOpen {
			return nil, nil, true
		}
		rl.noteRejected()
		return nil, &RateLimitError{Status: 503, Type: "api_error", Code: "distributed_unavailable", Scope: "distributed",
			Message: "分布式限流后端（Redis）暂不可用，请稍后重试"}, true
	}
	incr := func(key string, delta, limit, ttl int64, code, scope, msg string, retry int, reset int64) (*RateLimitError, bool) {
		v, err := ds.AddInt(key, delta, ttl)
		if err != nil {
			return nil, false
		}
		ops = append(ops, distOp{key: key, delta: delta})
		if limit > 0 && v > limit {
			rollback()
			ops = nil
			rl.noteRejected()
			return &RateLimitError{
				Status: 429, Type: "rate_limit_error", Code: code, Scope: scope, KeyID: keyID, Message: msg,
				RetryAfter: retry, Limit: limit, HasLimit: true, ResetAt: reset, HasReset: true,
			}, true
		}
		return nil, true
	}

	activeKeyAcquired, activeGlobalAcquired := false, false
	// Concurrency counters (approximate global slots with lease TTL).
	if cfg.ConcurrencyPerKey > 0 {
		key := ds.key("rl", "active", "k", keyHash)
		if e, ok := incr(key, 1, cfg.ConcurrencyPerKey, ds.leaseTTL, "rate_limit_concurrency_exceeded", "concurrencyKey",
			fmt.Sprintf("用户并发超限（分布式）：每个 key 最多 %d 个在途请求", cfg.ConcurrencyPerKey), 1, now/1000+1); e != nil {
			return nil, e, true
		} else if !ok {
			return fail(fmt.Errorf("redis error"))
		} else {
			activeKeyAcquired = true
		}
	}
	if cfg.ConcurrencyGlobal > 0 {
		key := ds.key("rl", "active", "g")
		if e, ok := incr(key, 1, cfg.ConcurrencyGlobal, ds.leaseTTL, "rate_limit_global_concurrency_exceeded", "concurrencyGlobal",
			fmt.Sprintf("网关总并发超限（分布式）：最多 %d 个在途请求", cfg.ConcurrencyGlobal), 1, now/1000+1); e != nil {
			return nil, e, true
		} else if !ok {
			return fail(fmt.Errorf("redis error"))
		} else {
			activeGlobalAcquired = true
		}
	}
	type win struct {
		kind, bucket string
		ttl          int64
	}
	checkReq := func(scope, code, scopeName, msg string, limit int64, w win) (*RateLimitError, bool) {
		if limit <= 0 {
			return nil, true
		}
		key := ds.windowKey(w.kind, w.bucket, scope, keyHash, "req")
		return incr(key, 1, limit, w.ttl, code, scopeName, msg, retryAfter, resetAt)
	}
	checkTok := func(scope, code, scopeName, msg string, limit int64, w win, retry int, reset int64) (*RateLimitError, bool) {
		if limit <= 0 || promptTokens <= 0 {
			return nil, true
		}
		key := ds.windowKey(w.kind, w.bucket, scope, keyHash, "tok")
		return incr(key, promptTokens, limit, w.ttl, code, scopeName, msg, retry, reset)
	}
	wRpm := win{"w", strconv.FormatInt(ws, 10), windowSec}
	wDay := win{"d", period.dayKey, dayTTL}
	wMonth := win{"m", period.monthKey, monthTTL}

	if e, ok := checkReq("k", "rate_limit_rpm_exceeded", "rpmKey", fmt.Sprintf("请求频率超限（分布式）：每个 key 每 %d 秒最多 %d 次请求", windowMs/1000, cfg.RpmPerKey), cfg.RpmPerKey, wRpm); e != nil {
		return nil, e, true
	} else if !ok {
		return fail(fmt.Errorf("redis error"))
	}
	if e, ok := checkReq("g", "rate_limit_global_rpm_exceeded", "rpmGlobal", fmt.Sprintf("网关总请求频率超限（分布式）：每 %d 秒最多 %d 次请求", windowMs/1000, cfg.RpmGlobal), cfg.RpmGlobal, wRpm); e != nil {
		return nil, e, true
	} else if !ok {
		return fail(fmt.Errorf("redis error"))
	}
	if e, ok := checkTok("k", "rate_limit_tpm_exceeded", "tpmKey", fmt.Sprintf("Token 频率超限（分布式）：每个 key 每 %d 秒最多 %d Token", windowMs/1000, cfg.TpmPerKey), cfg.TpmPerKey, wRpm, retryAfter, resetAt); e != nil {
		return nil, e, true
	} else if !ok {
		return fail(fmt.Errorf("redis error"))
	}
	if e, ok := checkTok("g", "rate_limit_global_tpm_exceeded", "tpmGlobal", fmt.Sprintf("网关总 Token 频率超限（分布式）：每 %d 秒最多 %d Token", windowMs/1000, cfg.TpmGlobal), cfg.TpmGlobal, wRpm, retryAfter, resetAt); e != nil {
		return nil, e, true
	} else if !ok {
		return fail(fmt.Errorf("redis error"))
	}
	if e, ok := checkReq("k", "daily_request_quota_exceeded", "dailyRequestsKey", fmt.Sprintf("每日请求限额超限（分布式）：每个 key 每天最多 %d 次请求", cfg.DailyRequestsPerKey), cfg.DailyRequestsPerKey, wDay); e != nil {
		return nil, e, true
	} else if !ok {
		_ = dayRetryAfter
		return fail(fmt.Errorf("redis error"))
	}
	if e, ok := checkReq("g", "daily_global_request_quota_exceeded", "dailyRequestsGlobal", fmt.Sprintf("网关每日请求限额超限（分布式）：每天最多 %d 次请求", cfg.DailyRequestsGlobal), cfg.DailyRequestsGlobal, wDay); e != nil {
		return nil, e, true
	} else if !ok {
		return fail(fmt.Errorf("redis error"))
	}
	if e, ok := checkTok("k", "daily_token_quota_exceeded", "dailyTokensKey", fmt.Sprintf("每日 Token 限额超限（分布式）：每个 key 每天最多 %d Token", cfg.DailyTokensPerKey), cfg.DailyTokensPerKey, wDay, dayRetryAfter, dayResetSec); e != nil {
		return nil, e, true
	} else if !ok {
		return fail(fmt.Errorf("redis error"))
	}
	if e, ok := checkTok("g", "daily_global_token_quota_exceeded", "dailyTokensGlobal", fmt.Sprintf("网关每日 Token 限额超限（分布式）：每天最多 %d Token", cfg.DailyTokensGlobal), cfg.DailyTokensGlobal, wDay, dayRetryAfter, dayResetSec); e != nil {
		return nil, e, true
	} else if !ok {
		return fail(fmt.Errorf("redis error"))
	}
	if e, ok := checkReq("k", "monthly_request_quota_exceeded", "monthlyRequestsKey", fmt.Sprintf("每月请求限额超限（分布式）：每个 key 每月最多 %d 次请求", cfg.MonthlyRequestsPerKey), cfg.MonthlyRequestsPerKey, wMonth); e != nil {
		return nil, e, true
	} else if !ok {
		return fail(fmt.Errorf("redis error"))
	}
	if e, ok := checkReq("g", "monthly_global_request_quota_exceeded", "monthlyRequestsGlobal", fmt.Sprintf("网关每月请求限额超限（分布式）：每月最多 %d 次请求", cfg.MonthlyRequestsGlobal), cfg.MonthlyRequestsGlobal, wMonth); e != nil {
		return nil, e, true
	} else if !ok {
		return fail(fmt.Errorf("redis error"))
	}
	if e, ok := checkTok("k", "monthly_token_quota_exceeded", "monthlyTokensKey", fmt.Sprintf("每月 Token 限额超限（分布式）：每个 key 每月最多 %d Token", cfg.MonthlyTokensPerKey), cfg.MonthlyTokensPerKey, wMonth, monthRetryAfter, monthResetSec); e != nil {
		return nil, e, true
	} else if !ok {
		return fail(fmt.Errorf("redis error"))
	}
	if e, ok := checkTok("g", "monthly_global_token_quota_exceeded", "monthlyTokensGlobal", fmt.Sprintf("网关每月 Token 限额超限（分布式）：每月最多 %d Token", cfg.MonthlyTokensGlobal), cfg.MonthlyTokensGlobal, wMonth, monthRetryAfter, monthResetSec); e != nil {
		return nil, e, true
	} else if !ok {
		return fail(fmt.Errorf("redis error"))
	}
	return &rateLease{keyHash: keyHash, keyID: keyID, windowMs: windowMs, admittedAt: now, distributed: true,
		distActiveKey: activeKeyAcquired, distActiveGlobal: activeGlobalAcquired}, nil, true
}

func (rl *RateLimiter) noteRejected() {
	rl.mu.Lock()
	rl.totals.rejected++
	rl.mu.Unlock()
}

func (rl *RateLimiter) releaseDistributed(ds *DistributedStore, lease *rateLease, tokensOut int, now int64) {
	if ds == nil || lease == nil {
		return
	}
	// Ensure single release.
	rl.mu.Lock()
	if lease.released {
		rl.mu.Unlock()
		return
	}
	lease.released = true
	rl.mu.Unlock()
	if lease.distActiveKey {
		if _, err := ds.AddInt(ds.key("rl", "active", "k", lease.keyHash), -1, ds.leaseTTL); err != nil {
			_ = err
		}
	}
	if lease.distActiveGlobal {
		if _, err := ds.AddInt(ds.key("rl", "active", "g"), -1, ds.leaseTTL); err != nil {
			_ = err
		}
	}
	out := int64(tokensOut)
	if out <= 0 {
		return
	}
	ws := rateWindowStart(now, lease.windowMs)
	period := currentQuotaPeriod(now)
	windowSec := ceilDivInt64(lease.windowMs, 1000) + 5
	dayTTL := secondsUntil(period.dayEnd, now)
	monthTTL := secondsUntil(period.monthEnd, now)
	wsStr := strconv.FormatInt(ws, 10)
	for _, scope := range []string{"k", "g"} {
		if _, err := ds.AddInt(ds.windowKey("w", wsStr, scope, lease.keyHash, "tok"), out, windowSec); err != nil {
			_ = err
		}
		if _, err := ds.AddInt(ds.windowKey("d", period.dayKey, scope, lease.keyHash, "tok"), out, dayTTL); err != nil {
			_ = err
		}
		if _, err := ds.AddInt(ds.windowKey("m", period.monthKey, scope, lease.keyHash, "tok"), out, monthTTL); err != nil {
			_ = err
		}
	}
}

// distributedHTTPKey is kept for potential direct helpers in tests.
func distributedHTTPKey(r *http.Request) string { return r.RemoteAddr }

// Redis returns the underlying RESP client (nil when disabled).
func (d *DistributedStore) Redis() *redisCacheClient {
	if d == nil {
		return nil
	}
	return d.client
}

// Key returns a namespaced key using the configured prefix.
func (d *DistributedStore) Key(parts ...string) string { return d.key(parts...) }

// Prefix returns the configured key prefix.
func (d *DistributedStore) Prefix() string {
	if d == nil {
		return ""
	}
	return d.prefix
}

// GetBytes reads a raw namespaced key.
func (d *DistributedStore) GetBytes(name string) ([]byte, bool, error) {
	if d == nil || d.client == nil {
		return nil, false, fmt.Errorf("distributed store disabled")
	}
	reply, err := d.client.Do("GET", d.key(name))
	if err != nil {
		if !strings.HasPrefix(err.Error(), "redis error:") {
			d.recordError()
		}
		return nil, false, err
	}
	if reply == nil {
		return nil, false, nil
	}
	return reply, true, nil
}

// SetBytes writes a raw namespaced value with optional millisecond TTL (ttlMs <= 0 = persistent).
func (d *DistributedStore) SetBytes(name string, value []byte, ttlMs int64) error {
	if d == nil || d.client == nil {
		return fmt.Errorf("distributed store disabled")
	}
	var err error
	if ttlMs > 0 {
		_, err = d.client.Do("SET", d.key(name), string(value), "PX", strconv.FormatInt(ttlMs, 10))
	} else {
		_, err = d.client.Do("SET", d.key(name), string(value))
	}
	if err != nil {
		if !strings.HasPrefix(err.Error(), "redis error:") {
			d.recordError()
		}
		return err
	}
	return nil
}

// Del deletes a namespaced key.
func (d *DistributedStore) Del(name string) error {
	if d == nil || d.client == nil {
		return fmt.Errorf("distributed store disabled")
	}
	_, err := d.client.Do("DEL", d.key(name))
	if err != nil {
		d.recordError()
	}
	return err
}

// SetNXBytes sets a namespaced key only if absent with millisecond TTL.
func (d *DistributedStore) SetNXBytes(name, value string, ttlMs int64) (bool, error) {
	if d == nil || d.client == nil {
		return false, fmt.Errorf("distributed store disabled")
	}
	if ttlMs < 1 {
		ttlMs = 1
	}
	reply, err := d.client.Do("SET", d.key(name), value, "NX", "PX", strconv.FormatInt(ttlMs, 10))
	if err != nil {
		if !strings.HasPrefix(err.Error(), "redis error:") {
			d.recordError()
		}
		return false, err
	}
	return reply != nil && strings.EqualFold(strings.TrimSpace(string(reply)), "OK"), nil
}

// PExpire sets a millisecond TTL on a namespaced key.
func (d *DistributedStore) PExpire(name string, ttlMs int64) bool {
	if d == nil || d.client == nil {
		return false
	}
	if ttlMs < 1 {
		ttlMs = 1
	}
	reply, err := d.client.Do("PEXPIRE", d.key(name), strconv.FormatInt(ttlMs, 10))
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(reply)) == "1"
}

// AcquireLock tries to acquire a short-lived distributed lock (SET NX PX). Returns the lock token when acquired.
func (d *DistributedStore) AcquireLock(name, token string, ttlMs int64) (bool, error) {
	return d.SetNXBytes("lock:"+name, token, ttlMs)
}

// ReleaseLock best-effort releases a distributed lock only when still held by token.
func (d *DistributedStore) ReleaseLock(name, token string) {
	if d == nil || d.client == nil {
		return
	}
	cur, ok, err := d.GetBytes("lock:" + name)
	if err == nil && ok && string(cur) == token {
		_ = d.Del("lock:" + name)
	}
}

// RenewLock extends a held lock when the stored token still matches.
func (d *DistributedStore) RenewLock(name, token string, ttlMs int64) bool {
	if d == nil || d.client == nil {
		return false
	}
	cur, ok, err := d.GetBytes("lock:" + name)
	if err != nil || !ok || string(cur) != token {
		return false
	}
	return d.PExpire("lock:"+name, ttlMs)
}
