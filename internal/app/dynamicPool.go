package app

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

// PoolError 动态连接池排队/取消错误。
type PoolError struct {
	Code       string
	Message    string
	HTTPStatus int
}

func (e *PoolError) Error() string { return e.Message }

type poolLimitInfo struct {
	max          int
	min          int
	overloadCap  int
	proxyMax     int
	machines     int
	perMachine   bool
	initial      int
	recoveryStep int
	maxQueue     int
}

func poolMachineCount(up *config.Upstream) int {
	return config.EffectiveMachineCount(up)
}

// poolLimitsWithMachines 按机器数计算有效限制：perMachine=true（默认）时配置值是
// 「每台机器」的值并乘以机器数（例如每台 30 并发：8 台=240、4 台=120）；perMachine=false 时不缩放。
func poolLimitsWithMachines(cfg *config.Config, machineCount int) poolLimitInfo {
	if cfg == nil {
		return poolLimitInfo{max: 1, min: 1, machines: 1}
	}
	dp := cfg.DynamicPool
	proxyMax := 500
	if !math.IsNaN(cfg.Proxy.MaxSocketsPerHost) && cfg.Proxy.MaxSocketsPerHost >= 1 {
		proxyMax = int(math.Trunc(cfg.Proxy.MaxSocketsPerHost))
	}
	if proxyMax < 1 {
		proxyMax = 1
	}
	perMachine := dp.PerMachine
	machines := 1
	if perMachine && machineCount > 1 {
		machines = machineCount
	}
	if machines < 1 {
		machines = 1
	}
	scale := func(v float64) int {
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return 0
		}
		return int(math.Trunc(v)) * machines
	}
	configuredMax := proxyMax
	if !math.IsNaN(dp.MaxConcurrency) && dp.MaxConcurrency > 0 {
		configuredMax = int(math.Trunc(dp.MaxConcurrency)) * machines
	}
	max := configuredMax
	if max > proxyMax {
		max = proxyMax
	}
	if max < 1 {
		max = 1
	}
	minRaw := 1
	if !math.IsNaN(dp.MinConcurrency) && dp.MinConcurrency > 1 {
		minRaw = int(math.Trunc(dp.MinConcurrency))
	}
	min := minRaw * machines
	if min < 1 {
		min = 1
	}
	if min > max {
		min = max
	}
	overloadCap := scale(dp.OverloadConcurrency)
	if overloadCap > min {
		overloadCap = min
	}
	initial := 0
	if !math.IsNaN(dp.InitialConcurrency) && dp.InitialConcurrency > 0 {
		initial = int(math.Trunc(dp.InitialConcurrency)) * machines
	}
	recoveryStep := scale(dp.RecoveryStep)
	maxQueue := scale(dp.MaxQueue)
	return poolLimitInfo{
		max: max, min: min, overloadCap: overloadCap, proxyMax: proxyMax,
		machines: machines, perMachine: perMachine, initial: initial,
		recoveryStep: recoveryStep, maxQueue: maxQueue,
	}
}

// poolLimits 返回不考虑实例机器数的基准限制（machines=1）；兼容旧调用/单元测试。
func poolLimits(cfg *config.Config) poolLimitInfo {
	return poolLimitsWithMachines(cfg, 1)
}

func poolLimitsForUpstream(cfg *config.Config, up *config.Upstream) poolLimitInfo {
	if cfg == nil {
		return poolLimitInfo{max: 1, min: 1, machines: 1}
	}
	if !cfg.DynamicPool.PerMachine {
		return poolLimitsWithMachines(cfg, 1)
	}
	return poolLimitsWithMachines(cfg, poolMachineCount(up))
}

func poolLimitsForRuntime(cfg *config.Config, rt *scheduler.Runtime) poolLimitInfo {
	if rt == nil {
		return poolLimits(cfg)
	}
	return poolLimitsForUpstream(cfg, rt.Cfg)
}

func poolLimitsForID(cfg *config.Config, id string) poolLimitInfo {
	if cfg == nil {
		return poolLimitInfo{max: 1, min: 1, machines: 1}
	}
	for i := range cfg.Upstreams {
		if cfg.Upstreams[i].ID == id {
			return poolLimitsForUpstream(cfg, &cfg.Upstreams[i])
		}
	}
	return poolLimitsWithMachines(cfg, 1)
}

type poolHealth struct {
	max         int
	min         int
	overloadCap int
	overloaded  bool
	cooling     bool
	pressure    float64
	maxRatio    float64
	cap         int
}

