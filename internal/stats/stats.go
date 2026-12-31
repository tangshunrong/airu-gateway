package stats

import (
	"math"
	"sort"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/util"
)

const (
	recentTtftLimit = 1000
	bucketKeepSec   = 150
)

var TtftHistBoundsMs = []float64{100, 250, 500, 1000, 2000, 5000, 10000, 30000, 60000}

func TtftHistBucket(ms float64) int {
	for i, b := range TtftHistBoundsMs {
		if ms <= b {
			return i
		}
	}
	return len(TtftHistBoundsMs)
}

func newTtftHist() []int64 {
	return make([]int64, len(TtftHistBoundsMs)+1)
}

type bucket struct {
	started      int64
	completed    int64
	success      int64
	errors       int64
	clientAborts int64
	ttftSum      float64
	ttftCount    int64
}

type modelStats struct {
	activeRequests int64
	activeStreams  int64
	activeTokens   int64
	attempts       int64
	completed      int64
	success        int64
	errors         int64
	clientErrors   int64
	clientAborts   int64
	tokensIn       int64
	tokensOut      int64
	ttftSum        float64
	ttftCount      int64
	buckets        map[int64]*bucket
}

type Totals struct {
	ActiveRequests int64
	ActiveStreams  int64
	ActiveTokens   int64
	Attempts       int64
	Completed      int64
	Success        int64
	Errors         int64
	ClientErrors   int64
	ClientAborts   int64
	Retries        int64
	TokensIn       int64
	TokensOut      int64
	TtftSum        float64
	TtftCount      int64
}

type Summary struct {
	ActiveRequests int64    `json:"activeRequests"`
	ActiveStreams  int64    `json:"activeStreams"`
	ActiveTokens   int64    `json:"activeTokens"`
	Attempts       int64    `json:"attempts"`
	Completed      int64    `json:"completed"`
	Success        int64    `json:"success"`
	Errors         int64    `json:"errors"`
	ClientErrors   int64    `json:"clientErrors"`
	ClientAborts   int64    `json:"clientAborts"`
	Retries        int64    `json:"retries"`
	Requests1m     int64    `json:"requests1m"`
	Qps1m          float64  `json:"qps1m"`
	AvgTtftMs1m    *float64 `json:"avgTtftMs1m"`
	TtftP50Ms      *float64 `json:"ttftP50Ms"`
	TtftP95Ms      *float64 `json:"ttftP95Ms"`
	SuccessRate    *float64 `json:"successRate"`
}

type ModelSummary struct {
	ActiveRequests int64    `json:"activeRequests"`
	ActiveStreams  int64    `json:"activeStreams"`
	ActiveTokens   int64    `json:"activeTokens"`
	Completed      int64    `json:"completed"`
	Success        int64    `json:"success"`
	Errors         int64    `json:"errors"`
	ClientAborts   int64    `json:"clientAborts"`
	Requests1m     int64    `json:"requests1m"`
	Qps1m          float64  `json:"qps1m"`
	AvgTtftMs1m    *float64 `json:"avgTtftMs1m"`
}

type Tracker struct {
	mu           sync.Mutex
	StartedAt    int64
	Totals       Totals
	statusCodes  map[int]int64
	ttftHist     []int64
	models       map[string]*modelStats
	buckets      map[int64]*bucket
	recentTtft   []float64
	lastPruneSec int64
}

func New() *Tracker {
	return &Tracker{
		StartedAt:   nowMillis(),
		statusCodes: map[int]int64{},
		ttftHist:    newTtftHist(),
		models:      map[string]*modelStats{},
		buckets:     map[int64]*bucket{},
	}
}

func nowMillis() int64 { return time.Now().UnixMilli() }

func newModelStats() *modelStats {
	return &modelStats{buckets: map[int64]*bucket{}}
}

func bucketAt(m map[int64]*bucket, sec int64) *bucket {
	b := m[sec]
	if b == nil {
		b = &bucket{}
		m[sec] = b
	}
	return b
}

func pruneBuckets(m map[int64]*bucket, nowSec int64) {
	cutoff := nowSec - bucketKeepSec
	for sec := range m {
		if sec < cutoff {
			delete(m, sec)
		}
	}
}

func (t *Tracker) model(name string) *modelStats {
	m := t.models[name]
	if m == nil {
		m = newModelStats()
		t.models[name] = m
	}
	return m
}

func (t *Tracker) maybePrune(nowSec int64) {
	if nowSec-t.lastPruneSec < 30 {
		return
	}
	t.lastPruneSec = nowSec
	pruneBuckets(t.buckets, nowSec)
	for _, m := range t.models {
		pruneBuckets(m.buckets, nowSec)
	}
}

func (t *Tracker) RequestStarted(model string, stream bool, tokens int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := nowMillis()
	sec := now / 1000
	t.Totals.ActiveRequests++
	t.Totals.ActiveTokens += int64(tokens)
	if stream {
		t.Totals.ActiveStreams++
	}
	m := t.model(model)
	m.activeRequests++
	m.activeTokens += int64(tokens)
	if stream {
		m.activeStreams++
	}
	bucketAt(t.buckets, sec).started++
	bucketAt(m.buckets, sec).started++
}

