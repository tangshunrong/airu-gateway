package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
)

func TestDynamicPoolMachineDimensionGo(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Proxy.MaxSocketsPerHost = 500
	cfg.DynamicPool.PerMachine = true
	cfg.DynamicPool.MinConcurrency = 30
	cfg.DynamicPool.MaxConcurrency = 30
	cfg.DynamicPool.InitialConcurrency = 30
	cfg.DynamicPool.OverloadConcurrency = 1
	cfg.DynamicPool.RecoveryStep = 5
	cfg.DynamicPool.MetricPressure = false
	cfg.DynamicPool.MaxQueue = 100
	cfg.Upstreams = []config.Upstream{
		{ID: "u8", Name: "U8", Enabled: true, Monitor: config.Monitor{NpuTarget: "10.0.1.11:9100,10.0.1.12:9100,10.0.1.13:9100,10.0.1.14:9100,10.0.1.15:9100,10.0.1.16:9100,10.0.1.17:9100,10.0.1.18:9100"}},
		{ID: "u4", Name: "U4", Enabled: true, Monitor: config.Monitor{NpuTarget: "10.0.2.11:9100,10.0.2.12:9100,10.0.2.13:9100,10.0.2.14:9100"}},
		{ID: "u6", Name: "U6", Enabled: true, MachineCount: 6, Monitor: config.Monitor{NpuTarget: "10.0.3.11:9100,10.0.3.12:9100"}},
	}
	rt8 := scheduler.CreateRuntime(&cfg.Upstreams[0])
	rt4 := scheduler.CreateRuntime(&cfg.Upstreams[1])
	rt6 := scheduler.CreateRuntime(&cfg.Upstreams[2])

	if got := poolMachineCount(rt8.Cfg); got != 8 {
		t.Fatalf("u8 auto machine count should be 8, got %d", got)
	}
	if got := poolMachineCount(rt4.Cfg); got != 4 {
		t.Fatalf("u4 auto machine count should be 4, got %d", got)
	}
	if got := poolMachineCount(rt6.Cfg); got != 6 {
		t.Fatalf("explicit machineCount should override npuTarget count: got %d", got)
	}

	// 每台 30 并发：8 台机器实例 = 240，4 台机器实例 = 120
	lim8 := poolLimitsForRuntime(cfg, rt8)
	if lim8.machines != 8 || lim8.max != 240 || lim8.min != 240 || lim8.overloadCap != 8 ||
		lim8.initial != 240 || lim8.recoveryStep != 40 || lim8.maxQueue != 800 {
		t.Fatalf("8-machine limits wrong: %+v", lim8)
	}
	h8 := ComputePoolHealthCap(rt8, cfg, time.Now().UnixMilli())
	if h8.max != 240 || h8.min != 240 || h8.overloadCap != 8 || h8.cap != 240 {
		t.Fatalf("8-machine health limits wrong: %+v", h8)
	}
	lim4 := poolLimitsForRuntime(cfg, rt4)
	if lim4.machines != 4 || lim4.max != 120 || lim4.min != 120 || lim4.overloadCap != 4 ||
		lim4.initial != 120 || lim4.recoveryStep != 20 || lim4.maxQueue != 400 {
		t.Fatalf("4-machine limits wrong: %+v", lim4)
	}
	if lim6 := poolLimitsForRuntime(cfg, rt6); lim6.machines != 6 || lim6.max != 180 || lim6.maxQueue != 600 {
		t.Fatalf("explicit 6-machine limits wrong: %+v", lim6)
	}

	// 关闭按机器维度：直接按整个实例使用配置值
	cfg.DynamicPool.PerMachine = false
	limOff := poolLimitsForRuntime(cfg, rt8)
	if limOff.machines != 1 || limOff.max != 30 || limOff.min != 30 || limOff.maxQueue != 100 {
		t.Fatalf("perMachine=false limits wrong: %+v", limOff)
	}

	// 池行为：每台 1 并发、1 排队，2 台机器实例 = 并发 2、队列 2；模型 maxQueue=1 也 ×2 = 2
	cfg2 := config.DefaultConfig()
	cfg2.Proxy.MaxSocketsPerHost = 50
	cfg2.DynamicPool = config.DynamicPoolConfig{
		Enabled: true, PerMachine: true, MinConcurrency: 1, MaxConcurrency: 1, InitialConcurrency: 1,
		OverloadConcurrency: 1, DecreaseFactor: 0.5, RecoveryIntervalMs: 1000, QueueTimeoutMs: 0,
		MaxQueue: 1, MetricPressure: false, PressureStart: 0.6,
	}
	cfg2.Upstreams = []config.Upstream{{ID: "u2", Name: "U2", Enabled: true, Monitor: config.Monitor{NpuTarget: "10.0.4.11:9100,10.0.4.12:9100"}}}
	mqOne := 1.0
	cfg2.Models = []config.ModelRoute{{Name: "mA", Enabled: true, Upstreams: []string{"u2"}, MaxQueue: &mqOne}}
	rt2 := scheduler.CreateRuntime(&cfg2.Upstreams[0])
	g := &Gateway{cfg: cfg2, runtimes: map[string]*scheduler.Runtime{"u2": rt2}}
	pool := NewDynamicPool(g)
	bg := context.Background()
	h1, err := pool.AcquireWithModel(bg, rt2, cfg2, "mA", false, false)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	h2, err := pool.AcquireWithModel(bg, rt2, cfg2, "mA", false, false)
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}
	if st := pool.Stats(rt2, cfg2, time.Now().UnixMilli()); st["active"] != 2 || st["limit"] != 2 || st["maxQueue"] != 2 || st["machines"] != 2 {
		t.Fatalf("2-machine pool stats wrong: %+v", st)
	}
	q1 := make(chan acquireResult, 1)
	go func() {
		rel, e := pool.AcquireWithModel(bg, rt2, cfg2, "mA", false, false)
		q1 <- acquireResult{rel, e}
	}()
	waitUntil(t, func() bool { return pool.Stats(rt2, cfg2, time.Now().UnixMilli())["queued"] == 1 }, time.Second, "first queued")
	q2 := make(chan acquireResult, 1)
	go func() {
		rel, e := pool.AcquireWithModel(bg, rt2, cfg2, "mA", false, false)
		q2 <- acquireResult{rel, e}
	}()
	waitUntil(t, func() bool { return pool.Stats(rt2, cfg2, time.Now().UnixMilli())["queued"] == 2 }, time.Second, "second queued")
	_, err = pool.AcquireWithModel(bg, rt2, cfg2, "mA", false, false)
	pe, ok := err.(*PoolError)
	if !ok || pe.Code != "queue_full" || !strings.Contains(pe.Message, "模型「mA」") || !strings.Contains(pe.Message, "队列上限 2") {
		t.Fatalf("third should hit queue_full with scaled model cap 2, got %v", err)
	}
	h1()
	qa := <-q1
	if qa.err != nil {
		t.Fatalf("q1 err: %v", qa.err)
	}
	qa.rel()
	qb := <-q2
	if qb.err != nil {
		t.Fatalf("q2 err: %v", qb.err)
	}
	qb.rel()
	h2()
	if st := pool.Stats(rt2, cfg2, time.Now().UnixMilli()); st["active"] != 0 || st["queued"] != 0 {
		t.Fatalf("pool should be drained: %+v", st)
	}
	pool.Close()
}