func vipPoolOptions(cfg *config.Config) (priority bool, reserve int) {
	if cfg == nil {
		return false, 0
	}
	v := cfg.VIP
	// 没有配置任何 VIP token（或 VIP/连接池优先级关闭）时视为无 VIP：
	// 不预留 VIP 槽位，整个动态连接池有效上限都归普通用户使用。
	priority = v.Enabled && v.PoolPriority && len(v.Tokens) > 0
	if !math.IsNaN(v.PoolReserve) && v.PoolReserve > 0 {
		reserve = int(math.Trunc(v.PoolReserve))
	}
	return priority, reserve
}

// ComputePoolHealthCap 根据实时指标计算实例的健康并发上限（healthCap）：
//   - 故障冷却 / 任一指标越过过载门限 → overloadConcurrency
//   - 指标处于压力区间（ratio 从 pressureStart 到 1）→ 并发上限从 max 线性降到 min
//   - 指标缺失或未启用 metricPressure → max
func ComputePoolHealthCap(rt *scheduler.Runtime, cfg *config.Config, now int64) poolHealth {
	lim := poolLimitsForRuntime(cfg, rt)
	base := poolHealth{max: lim.max, min: lim.min, overloadCap: lim.overloadCap, cap: lim.max}
	if rt == nil || cfg == nil {
		return base
	}
	th := cfg.Scheduler.Thresholds
	stale := cfg.Collector.StaleAfterMs
	if stale <= 0 || math.IsNaN(stale) {
		stale = 10000
	}
	fresh := func(k string) bool {
		if rt.Metrics == nil {
			return false
		}
		return scheduler.IsFresh(rt.Metrics[k], now, stale)
	}
	val := func(k string) float64 {
		if rt.Metrics == nil {
			return 0
		}
		m := rt.Metrics[k]
		if m == nil || m.Value == nil {
			return 0
		}
		return *m.Value
	}
	cooling := now < rt.CooldownUntil
	// vLLM waiting/running（普罗按模型名聚合时为整个实例所有机器之和）、在途 Token 容量按「每台机器」
	// 口径配置，评估该实例时乘以机器数；与调度器 EvaluateCandidates 保持一致。
	machines := config.EffectiveMachineCount(rt.Cfg)
	waitThreshold := th.Waiting * float64(machines)
	runFull := cfg.Scheduler.FullScale.Running * float64(machines)
	overloaded := false
	if fresh("kvCache") && val("kvCache") >= th.KvCache {
		overloaded = true
	}
	if fresh("waiting") && val("waiting") > waitThreshold {
		overloaded = true
	}
	if fresh("npuUtil") && val("npuUtil") >= th.NpuUtil {
		overloaded = true
	}
	if fresh("npuHbm") && val("npuHbm") >= th.NpuHbm {
		overloaded = true
	}
	if fresh("npuTemp") && val("npuTemp") >= th.NpuTemp {
		overloaded = true
	}
	if cooling || overloaded {
		h := base
		h.cap = lim.overloadCap
		h.overloaded = overloaded
		h.cooling = cooling
		h.pressure = 1
		h.maxRatio = 1
		return h
	}
	dp := cfg.DynamicPool
	if !dp.MetricPressure {
		return base
	}
	ratios := []float64{}
	if fresh("kvCache") && th.KvCache > 0 {
		ratios = append(ratios, val("kvCache")/th.KvCache)
	}
	if fresh("waiting") && waitThreshold > 0 {
		ratios = append(ratios, val("waiting")/waitThreshold)
	}
	if fresh("npuUtil") && th.NpuUtil > 0 {
		ratios = append(ratios, val("npuUtil")/th.NpuUtil)
	}
	if fresh("npuHbm") && th.NpuHbm > 0 {
		ratios = append(ratios, val("npuHbm")/th.NpuHbm)
	}
	if fresh("npuTemp") && th.NpuTemp > 0 {
		ratios = append(ratios, val("npuTemp")/th.NpuTemp)
	}
	if fresh("running") && runFull > 0 {
		ratios = append(ratios, val("running")/runFull)
	}
	tokenCap := cfg.Scheduler.InflightTokenCapacity * float64(machines)
	if tokenCap > 0 && rt.InflightTokens > 0 {
		ratios = append(ratios, float64(rt.InflightTokens)/tokenCap)
	}
	if len(ratios) == 0 {
		return base
	}
	maxRatio := ratios[0]
	for _, r := range ratios[1:] {
		if r > maxRatio {
			maxRatio = r
		}
	}
	start := dp.PressureStart
	if start == 0 || math.IsNaN(start) {
		start = 0.6
	}
	start = util.Clamp(start, 0, 0.95)
	pressure := 0.0
	if maxRatio > start {
		pressure = util.Clamp((maxRatio-start)/math.Max(0.0001, 1-start), 0, 1)
	}
	cap := int(math.Round(float64(lim.max) - float64(lim.max-lim.min)*pressure))
	if cap < lim.min {
		cap = lim.min
	}
	h := base
	h.cap = cap
	h.pressure = pressure
	h.maxRatio = maxRatio
	return h
}