func (t *Tracker) RequestFinished(model string, stream bool, tokens int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Totals.ActiveRequests--
	if t.Totals.ActiveRequests < 0 {
		t.Totals.ActiveRequests = 0
	}
	t.Totals.ActiveTokens -= int64(tokens)
	if t.Totals.ActiveTokens < 0 {
		t.Totals.ActiveTokens = 0
	}
	if stream {
		t.Totals.ActiveStreams--
		if t.Totals.ActiveStreams < 0 {
			t.Totals.ActiveStreams = 0
		}
	}
	m := t.model(model)
	m.activeRequests--
	if m.activeRequests < 0 {
		m.activeRequests = 0
	}
	m.activeTokens -= int64(tokens)
	if m.activeTokens < 0 {
		m.activeTokens = 0
	}
	if stream {
		m.activeStreams--
		if m.activeStreams < 0 {
			m.activeStreams = 0
		}
	}
}

func (t *Tracker) IncRetry() {
	t.mu.Lock()
	t.Totals.Retries++
	t.mu.Unlock()
}

func (t *Tracker) IncAttempt() {
	t.mu.Lock()
	t.Totals.Attempts++
	t.mu.Unlock()
}

type CompletionInfo struct {
	Model         string
	Stream        bool
	Status        int
	TtftMs        *float64
	ClientAborted bool
	UpstreamError bool
	TokensIn      int
	TokensOut     int
}

func (t *Tracker) RecordCompletion(info CompletionInfo) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := nowMillis()
	sec := now / 1000
	t.maybePrune(sec)
	aborted := info.ClientAborted
	httpStatus := info.Status
	tokensIn := int64(info.TokensIn)
	if tokensIn < 0 {
		tokensIn = 0
	}
	tokensOut := int64(info.TokensOut)
	if tokensOut < 0 {
		tokensOut = 0
	}
	isServerError := !aborted && (info.UpstreamError || httpStatus >= 500 || httpStatus == 0)
	isSuccess := !aborted && !isServerError && httpStatus >= 200 && httpStatus < 400
	isClientError := !aborted && !isServerError && !isSuccess
	if aborted {
		t.Totals.ClientAborts++
	} else if isServerError {
		t.Totals.Errors++
	} else if isSuccess {
		t.Totals.Success++
	} else if isClientError {
		t.Totals.ClientErrors++
	}
	t.Totals.Completed++
	t.Totals.TokensIn += tokensIn
	t.Totals.TokensOut += tokensOut
	if httpStatus > 0 {
		t.statusCodes[httpStatus]++
	}
	m := t.model(info.Model)
	m.completed++
	m.tokensIn += tokensIn
	m.tokensOut += tokensOut
	if aborted {
		m.clientAborts++
	} else if isServerError {
		m.errors++
	} else if isSuccess {
		m.success++
	} else if isClientError {
		m.clientErrors++
	}
	gb := bucketAt(t.buckets, sec)
	gb.completed++
	if aborted {
		gb.clientAborts++
	} else if isServerError {
		gb.errors++
	} else if isSuccess {
		gb.success++
	}
	mb := bucketAt(m.buckets, sec)
	mb.completed++
	if aborted {
		mb.clientAborts++
	} else if isServerError {
		mb.errors++
	} else if isSuccess {
		mb.success++
	}
	if info.Stream && !aborted && isSuccess && info.TtftMs != nil {
		v := *info.TtftMs
		if v >= 0 {
			gb.ttftSum += v
			gb.ttftCount++
			mb.ttftSum += v
			mb.ttftCount++
			t.Totals.TtftSum += v
			t.Totals.TtftCount++
			m.ttftSum += v
			m.ttftCount++
			t.ttftHist[TtftHistBucket(v)]++
			t.recentTtft = append(t.recentTtft, v)
			if len(t.recentTtft) > recentTtftLimit {
				t.recentTtft = t.recentTtft[len(t.recentTtft)-recentTtftLimit:]
			}
		}
	}
}

type CountersTotals struct {
	Attempts     int64         `json:"attempts"`
	Completed    int64         `json:"completed"`
	Success      int64         `json:"success"`
	Errors       int64         `json:"errors"`
	ClientErrors int64         `json:"clientErrors"`
	ClientAborts int64         `json:"clientAborts"`
	Retries      int64         `json:"retries"`
	TokensIn     int64         `json:"tokensIn"`
	TokensOut    int64         `json:"tokensOut"`
	TtftSum      float64       `json:"ttftSum"`
	TtftCount    int64         `json:"ttftCount"`
	StatusCodes  map[int]int64 `json:"statusCodes"`
	TtftHist     []int64       `json:"ttftHist"`
}

type ModelCounters struct {
	Completed    int64   `json:"completed"`
	Success      int64   `json:"success"`
	Errors       int64   `json:"errors"`
	ClientErrors int64   `json:"clientErrors"`
	ClientAborts int64   `json:"clientAborts"`
	TokensIn     int64   `json:"tokensIn"`
	TokensOut    int64   `json:"tokensOut"`
	TtftSum      float64 `json:"ttftSum"`
	TtftCount    int64   `json:"ttftCount"`
}

