package scheduler

import (
	"encoding/json"
	"math"
	"sync/atomic"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

var OverloadLabels = map[string]string{
	"kvCache": "KV Cache 过载",
	"waiting": "排队过载",
	"npuUtil": "NPU 利用率过载",
	"npuHbm":  "HBM 显存过载",
	"npuTemp": "温度过载",
}

var MetricKeys = []string{"kvCache", "waiting", "running", "npuUtil", "npuHbm", "npuTemp", "prefixCacheHit"}

// QueueSample is the gateway dynamic-pool queue depth for one upstream at selection time.
type QueueSample struct {
	Queued int
	Active int
	Limit  int
}

type Metric struct {
	Value  *float64
	At     int64
	Source string
}

func NewMetric() *Metric {
	return &Metric{}
}

type Counters struct {
	Attempts      int64
	Errors        int64
	Tokens        int64
	TtftSum       int64
	TtftCount     int64
	DurationSumMs int64
	DurationCount int64
}

// Runtime 每个上游实例的运行时状态。
type Runtime struct {
	ID                  string
	Cfg                 *config.Upstream
	MonitorSig          string
	Metrics             map[string]*Metric
	DirectOk            bool
	DirectError         string
	LastDirectAt        int64
	LastDirectLatencyMs *int64
	LastDirectOkLogAt   int64
	InflightRequests    int
	InflightTokens      int
	ConsecutiveFailures int
	CooldownUntil       int64
	LastError           string
	LastErrorAt         int64
	OutlierUntil        int64
	RecentOutcomes      []bool // true=success, false=failure (sliding window for error-rate ejection)
	Counters            Counters
}

func CreateRuntime(up *config.Upstream) *Runtime {
	sig, _ := json.Marshal(up.Monitor)
	return &Runtime{
		ID:         up.ID,
		Cfg:        up,
		MonitorSig: string(sig),
		Metrics: map[string]*Metric{
			"kvCache": NewMetric(), "waiting": NewMetric(), "running": NewMetric(),
			"npuUtil": NewMetric(), "npuHbm": NewMetric(), "npuTemp": NewMetric(),
			"prefixCacheHit": NewMetric(),
		},
	}
}

func ClearRuntimeMetrics(rt *Runtime) {
	for _, k := range MetricKeys {
		rt.Metrics[k] = NewMetric()
	}
	rt.DirectOk = false
	rt.DirectError = ""
	rt.LastDirectAt = 0
	rt.LastDirectLatencyMs = nil
	rt.ConsecutiveFailures = 0
	rt.CooldownUntil = 0
	rt.LastError = ""
	rt.LastErrorAt = 0
}

func IsFresh(m *Metric, now int64, staleAfterMs float64) bool {
	return m != nil && m.Value != nil && !math.IsNaN(*m.Value) && !math.IsInf(*m.Value, 0) &&
		m.At > 0 && float64(now-m.At) <= staleAfterMs
}

// Eval 单个候选实例的评估结果。
type Eval struct {
	RT              *Runtime
	Score           float64
	RawScore        float64
	Weight          float64
	AutoWeight      float64
	AvgLatencyMs    float64
	Breakdown       map[string]float64
	Effective       map[string]float64
	HasEffective    map[string]bool
	Fresh           map[string]bool
	Overloaded      bool
	OverloadReasons []string
	Cooling         bool
}

type rawSample struct {
	rt             *Runtime
	machines       int
	latencyMs      *float64
	costUSD        *float64
	kv             *float64
	waiting        *float64
	running        *float64
	npuUtil        *float64
	hbm            *float64
	temp           *float64
	prefixHit      *float64
	queueNorm      *float64
	inflightNorm   float64
	inflightTokens float64
}

func fptr(v float64) *float64 { return &v }

func meanOf(list []rawSample, get func(rawSample) *float64) *float64 {
	sum := 0.0
	count := 0
	for _, s := range list {
		if p := get(s); p != nil && !math.IsNaN(*p) {
			sum += *p
			count++
		}
	}
	if count == 0 {
		return nil
	}
	v := sum / float64(count)
	return &v
}

func normPercent(m *Metric, now int64, stale float64) *float64 {
	if !IsFresh(m, now, stale) {
		return nil
	}
	v := util.Clamp(*m.Value, 0, 100) / 100
	return &v
}

func nonNegativeFresh(m *Metric, now int64, stale float64) *float64 {
	if !IsFresh(m, now, stale) {
		return nil
	}
	v := math.Max(0, *m.Value)
	return &v
}

// EvaluateCandidates 计算每个候选实例的负载分与过载标记。
func EvaluateCandidates(candidates []*Runtime, sched config.SchedulerConfig, now int64, staleAfterMs float64) []*Eval {
	return evaluateCandidatesWithPrompt(candidates, sched, now, staleAfterMs, nil, 0)
}

// EvaluateCandidatesWithQueues is EvaluateCandidates plus gateway dynamic-pool queue-depth awareness.
// queueInfo maps upstream ID to its current pool waiter queue; nil entries are treated as no queue data.
func EvaluateCandidatesWithQueues(candidates []*Runtime, sched config.SchedulerConfig, now int64, staleAfterMs float64, queueInfo map[string]QueueSample) []*Eval {
	return evaluateCandidatesWithPrompt(candidates, sched, now, staleAfterMs, queueInfo, 0)
}

func evaluateCandidatesWithPrompt(candidates []*Runtime, sched config.SchedulerConfig, now int64, staleAfterMs float64, queueInfo map[string]QueueSample, promptTokens int) []*Eval {
	if len(candidates) == 0 {
		return nil
	}
	weights := sched.Weights
	th := sched.Thresholds
	fsWait := sched.FullScale.Waiting
	if fsWait <= 0 || math.IsNaN(fsWait) {
		fsWait = 4
	}
	fsRun := sched.FullScale.Running
	if fsRun <= 0 || math.IsNaN(fsRun) {
		fsRun = 32
	}
	capacity := math.Max(1, sched.InflightTokenCapacity)
	tempWarn := sched.TempWarn
	tempSpan := math.Max(1, th.NpuTemp-tempWarn)
	wWait := weights.Waiting
	if math.IsNaN(wWait) {
		wWait = 1.0
	}
	wRun := weights.Running
	if math.IsNaN(wRun) {
		wRun = 0.4
	}
	wQueue := weights.Queue
	if math.IsNaN(wQueue) {
		wQueue = 0.8
	}
	wPrefix := weights.PrefixCache
	if math.IsNaN(wPrefix) {
		wPrefix = 0.15
	}

	raw := make([]rawSample, 0, len(candidates))
	for _, rt := range candidates {
		m := rt.Metrics
		inflightTokens := math.Max(0, float64(rt.InflightTokens))
		// waiting / running（普罗按模型名聚合时为整个实例所有机器之和）、在途 Token 容量均按每台机器口径，
		// 评估该实例时乘以机器数（upstream.machineCount 或按 NPU target 去重主机数）。
		machines := 1
		if rt.Cfg != nil {
			if n := config.EffectiveMachineCount(rt.Cfg); n > 1 {
				machines = n
			}
		}
		capacityEff := math.Max(1, capacity*float64(machines))
		kv := normPercent(m["kvCache"], now, staleAfterMs)
		waiting := nonNegativeFresh(m["waiting"], now, staleAfterMs)
		running := nonNegativeFresh(m["running"], now, staleAfterMs)
		npu := normPercent(m["npuUtil"], now, staleAfterMs)
		hbm := normPercent(m["npuHbm"], now, staleAfterMs)
		var temp *float64
		if IsFresh(m["npuTemp"], now, staleAfterMs) {
			v := *m["npuTemp"].Value
			temp = &v
		}
		prefixHit := normPercent(m["prefixCacheHit"], now, staleAfterMs)
		var queueNorm *float64
		if queueInfo != nil {
			if qi, ok := queueInfo[rt.ID]; ok {
				qLimit := qi.Limit
				if qLimit < 1 {
					qLimit = 1
				}
				q := float64(qi.Queued)
				if q < 0 {
					q = 0
				}
				active := float64(qi.Active)
				if active < 0 {
					active = 0
				}
				// Pool pressure: (active+queued)/(limit+queued). A fully busy pool with no waiter
				// still scores 1.0 so new requests prefer another healthy upstream instead of queueing.
				norm := util.Clamp((active+q)/(float64(qLimit)+q), 0, 1)
				queueNorm = &norm
			}
		}
		var latencyMs *float64
		if rt.Counters.DurationCount > 0 {
			v := float64(rt.Counters.DurationSumMs) / float64(rt.Counters.DurationCount)
			latencyMs = &v
		}
		var routeCost *float64
		if rt.Cfg != nil && (rt.Cfg.InputCostPer1M > 0 || rt.Cfg.OutputCostPer1M > 0) {
			promptEst := float64(promptTokens)
			if promptEst < 0 {
				promptEst = 0
			}
			c := promptEst/1e6*rt.Cfg.InputCostPer1M + 256.0/1e6*rt.Cfg.OutputCostPer1M
			routeCost = &c
		}
		raw = append(raw, rawSample{
			rt:             rt,
			machines:       machines,
			latencyMs:      latencyMs,
			costUSD:        routeCost,
			kv:             kv,
			waiting:        waiting,
			running:        running,
			npuUtil:        npu,
			hbm:            hbm,
			temp:           temp,
			prefixHit:      prefixHit,
			queueNorm:      queueNorm,
			inflightNorm:   util.Clamp(inflightTokens/capacityEff, 0, 1),
			inflightTokens: inflightTokens,
		})
	}
	meanKv := meanOf(raw, func(s rawSample) *float64 { return s.kv })
	meanWaiting := meanOf(raw, func(s rawSample) *float64 { return s.waiting })
	meanRunning := meanOf(raw, func(s rawSample) *float64 { return s.running })
	meanNpu := meanOf(raw, func(s rawSample) *float64 { return s.npuUtil })
	meanHbm := meanOf(raw, func(s rawSample) *float64 { return s.hbm })
	meanTemp := meanOf(raw, func(s rawSample) *float64 { return s.temp })
	smart := sched.SmartRouting
	maxLatency, maxCost := 0.0, 0.0
	for _, x := range raw {
		if x.latencyMs != nil && *x.latencyMs > maxLatency {
			maxLatency = *x.latencyMs
		}
		if x.costUSD != nil && *x.costUSD > maxCost {
			maxCost = *x.costUSD
		}
	}

	evals := make([]*Eval, 0, len(raw))
	for _, x := range raw {
		rt := x.rt
		kv := x.inflightNorm
		hasKv := true
		if x.kv != nil {
			kv = *x.kv
		} else if meanKv != nil {
			kv = *meanKv
		}
		waiting := 0.0
		if x.waiting != nil {
			waiting = *x.waiting
		} else if meanWaiting != nil {
			waiting = *meanWaiting
		}
		hasRunning := false
		running := 0.0
		if x.running != nil {
			running = *x.running
			hasRunning = true
		} else if meanRunning != nil {
			running = *meanRunning
			hasRunning = true
		}
		var npuPtr, hbmPtr, tempPtr *float64
		if x.npuUtil != nil {
			npuPtr = x.npuUtil
		} else if meanNpu != nil {
			npuPtr = meanNpu
		}
		if x.hbm != nil {
			hbmPtr = x.hbm
		} else if meanHbm != nil {
			hbmPtr = meanHbm
		}
		if x.temp != nil {
			tempPtr = x.temp
		} else if meanTemp != nil {
			tempPtr = meanTemp
		}
		var tempPenalty *float64
		if tempPtr != nil {
			v := util.Clamp((*tempPtr-tempWarn)/tempSpan, 0, 1)
			tempPenalty = &v
		}
		// 满值按每台机器口径 × 机器数归一化（waiting 4 / running 32）
		waitingNorm := util.Clamp(waiting/math.Max(1, fsWait*float64(x.machines)), 0, 1)
		runningNorm := 0.0
		if hasRunning {
			runningNorm = util.Clamp(running/math.Max(1, fsRun*float64(x.machines)), 0, 1)
		}
		breakdown := map[string]float64{
			"kvCache":     weights.KvCache * kv,
			"waiting":     wWait * waitingNorm,
			"running":     0,
			"npuUtil":     0,
			"npuHbm":      0,
			"npuTemp":     0,
			"inflight":    weights.Inflight * x.inflightNorm,
			"queue":       0,
			"prefixCache": 0,
			"latency":     0,
			"cost":        0,
			"slo":         0,
		}
		if smart.LatencyWeight > 0 && x.latencyMs != nil && maxLatency > 0 {
			breakdown["latency"] = smart.LatencyWeight * (*x.latencyMs / maxLatency)
		}
		if smart.CostWeight > 0 && x.costUSD != nil && maxCost > 0 {
			breakdown["cost"] = smart.CostWeight * (*x.costUSD / maxCost)
		}
		if x.queueNorm != nil {
			// Dynamic-pool queue depth relative to concurrent slot limit: queued/(queued+limit).
			breakdown["queue"] = wQueue * *x.queueNorm
		}
		if x.prefixHit != nil {
			// Higher engine prefix-cache hit rate is better: penalty = weight × (1 - hitRate).
			breakdown["prefixCache"] = wPrefix * (1 - *x.prefixHit)
		}
		if hasRunning {
			breakdown["running"] = wRun * runningNorm
		}
		if npuPtr != nil {
			breakdown["npuUtil"] = weights.NpuUtil * *npuPtr
		}
		if hbmPtr != nil {
			breakdown["npuHbm"] = weights.NpuHbm * *hbmPtr
		}
		if tempPenalty != nil {
			breakdown["npuTemp"] = weights.NpuTemp * *tempPenalty
		}
		weight := 1.0
		if rt.Cfg != nil && rt.Cfg.Weight > 0 {
			weight = rt.Cfg.Weight
		}
		autoWeight := weight
		avgLatency := 0.0
		if x.latencyMs != nil {
			avgLatency = *x.latencyMs
		}
		if rt.Cfg != nil && rt.Cfg.LatencySloMs > 0 && x.latencyMs != nil {
			minSamples := int(smart.SloMinSamples)
			if minSamples < 1 {
				minSamples = 3
			}
			if rt.Counters.DurationCount >= int64(minSamples) {
				ratio := *x.latencyMs / rt.Cfg.LatencySloMs
				if smart.SloAutoWeight && ratio > 0 {
					factor := 1.0 / ratio
					if factor > 2.0 {
						factor = 2.0
					}
					if factor < 0.25 {
						factor = 0.25
					}
					autoWeight = weight * factor
				}
				if smart.SloWeight > 0 && ratio > 1 {
					excess := util.Clamp(ratio-1, 0, 1)
					breakdown["slo"] = smart.SloWeight * excess
				}
			}
		}
		rawScore := breakdown["kvCache"] + breakdown["waiting"] + breakdown["running"] +
			breakdown["npuUtil"] + breakdown["npuHbm"] + breakdown["npuTemp"] + breakdown["inflight"] +
			breakdown["queue"] + breakdown["prefixCache"] + breakdown["latency"] + breakdown["cost"] + breakdown["slo"]
		if autoWeight <= 0 {
			autoWeight = weight
		}
		score := rawScore / autoWeight

		reasons := []string{}
		if x.kv != nil && *x.kv*100 >= th.KvCache {
			reasons = append(reasons, "kvCache")
		}
		if x.waiting != nil && *x.waiting > th.Waiting*float64(x.machines) {
			reasons = append(reasons, "waiting")
		}
		if x.npuUtil != nil && *x.npuUtil*100 >= th.NpuUtil {
			reasons = append(reasons, "npuUtil")
		}
		if x.hbm != nil && *x.hbm*100 >= th.NpuHbm {
			reasons = append(reasons, "npuHbm")
		}
		if x.temp != nil && *x.temp >= th.NpuTemp {
			reasons = append(reasons, "npuTemp")
		}
		eff := map[string]float64{
			"kvCache": kv, "waiting": waiting, "waitingNorm": waitingNorm,
			"running": running, "runningNorm": runningNorm,
			"inflight": x.inflightNorm, "inflightTokens": x.inflightTokens,
		}
		hasEff := map[string]bool{
			"kvCache": true, "waiting": true, "waitingNorm": true,
			"running": hasRunning, "runningNorm": hasRunning,
			"inflight": true, "inflightTokens": true,
		}
		if x.queueNorm != nil {
			eff["queueNorm"] = *x.queueNorm
			hasEff["queueNorm"] = true
		}
		if x.prefixHit != nil {
			eff["prefixCacheHit"] = *x.prefixHit
			hasEff["prefixCacheHit"] = true
		}
		if npuPtr != nil {
			eff["npuUtil"] = *npuPtr
			hasEff["npuUtil"] = true
		}
		if hbmPtr != nil {
			eff["npuHbm"] = *hbmPtr
			hasEff["npuHbm"] = true
		}
		if tempPtr != nil {
			eff["temp"] = *tempPtr
			hasEff["temp"] = true
		}
		if tempPenalty != nil {
			eff["tempPenalty"] = *tempPenalty
			hasEff["tempPenalty"] = true
		} else {
			eff["tempPenalty"] = 0
			hasEff["tempPenalty"] = true
		}
		fresh := map[string]bool{
			"kvCache":        x.kv != nil,
			"waiting":        x.waiting != nil,
			"running":        x.running != nil,
			"npuUtil":        x.npuUtil != nil,
			"npuHbm":         x.hbm != nil,
			"npuTemp":        x.temp != nil,
			"prefixCacheHit": x.prefixHit != nil,
			"queue":          x.queueNorm != nil,
		}
		_ = hasKv
		evals = append(evals, &Eval{
			RT:              rt,
			Score:           score,
			RawScore:        rawScore,
			Weight:          weight,
			AutoWeight:      autoWeight,
			AvgLatencyMs:    avgLatency,
			Breakdown:       breakdown,
			Effective:       eff,
			HasEffective:    hasEff,
			Fresh:           fresh,
			Overloaded:      len(reasons) > 0,
			OverloadReasons: reasons,
			Cooling:         now < rt.CooldownUntil,
		})
	}
	return evals
}

// SelectOptions 选择候选实例参数。
type SelectOptions struct {
	Candidates           []*Runtime
	ReqTokens            int
	Scheduler            config.SchedulerConfig
	Now                  int64
	StaleAfterMs         float64
	RR                   uint64
	LongContextThreshold *float64
	AffinityID           string
	// PrefixID is a soft prefix-cache hint (upstream ID from the prefix routing table).
	PrefixID string
	// QueueInfo carries gateway dynamic-pool queue depths for queue-aware selection.
	QueueInfo map[string]QueueSample
	// CandidateTier optionally assigns candidates to fallback tiers; only the lowest tier present is considered.
	CandidateTier map[string]int
}

// Selection 选择结果。
type Selection struct {
	RT              *Runtime
	Score           float64
	RawScore        float64
	Weight          float64
	Breakdown       map[string]float64
	Effective       map[string]float64
	Fresh           map[string]bool
	Overloaded      bool
	OverloadReasons []string
	Cooling         bool
	LongContext     bool
	Reason          string
	PoolKind        string
	Affinity        bool
	PrefixCache     bool
}

// SelectUpstream 选择上游实例。
func SelectUpstream(opts SelectOptions) *Selection {
	if len(opts.Candidates) == 0 {
		return nil
	}
	candidates := opts.Candidates
	if len(opts.CandidateTier) > 0 {
		minTier := int(^uint(0) >> 1)
		for _, rt := range candidates {
			t := 0
			if v, ok := opts.CandidateTier[rt.ID]; ok {
				t = v
			}
			if t < minTier {
				minTier = t
			}
		}
		filtered := make([]*Runtime, 0, len(candidates))
		for _, rt := range candidates {
			t := 0
			if v, ok := opts.CandidateTier[rt.ID]; ok {
				t = v
			}
			if t == minTier {
				filtered = append(filtered, rt)
			}
		}
		candidates = filtered
	}
	if len(candidates) == 0 {
		return nil
	}
	evals := evaluateCandidatesWithPrompt(candidates, opts.Scheduler, opts.Now, opts.StaleAfterMs, opts.QueueInfo, opts.ReqTokens)
	n := len(evals)
	longThreshold := opts.Scheduler.LongContextThreshold
	if opts.LongContextThreshold != nil {
		longThreshold = *opts.LongContextThreshold
	}
	longContext := longThreshold > 0 && float64(opts.ReqTokens) >= longThreshold
	startIdx := int(opts.RR % uint64(n))
	dist := func(e *Eval) int {
		idx := 0
		for i, x := range evals {
			if x == e {
				idx = i
				break
			}
		}
		return (idx - startIdx + n) % n
	}
	prefixBonus := 0.0
	if opts.PrefixID != "" {
		prefixBonus = opts.Scheduler.PrefixCache.Weight
		if math.IsNaN(prefixBonus) || prefixBonus < 0 {
			prefixBonus = 0
		}
	}
	// Soft prefix-cache preference only applies to healthy (ready) candidates; overloaded/cooling
	// instances are never kept sticky by the prefix hint.
	adjScore := func(e *Eval) float64 {
		if prefixBonus > 0 && opts.PrefixID != "" && e.RT.ID == opts.PrefixID && !e.Overloaded && !e.Cooling {
			return e.Score - prefixBonus
		}
		return e.Score
	}
	less := func(a, b *Eval) bool {
		if longContext {
			akv := a.Effective["kvCache"]
			bkv := b.Effective["kvCache"]
			if akv != bkv {
				return akv < bkv
			}
		}
		as, bs := adjScore(a), adjScore(b)
		if as != bs {
			return as < bs
		}
		if a.Score != b.Score {
			return a.Score < b.Score
		}
		return dist(a) < dist(b)
	}
	var ready, nonCooling, all []*Eval
	for _, e := range evals {
		all = append(all, e)
		if !e.Cooling {
			nonCooling = append(nonCooling, e)
			if !e.Overloaded {
				ready = append(ready, e)
			}
		}
	}
	var affinityHit *Eval
	if opts.AffinityID != "" {
		// 会话亲和：绑定的实例仍可用（未过载、未冷却）时保持粘性，不再按分数/长上下文重排
		for _, e := range ready {
			if e.RT.ID == opts.AffinityID {
				affinityHit = e
				break
			}
		}
	}
	pool := all
	poolKind := "all-cooling"
	var chosen *Eval
	if affinityHit != nil {
		poolKind = "ready"
		chosen = affinityHit
	} else {
		if len(ready) > 0 {
			pool = ready
			poolKind = "ready"
		} else if len(nonCooling) > 0 {
			pool = nonCooling
			poolKind = "overloaded"
		}
		// 简单插入排序，保持稳定性；池子很小
		sorted := make([]*Eval, len(pool))
		copy(sorted, pool)
		for i := 1; i < len(sorted); i++ {
			for j := i; j > 0 && less(sorted[j], sorted[j-1]); j-- {
				sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
			}
		}
		chosen = sorted[0]
	}
	prefixChosen := prefixBonus > 0 && opts.PrefixID != "" && chosen.RT.ID == opts.PrefixID && !chosen.Overloaded && !chosen.Cooling && affinityHit == nil
	var reason string
	if n == 1 {
		reason = "only"
	} else if affinityHit != nil {
		reason = "affinity"
	} else if prefixChosen {
		reason = "prefix-cache"
	} else if longContext {
		switch poolKind {
		case "ready":
			reason = "long-context"
		case "overloaded":
			reason = "long-context-overloaded"
		default:
			reason = "long-context-cooling"
		}
	} else {
		switch poolKind {
		case "ready":
			reason = "score"
		case "overloaded":
			reason = "overloaded"
		default:
			reason = "all-cooling"
		}
	}
	return &Selection{
		RT: chosen.RT, Score: chosen.Score, RawScore: chosen.RawScore, Weight: chosen.Weight,
		Breakdown: chosen.Breakdown, Effective: chosen.Effective, Fresh: chosen.Fresh,
		Overloaded: chosen.Overloaded, OverloadReasons: chosen.OverloadReasons,
		Cooling: chosen.Cooling, LongContext: longContext, Reason: reason, PoolKind: poolKind,
		Affinity: affinityHit != nil, PrefixCache: prefixChosen,
	}
}

// Scheduler 带轮询序号的选择器。
type Scheduler struct {
	rr atomic.Uint64
}

func (s *Scheduler) Select(opts SelectOptions) *Selection {
	rr := s.rr.Add(1) - 1
	if rr >= 1000000007 {
		s.rr.Store(1)
	}
	opts.RR = rr
	return SelectUpstream(opts)
}