type poolWaiter struct {
	ready    chan struct{}
	granted  bool
	canceled bool
	vip      bool
	low      bool
	model    string
	release  func()
	err      *PoolError
}

type poolState struct {
	initialized        bool
	limit              int
	lastAdjustAt       int64
	active             int
	vipActive          int
	lowActive          int
	waiters            []*poolWaiter
	vipWaiters         []*poolWaiter
	lowWaiters         []*poolWaiter
	effectiveLimit     int
	healthCap          int
	lastDecreaseAt     int64
	lastDecreaseReason string
}

// DynamicPool 每实例自适应并发上限 + FIFO 排队等待。
type DynamicPool struct {
	gw         *Gateway
	mu         sync.Mutex
	states     map[string]*poolState
	drainTimer *time.Timer
	drainGen   int
	closed     bool
}

func NewDynamicPool(gw *Gateway) *DynamicPool {
	return &DynamicPool{gw: gw, states: map[string]*poolState{}}
}

func (p *DynamicPool) computeHealth(rt *scheduler.Runtime, cfg *config.Config, now int64) poolHealth {
	if rt == nil || cfg == nil {
		return ComputePoolHealthCap(rt, cfg, now)
	}
	p.gw.mu.RLock()
	h := ComputePoolHealthCap(rt, cfg, now)
	p.gw.mu.RUnlock()
	return h
}

func (p *DynamicPool) ensureStateLocked(id string, cfg *config.Config, now int64) *poolState {
	lim := poolLimitsForID(cfg, id)
	st := p.states[id]
	if st == nil {
		st = &poolState{limit: lim.max, effectiveLimit: lim.max, healthCap: lim.max, lastAdjustAt: now}
		p.states[id] = st
	}
	if !st.initialized {
		initial := lim.max
		if lim.initial > 0 {
			initial = lim.initial
		}
		if initial < lim.min {
			initial = lim.min
		}
		if initial > lim.max {
			initial = lim.max
		}
		st.limit = initial
		st.initialized = true
		st.lastAdjustAt = now
	}
	return st
}

func (p *DynamicPool) effectiveLocked(st *poolState, cfg *config.Config, h poolHealth, lim poolLimitInfo, now int64) int {
	dp := cfg.DynamicPool
	if st.limit > lim.max {
		st.limit = lim.max
	}
	if st.limit < h.min {
		st.limit = h.min
	}
	if st.limit < lim.max {
		step := lim.recoveryStep
		if step <= 0 {
			step = int(math.Ceil(float64(lim.max) * 0.1))
			if step < 1 {
				step = 1
			}
		}
		interval := int64(2000)
		if !math.IsNaN(dp.RecoveryIntervalMs) && dp.RecoveryIntervalMs >= 100 {
			interval = int64(dp.RecoveryIntervalMs)
		}
		intervals := (now - st.lastAdjustAt) / interval
		if intervals > 0 {
			st.limit += int(intervals) * step
			if st.limit > lim.max {
				st.limit = lim.max
			}
			st.lastAdjustAt += intervals * interval
			if st.limit >= lim.max {
				st.lastAdjustAt = now
			}
		}
	}
	eff := st.limit
	if h.cap < eff {
		eff = h.cap
	}
	if lim.max < eff {
		eff = lim.max
	}
	if eff < 0 {
		eff = 0
	}
	st.effectiveLimit = eff
	st.healthCap = h.cap
	return eff
}

func (p *DynamicPool) vipCap(eff int, cfg *config.Config) int {
	priority, reserve := vipPoolOptions(cfg)
	if !priority || reserve <= 0 {
		return eff
	}
	lim := poolLimits(cfg)
	cap := eff + reserve
	if cap > lim.proxyMax {
		cap = lim.proxyMax
	}
	if cap < eff {
		cap = eff
	}
	return cap
}

func (p *DynamicPool) makeRelease(id string, vip, low bool) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			st := p.states[id]
			if st == nil {
				p.mu.Unlock()
				return
			}
			if st.active > 0 {
				st.active--
			}
			if vip && st.vipActive > 0 {
				st.vipActive--
			}
			if low && st.lowActive > 0 {
				st.lowActive--
			}
			hasWaiters := (len(st.waiters) > 0 || len(st.vipWaiters) > 0 || len(st.lowWaiters) > 0) && !p.closed
			p.mu.Unlock()
			if hasWaiters {
				p.tryDrain(id)
			}
		})
	}
}