type CountersSnapshot struct {
	Totals CountersTotals           `json:"totals"`
	Models map[string]ModelCounters `json:"models"`
}

func cloneIntMap(src map[int]int64) map[int]int64 {
	out := make(map[int]int64, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// CountersSnapshot 累计计数（供高峰报表记录器做区间差值；只读快照）。
func (t *Tracker) CountersSnapshot() CountersSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	hist := append([]int64(nil), t.ttftHist...)
	models := make(map[string]ModelCounters, len(t.models))
	for name, m := range t.models {
		models[name] = ModelCounters{
			Completed: m.completed, Success: m.success, Errors: m.errors,
			ClientErrors: m.clientErrors, ClientAborts: m.clientAborts,
			TokensIn: m.tokensIn, TokensOut: m.tokensOut,
			TtftSum: m.ttftSum, TtftCount: m.ttftCount,
		}
	}
	tt := t.Totals
	return CountersSnapshot{
		Totals: CountersTotals{
			Attempts: tt.Attempts, Completed: tt.Completed, Success: tt.Success, Errors: tt.Errors,
			ClientErrors: tt.ClientErrors, ClientAborts: tt.ClientAborts, Retries: tt.Retries,
			TokensIn: tt.TokensIn, TokensOut: tt.TokensOut, TtftSum: tt.TtftSum, TtftCount: tt.TtftCount,
			StatusCodes: cloneIntMap(t.statusCodes), TtftHist: hist,
		},
		Models: models,
	}
}

func summarizeBuckets(m map[int64]*bucket, now int64, windowSec int64) (completed int64, qps float64, avgTtft *float64) {
	nowSec := now / 1000
	from := nowSec - windowSec + 1
	var started, succ, errs, ttftCount, clientAborts int64
	var ttftSum float64
	_ = started
	_ = succ
	_ = errs
	_ = clientAborts
	for sec, b := range m {
		if sec < from {
			continue
		}
		started += b.started
		completed += b.completed
		succ += b.success
		errs += b.errors
		clientAborts += b.clientAborts
		ttftSum += b.ttftSum
		ttftCount += b.ttftCount
	}
	qps = util.Round(float64(completed)/float64(windowSec), 2)
	if ttftCount > 0 {
		v := util.Round(ttftSum/float64(ttftCount), 0)
		avgTtft = &v
	}
	return
}

func (t *Tracker) percentiles() (p50, p95 *float64) {
	if len(t.recentTtft) == 0 {
		return nil, nil
	}
	sorted := make([]float64, len(t.recentTtft))
	copy(sorted, t.recentTtft)
	sort.Float64s(sorted)
	pick := func(p float64) float64 {
		// 与 JS Math.min(len-1, Math.max(0, Math.ceil(p * len) - 1)) 对齐
		idx := int(math.Ceil(p*float64(len(sorted)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sorted) {
			idx = len(sorted) - 1
		}
		return util.Round(sorted[idx], 0)
	}
	a := pick(0.5)
	b := pick(0.95)
	return &a, &b
}

func (t *Tracker) GetSummary(now int64) Summary {
	t.mu.Lock()
	defer t.mu.Unlock()
	if now == 0 {
		now = nowMillis()
	}
	completed, qps, avg := summarizeBuckets(t.buckets, now, 60)
	p50, p95 := t.percentiles()
	denom := t.Totals.Completed - t.Totals.ClientAborts
	var successRate *float64
	if denom > 0 {
		v := util.Round(float64(t.Totals.Success)/float64(denom)*100, 2)
		successRate = &v
	}
	return Summary{
		ActiveRequests: t.Totals.ActiveRequests,
		ActiveStreams:  t.Totals.ActiveStreams,
		ActiveTokens:   t.Totals.ActiveTokens,
		Attempts:       t.Totals.Attempts,
		Completed:      t.Totals.Completed,
		Success:        t.Totals.Success,
		Errors:         t.Totals.Errors,
		ClientErrors:   t.Totals.ClientErrors,
		ClientAborts:   t.Totals.ClientAborts,
		Retries:        t.Totals.Retries,
		Requests1m:     completed,
		Qps1m:          qps,
		AvgTtftMs1m:    avg,
		TtftP50Ms:      p50,
		TtftP95Ms:      p95,
		SuccessRate:    successRate,
	}
}

func (t *Tracker) GetModelSummary(name string, now int64) ModelSummary {
	t.mu.Lock()
	defer t.mu.Unlock()
	if now == 0 {
		now = nowMillis()
	}
	m := t.models[name]
	if m == nil {
		m = newModelStats()
	}
	completed, qps, avg := summarizeBuckets(m.buckets, now, 60)
	return ModelSummary{
		ActiveRequests: m.activeRequests,
		ActiveStreams:  m.activeStreams,
		ActiveTokens:   m.activeTokens,
		Completed:      m.completed,
		Success:        m.success,
		Errors:         m.errors,
		ClientAborts:   m.clientAborts,
		Requests1m:     completed,
		Qps1m:          qps,
		AvgTtftMs1m:    avg,
	}
}