func (p *DynamicPool) grantLocked(id string, st *poolState, eff int, vipCap int, vipReserve int) {
	// 三级优先级：VIP > 普通 > 低优先级 IP。
	//  - 普通容量保护：普通请求最多使用 eff 个槽位；普通排队时 VIP 只使用额外预留槽位（最多 vipReserve）；
	//  - 没有普通排队时 VIP 可工作守恒地使用总容量 vipCap（eff+vipReserve）内的剩余槽位；
	//  - 低优先级只在没有普通/VIP 排队且 active < eff 时放行（只使用普通空闲容量，不占用 VIP 预留槽位）。
	nextNormal := func() *poolWaiter {
		for len(st.waiters) > 0 {
			w := st.waiters[0]
			st.waiters = st.waiters[1:]
			if !w.canceled {
				return w
			}
		}
		st.waiters = nil
		return nil
	}
	nextVip := func() *poolWaiter {
		for len(st.vipWaiters) > 0 {
			w := st.vipWaiters[0]
			st.vipWaiters = st.vipWaiters[1:]
			if !w.canceled {
				return w
			}
		}
		st.vipWaiters = nil
		return nil
	}
	nextLow := func() *poolWaiter {
		for len(st.lowWaiters) > 0 {
			w := st.lowWaiters[0]
			st.lowWaiters = st.lowWaiters[1:]
			if !w.canceled {
				return w
			}
		}
		st.lowWaiters = nil
		return nil
	}
	grant := func(w *poolWaiter, vip, low bool) {
		w.granted = true
		st.active++
		if vip {
			st.vipActive++
		}
		if low {
			st.lowActive++
		}
		w.release = p.makeRelease(id, vip, low)
		close(w.ready)
	}
	for guard := 0; guard < 100000; guard++ {
		normalActive := st.active - st.vipActive - st.lowActive
		normalWaiting := len(st.waiters) > 0
		vipWaiting := len(st.vipWaiters) > 0
		lowWaiting := len(st.lowWaiters) > 0
		if !normalWaiting && !vipWaiting && !lowWaiting {
			break
		}
		if normalWaiting {
			if vipWaiting && st.vipActive < vipReserve && st.active < vipCap {
				if w := nextVip(); w != nil {
					grant(w, true, false)
					continue
				}
				continue
			}
			if normalActive < eff && st.active < vipCap {
				if w := nextNormal(); w != nil {
					grant(w, false, false)
					continue
				}
				continue
			}
			break
		}
		if vipWaiting {
			if st.active < vipCap {
				if w := nextVip(); w != nil {
					grant(w, true, false)
					continue
				}
				continue
			}
			break
		}
		if lowWaiting {
			if st.active < eff {
				if w := nextLow(); w != nil {
					grant(w, false, true)
					continue
				}
				continue
			}
			break
		}
		break
	}
	if len(st.vipWaiters) == 0 {
		st.vipWaiters = nil
	}
	if len(st.waiters) == 0 {
		st.waiters = nil
	}
	if len(st.lowWaiters) == 0 {
		st.lowWaiters = nil
	}
}

func (p *DynamicPool) tryDrain(id string) {
	g := p.gw
	g.mu.RLock()
	cfg := g.cfg
	rt := g.runtimes[id]
	ok := cfg != nil && cfg.DynamicPool.Enabled && rt != nil
	var h poolHealth
	now := time.Now().UnixMilli()
	if ok {
		h = ComputePoolHealthCap(rt, cfg, now)
	}
	g.mu.RUnlock()
	if !ok {
		return
	}
	now = time.Now().UnixMilli()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	st := p.states[id]
	if st == nil || (len(st.waiters) == 0 && len(st.vipWaiters) == 0 && len(st.lowWaiters) == 0) {
		return
	}
	lim := poolLimitsForID(cfg, id)
	eff := p.effectiveLocked(st, cfg, h, lim, now)
	priority, reserve := vipPoolOptions(cfg)
	if !priority {
		reserve = 0
	}
	p.grantLocked(id, st, eff, p.vipCap(eff, cfg), reserve)
}

func (p *DynamicPool) stopDrainTimerLocked() {
	if p.drainTimer != nil {
		p.drainTimer.Stop()
		p.drainTimer = nil
	}
	p.drainGen++
}

func (p *DynamicPool) ensureDrainTimerLocked() {
	if p.closed || p.drainTimer != nil {
		return
	}
	any := false
	for _, st := range p.states {
		if len(st.waiters) > 0 || len(st.vipWaiters) > 0 || len(st.lowWaiters) > 0 {
			any = true
			break
		}
	}
	if !any {
		return
	}
	p.drainGen++
	gen := p.drainGen
	p.drainTimer = time.AfterFunc(200*time.Millisecond, func() { p.onDrainTick(gen) })
}

func (p *DynamicPool) onDrainTick(gen int) {
	p.mu.Lock()
	if p.closed || gen != p.drainGen || p.drainTimer == nil {
		p.mu.Unlock()
		return
	}
	p.drainTimer = nil
	ids := make([]string, 0)
	for id, st := range p.states {
		if len(st.waiters) > 0 || len(st.vipWaiters) > 0 || len(st.lowWaiters) > 0 {
			ids = append(ids, id)
		}
	}
	p.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	type item struct {
		id string
		rt *scheduler.Runtime
		h  poolHealth
	}
	items := make([]item, 0, len(ids))
	g := p.gw
	g.mu.RLock()
	cfg := g.cfg
	enabled := cfg != nil && cfg.DynamicPool.Enabled
	now := time.Now().UnixMilli()
	for _, id := range ids {
		it := item{id: id}
		if enabled {
			rt := g.runtimes[id]
			it.rt = rt
			if rt != nil {
				it.h = ComputePoolHealthCap(rt, cfg, now)
			}
		}
		items = append(items, it)
	}
	g.mu.RUnlock()

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || !enabled || cfg == nil || !cfg.DynamicPool.Enabled {
		return
	}
	now = time.Now().UnixMilli()
	for _, it := range items {
		st := p.states[it.id]
		if st == nil || (len(st.waiters) == 0 && len(st.vipWaiters) == 0 && len(st.lowWaiters) == 0) {
			continue
		}
		if it.rt == nil {
			waiters := append(append([]*poolWaiter{}, st.waiters...), st.vipWaiters...)
			waiters = append(waiters, st.lowWaiters...)
			st.waiters = nil
			st.vipWaiters = nil
			st.lowWaiters = nil
			for _, w := range waiters {
				if w.canceled {
					continue
				}
				w.granted = true
				w.err = &PoolError{Code: "queue_full", Message: fmt.Sprintf("实例「%s」已不存在", it.id), HTTPStatus: 503}
				close(w.ready)
			}
			continue
		}
		lim := poolLimitsForID(cfg, it.id)
		eff := p.effectiveLocked(st, cfg, it.h, lim, now)
		priority, reserve := vipPoolOptions(cfg)
		if !priority {
			reserve = 0
		}
		p.grantLocked(it.id, st, eff, p.vipCap(eff, cfg), reserve)
	}
	p.ensureDrainTimerLocked()
}

func (p *DynamicPool) cancelWaiter(id string, w *poolWaiter) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w.granted || w.canceled {
		return false
	}
	w.canceled = true
	st := p.states[id]
	if st != nil {
		queue := &st.waiters
		if w.vip {
			queue = &st.vipWaiters
		} else if w.low {
			queue = &st.lowWaiters
		}
		for i, x := range *queue {
			if x == w {
				*queue = append((*queue)[:i], (*queue)[i+1:]...)
				break
			}
		}
		if len(*queue) == 0 {
			*queue = nil
		}
	}
	return true
}

// Acquire 获取一个实例并发槽位；返回的 release 必须且只调用一次。
// 排队满/超时/取消/关闭时返回 *PoolError。
func (p *DynamicPool) Acquire(ctx context.Context, rt *scheduler.Runtime, cfg *config.Config) (func(), error) {
	return p.AcquirePriority(ctx, rt, cfg, false)
}

// AcquirePriority 与 Acquire 相同；vip=true 时按 config.vip 规则使用预留槽位与 VIP 优先队列。
func (p *DynamicPool) AcquirePriority(ctx context.Context, rt *scheduler.Runtime, cfg *config.Config, vip bool) (func(), error) {
	return p.AcquireWithPriority(ctx, rt, cfg, vip, false)
}

// AcquireWithPriority 获取一个实例并发槽位，支持三级优先级：VIP > 普通 > 低优先级 IP。
// vip=true 且配置了 VIP token 时使用 VIP 预留槽位与 VIP 队列；lowPriority=true 且非 VIP 时进入低优先级队列：
// 仅在没有普通/VIP 排队且 active < 普通有效上限 eff 时放行（不使用 VIP 预留槽位）。
func (p *DynamicPool) AcquireWithPriority(ctx context.Context, rt *scheduler.Runtime, cfg *config.Config, vip bool, lowPriority bool) (func(), error) {
	return p.AcquireWithModel(ctx, rt, cfg, "", vip, lowPriority)
}

// modelQueueLimit 解析模型路由上的排队上限覆盖值；返回 (limit, true) 表示已设置覆盖值。
func modelQueueLimit(cfg *config.Config, model string) (int, bool) {
	if cfg == nil || model == "" {
		return 0, false
	}
	for i := range cfg.Models {
		if cfg.Models[i].Name == model && cfg.Models[i].MaxQueue != nil {
			v := *cfg.Models[i].MaxQueue
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				return 0, true
			}
			return int(math.Trunc(v)), true
		}
	}
	return 0, false
}

// queueSpace 计算当前优先级队列是否已满：模型设置 maxQueue 时只统计该模型的等待数，否则统计整条队列。
func queueSpace(cfg *config.Config, model string, queue []*poolWaiter, globalMax int, machines int) (full bool, limit int, scoped bool) {
	if modelMax, ok := modelQueueLimit(cfg, model); ok {
		if cfg != nil && cfg.DynamicPool.PerMachine && machines > 1 {
			modelMax *= machines
		}
		used := 0
		for _, w := range queue {
			if w != nil && !w.canceled && w.model == model {
				used++
			}
		}
		return modelMax <= 0 || used >= modelMax, modelMax, true
	}
	return globalMax <= 0 || len(queue) >= globalMax, globalMax, false
}

// AcquireWithModel 与 AcquireWithPriority 相同，并带上请求模型名以应用模型路由上的 maxQueue 排队上限覆盖。
func (p *DynamicPool) AcquireWithModel(ctx context.Context, rt *scheduler.Runtime, cfg *config.Config, model string, vip bool, lowPriority bool) (func(), error) {
	if rt == nil || cfg == nil || !cfg.DynamicPool.Enabled {
		return func() {}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	abortedErr := func() *PoolError {
		return &PoolError{Code: "aborted", Message: "客户端提前断开", HTTPStatus: 499}
	}
	if ctx.Err() != nil {
		return nil, abortedErr()
	}
	now := time.Now().UnixMilli()
	h := p.computeHealth(rt, cfg, now)
	dp := cfg.DynamicPool
	rtName := ""
	if rt.Cfg != nil {
		rtName = rt.Cfg.Name
	}
	id := rt.ID
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, &PoolError{Code: "aborted", Message: "网关正在停止", HTTPStatus: 503}
	}
	lim := poolLimitsForID(cfg, id)
	st := p.ensureStateLocked(id, cfg, now)
	eff := p.effectiveLocked(st, cfg, h, lim, now)
	vipPriority, vipReserve := vipPoolOptions(cfg)
	isVip := vip && vipPriority
	isLow := lowPriority && !isVip
	if !vipPriority {
		vipReserve = 0
	}
	totalCap := p.vipCap(eff, cfg)
	normalActive := st.active - st.vipActive - st.lowActive
	maxQueue := lim.maxQueue
	modelName := strings.TrimSpace(model)
	modelPrefix := ""
	if isVip {
		// 普通排队时不抢普通名额：VIP 只使用预留槽位（vipReserve）与剩余总容量
		canAdmit := len(st.vipWaiters) == 0 && st.active < totalCap &&
			(len(st.waiters) == 0 || st.vipActive < vipReserve)
		if canAdmit {
			st.active++
			st.vipActive++
			p.mu.Unlock()
			return p.makeRelease(id, true, false), nil
		}
		if full, lim, scoped := queueSpace(cfg, modelName, st.vipWaiters, maxQueue, lim.machines); full {
			if scoped {
				modelPrefix = fmt.Sprintf("模型「%s」", modelName)
			}
			p.mu.Unlock()
			return nil, &PoolError{
				Code:       "queue_full",
				Message:    fmt.Sprintf("实例「%s」%sVIP 连接池排队已满（上限 %d，队列上限 %d）", rtName, modelPrefix, totalCap, lim),
				HTTPStatus: 503,
			}
		}
	} else if isLow {
		// 低优先级：只有无任何排队且 active < eff（普通空闲容量）时才立即放行；不使用 VIP 预留槽位
		if len(st.lowWaiters) == 0 && len(st.vipWaiters) == 0 && len(st.waiters) == 0 && st.active < eff {
			st.active++
			st.lowActive++
			p.mu.Unlock()
			return p.makeRelease(id, false, true), nil
		}
		if full, lim, scoped := queueSpace(cfg, modelName, st.lowWaiters, maxQueue, lim.machines); full {
			if scoped {
				modelPrefix = fmt.Sprintf("模型「%s」", modelName)
			}
			p.mu.Unlock()
			return nil, &PoolError{
				Code:       "queue_full",
				Message:    fmt.Sprintf("实例「%s」%s低优先级连接池排队已满（上限 %d，队列上限 %d）", rtName, modelPrefix, eff, lim),
				HTTPStatus: 503,
			}
		}
	} else if normalActive < eff && st.active < totalCap && len(st.vipWaiters) == 0 && len(st.waiters) == 0 {
		// 普通请求：可越过低优先级队列（低优先级让位），但不越过 VIP
		st.active++
		p.mu.Unlock()
		return p.makeRelease(id, false, false), nil
	} else if full, lim, scoped := queueSpace(cfg, modelName, st.waiters, maxQueue, lim.machines); full {
		if scoped {
			modelPrefix = fmt.Sprintf("模型「%s」", modelName)
		}
		p.mu.Unlock()
		return nil, &PoolError{
			Code:       "queue_full",
			Message:    fmt.Sprintf("实例「%s」%s连接池排队已满（上限 %d，队列上限 %d）", rtName, modelPrefix, eff, lim),
			HTTPStatus: 503,
		}
	}
	w := &poolWaiter{ready: make(chan struct{}), vip: isVip, low: isLow, model: modelName}
	if isVip {
		st.vipWaiters = append(st.vipWaiters, w)
	} else if isLow {
		st.lowWaiters = append(st.lowWaiters, w)
	} else {
		st.waiters = append(st.waiters, w)
	}
	p.ensureDrainTimerLocked()
	p.mu.Unlock()

	timeoutMs := 0
	if !math.IsNaN(dp.QueueTimeoutMs) && dp.QueueTimeoutMs > 0 {
		timeoutMs = int(math.Trunc(dp.QueueTimeoutMs))
	}
	var timer *time.Timer
	var timerC <-chan time.Time
	if timeoutMs > 0 {
		timer = time.NewTimer(time.Duration(timeoutMs) * time.Millisecond)
		defer timer.Stop()
		timerC = timer.C
	}
	queueCap := eff
	if isVip {
		queueCap = totalCap
	}
	timeoutErr := func() *PoolError {
		return &PoolError{
			Code:       "queue_timeout",
			Message:    fmt.Sprintf("实例「%s」连接池排队超时（%dms，上限 %d）", rtName, timeoutMs, queueCap),
			HTTPStatus: 504,
		}
	}
	waitResult := func() (func(), error) {
		<-w.ready
		if w.err != nil {
			return nil, w.err
		}
		return w.release, nil
	}
	select {
	case <-w.ready:
		if w.err != nil {
			return nil, w.err
		}
		return w.release, nil
	case <-timerC:
		if p.cancelWaiter(id, w) {
			return nil, timeoutErr()
		}
		return waitResult()
	case <-ctx.Done():
		if p.cancelWaiter(id, w) {
			return nil, abortedErr()
		}
		return waitResult()
	}
}

// OnFailure 记录一次上游失败/超时：下调自适应并发上限。
func (p *DynamicPool) OnFailure(rt *scheduler.Runtime) (int, int, bool) {
	if rt == nil {
		return 0, 0, false
	}
	cfg := p.gw.Config()
	if cfg == nil || !cfg.DynamicPool.Enabled {
		return 0, 0, false
	}
	now := time.Now().UnixMilli()
	lim := poolLimitsForRuntime(cfg, rt)
	factor := cfg.DynamicPool.DecreaseFactor
	if factor == 0 || math.IsNaN(factor) {
		factor = 0.5
	}
	factor = util.Clamp(factor, 0.1, 0.99)
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.ensureStateLocked(rt.ID, cfg, now)
	before := st.limit
	after := int(math.Floor(float64(st.limit) * factor))
	if after < lim.min {
		after = lim.min
	}
	if st.limit <= lim.min {
		after = lim.min
	}
	if after > lim.max {
		after = lim.max
	}
	st.limit = after
	st.lastAdjustAt = now
	st.lastDecreaseAt = now
	st.lastDecreaseReason = "upstream_failure"
	return before, after, before != after
}

func disabledPoolStats() map[string]any {
	return map[string]any{
		"enabled": false, "active": 0, "limit": 0, "adaptiveLimit": 0, "healthCap": 0,
		"min": 0, "max": 0, "queued": 0, "normalActive": 0, "lowActive": 0, "lowQueued": 0, "vipActive": 0, "vipQueued": 0, "vipCap": 0,
		"overloaded": false, "cooling": false,
		"pressure": 0, "lastDecreaseAt": nil, "lastDecreaseReason": "",
	}
}

// StatsWithHealth 供快照在已持有 g.mu.RLock 且已算好 health 时使用。
func (p *DynamicPool) StatsWithHealth(rt *scheduler.Runtime, cfg *config.Config, now int64, h poolHealth) map[string]any {
	if rt == nil || cfg == nil || !cfg.DynamicPool.Enabled {
		return disabledPoolStats()
	}
	lim := poolLimitsForRuntime(cfg, rt)
	p.mu.Lock()
	st := p.ensureStateLocked(rt.ID, cfg, now)
	eff := p.effectiveLocked(st, cfg, h, lim, now)
	vc := p.vipCap(eff, cfg)
	active := st.active
	vipActive := st.vipActive
	lowActive := st.lowActive
	queued := len(st.waiters) + len(st.vipWaiters) + len(st.lowWaiters)
	lowQueued := len(st.lowWaiters)
	vipQueued := len(st.vipWaiters)
	adaptive := st.limit
	lastDec := st.lastDecreaseAt
	reason := st.lastDecreaseReason
	p.mu.Unlock()
	var lastAt any
	if lastDec > 0 {
		lastAt = lastDec
	}
	return map[string]any{
		"enabled": true, "active": active, "limit": eff, "adaptiveLimit": adaptive,
		"healthCap": h.cap, "min": h.min, "max": h.max, "queued": queued,
		"machines": lim.machines, "maxQueue": lim.maxQueue,
		"normalActive": active - vipActive - lowActive, "lowActive": lowActive, "lowQueued": lowQueued,
		"vipActive": vipActive, "vipQueued": vipQueued, "vipCap": vc,
		"overloaded": h.overloaded, "cooling": h.cooling,
		"pressure": util.Round(h.pressure, 3), "maxRatio": util.Round(h.maxRatio, 3),
		"lastDecreaseAt": lastAt, "lastDecreaseReason": reason,
	}
}

// Stats 返回当前动态连接池统计（非快照场景使用）。
func (p *DynamicPool) Stats(rt *scheduler.Runtime, cfg *config.Config, now int64) map[string]any {
	if rt == nil || cfg == nil || !cfg.DynamicPool.Enabled {
		return disabledPoolStats()
	}
	h := p.computeHealth(rt, cfg, now)
	return p.StatsWithHealth(rt, cfg, now, h)
}

// QueueSnapshot returns current waiter queue depth and concurrency limit per upstream for queue-aware scheduling.
func (p *DynamicPool) QueueSnapshot() map[string]scheduler.QueueSample {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]scheduler.QueueSample, len(p.states))
	for id, st := range p.states {
		if st == nil {
			continue
		}
		limit := st.effectiveLimit
		if limit <= 0 {
			limit = st.limit
		}
		out[id] = scheduler.QueueSample{
			Queued: len(st.waiters) + len(st.vipWaiters) + len(st.lowWaiters),
			Active: st.active,
			Limit:  limit,
		}
	}
	return out
}

// Configure 配置热更新：关闭时立即放行所有排队请求（空释放函数）。
func (p *DynamicPool) Configure(cfg *config.Config) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	enabled := cfg != nil && cfg.DynamicPool.Enabled
	if !enabled {
		p.stopDrainTimerLocked()
		for _, st := range p.states {
			waiters := append(append([]*poolWaiter{}, st.waiters...), st.vipWaiters...)
			waiters = append(waiters, st.lowWaiters...)
			st.waiters = nil
			st.vipWaiters = nil
			st.lowWaiters = nil
			for _, w := range waiters {
				if w.granted || w.canceled {
					continue
				}
				w.granted = true
				w.release = func() {}
				close(w.ready)
			}
		}
		return
	}
	p.ensureDrainTimerLocked()
}

// Close 网关停止时拒绝所有等待者。
func (p *DynamicPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.stopDrainTimerLocked()
	for _, st := range p.states {
		waiters := append(append([]*poolWaiter{}, st.waiters...), st.vipWaiters...)
		waiters = append(waiters, st.lowWaiters...)
		st.waiters = nil
		st.vipWaiters = nil
		st.lowWaiters = nil
		for _, w := range waiters {
			if w.granted || w.canceled {
				continue
			}
			w.granted = true
			w.err = &PoolError{Code: "aborted", Message: "网关正在停止", HTTPStatus: 503}
			close(w.ready)
		}
	}
}
