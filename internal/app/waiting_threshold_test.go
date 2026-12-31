package app

import (
	"math"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
)

func setFreshMetric(rt *scheduler.Runtime, key string, v float64, at int64) {
	vv := v
	rt.Metrics[key] = &scheduler.Metric{Value: &vv, At: at, Source: "prom"}
}

func TestVllmWaitingThresholdScalesByMachineCountGo(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Proxy.MaxSocketsPerHost = 500
	cfg.Scheduler.Thresholds.Waiting = 2
	cfg.Scheduler.FullScale.Waiting = 4
	cfg.Scheduler.FullScale.Running = 32
	cfg.Scheduler.InflightTokenCapacity = 1000
	cfg.DynamicPool.Enabled = true
	cfg.DynamicPool.PerMachine = true
	cfg.DynamicPool.MinConcurrency = 1
	cfg.DynamicPool.MaxConcurrency = 10
	cfg.DynamicPool.InitialConcurrency = 10
	cfg.DynamicPool.OverloadConcurrency = 1
	cfg.DynamicPool.MetricPressure = true
	cfg.DynamicPool.PressureStart = 0.6
	cfg.DynamicPool.MaxQueue = 10
	cfg.Upstreams = []config.Upstream{
		{ID: "u8", Name: "8台", Enabled: true, Monitor: config.Monitor{NpuTarget: "10.0.1.1:9100,10.0.1.2:9100,10.0.1.3:9100,10.0.1.4:9100,10.0.1.5:9100,10.0.1.6:9100,10.0.1.7:9100,10.0.1.8:9100"}},
		{ID: "u4", Name: "4台", Enabled: true, Monitor: config.Monitor{NpuTarget: "10.0.2.1:9100,10.0.2.2:9100,10.0.2.3:9100,10.0.2.4:9100"}},
	}
	rt8 := scheduler.CreateRuntime(&cfg.Upstreams[0])
	rt4 := scheduler.CreateRuntime(&cfg.Upstreams[1])
	now := time.Now().UnixMilli()
	at := now - 100
	mk := func(rt *scheduler.Runtime, waiting, running float64, inflight int) {
		setFreshMetric(rt, "waiting", waiting, at)
		setFreshMetric(rt, "running", running, at)
		setFreshMetric(rt, "kvCache", 10, at)
		setFreshMetric(rt, "npuUtil", 10, at)
		setFreshMetric(rt, "npuHbm", 10, at)
		setFreshMetric(rt, "npuTemp", 30, at)
		rt.InflightTokens = inflight
	}

	// 每台 waiting 阈值 2：8 台总阈值 16，4 台总阈值 8（严格大于才过载）
	mk(rt8, 16, 0, 0)
	ev := scheduler.EvaluateCandidates([]*scheduler.Runtime{rt8}, cfg.Scheduler, now, 10000)[0]
	if ev.Overloaded {
		t.Fatalf("8 台实例总 waiting=16 不应过载: %+v", ev.OverloadReasons)
	}
	if math.Abs(ev.Effective["waitingNorm"]-16.0/32.0) > 1e-9 {
		t.Fatalf("8 台 waitingNorm 应为 16/(4×8)=0.5, got %v", ev.Effective["waitingNorm"])
	}
	mk(rt8, 17, 0, 0)
	ev = scheduler.EvaluateCandidates([]*scheduler.Runtime{rt8}, cfg.Scheduler, now, 10000)[0]
	if !ev.Overloaded || len(ev.OverloadReasons) == 0 || ev.OverloadReasons[0] != "waiting" {
		t.Fatalf("8 台实例总 waiting=17 应触发 waiting 过载, got %+v", ev.OverloadReasons)
	}
	mk(rt4, 9, 0, 0)
	ev = scheduler.EvaluateCandidates([]*scheduler.Runtime{rt4}, cfg.Scheduler, now, 10000)[0]
	if !ev.Overloaded {
		t.Fatalf("4 台实例总 waiting=9 应过载")
	}
	if math.Abs(ev.Effective["waitingNorm"]-9.0/16.0) > 1e-9 {
		t.Fatalf("4 台 waitingNorm 应为 9/(4×4)=0.5625, got %v", ev.Effective["waitingNorm"])
	}
	mk(rt4, 8, 0, 0)
	ev = scheduler.EvaluateCandidates([]*scheduler.Runtime{rt4}, cfg.Scheduler, now, 10000)[0]
	if ev.Overloaded {
		t.Fatalf("4 台实例总 waiting=8 不应过载")
	}

	// 动态连接池：同一 waiting 阈值触发暂缓放行（健康上限降到按机器数缩放的过载/压力上限）
	mk(rt8, 16, 0, 0)
	h8Ok := ComputePoolHealthCap(rt8, cfg, now)
	if h8Ok.overloaded || h8Ok.max != 80 || h8Ok.min != 8 || h8Ok.cap != 8 {
		t.Fatalf("8 台 waiting=16 健康上限错误: %+v", h8Ok)
	}
	mk(rt8, 17, 0, 0)
	h8Over := ComputePoolHealthCap(rt8, cfg, now)
	if !h8Over.overloaded || h8Over.cap != 8 {
		t.Fatalf("8 台 waiting=17 应过载并降到 1×8=8: %+v", h8Over)
	}
	mk(rt4, 9, 0, 0)
	h4Over := ComputePoolHealthCap(rt4, cfg, now)
	if !h4Over.overloaded || h4Over.cap != 4 {
		t.Fatalf("4 台 waiting=9 应过载并降到 1×4=4: %+v", h4Over)
	}
	mk(rt8, 12, 0, 0) // waiting 12 / (2×8) = 0.75 > pressureStart 0.6
	h8P := ComputePoolHealthCap(rt8, cfg, now)
	if h8P.overloaded || math.Abs(h8P.maxRatio-0.75) > 1e-9 || !(h8P.cap < 80 && h8P.cap >= 8) {
		t.Fatalf("8 台 waiting=12 压力收缩错误: %+v", h8P)
	}

	// running 满值与在途 Token 容量同样 × 机器数
	mk(rt8, 0, 64, 0)
	ev = scheduler.EvaluateCandidates([]*scheduler.Runtime{rt8}, cfg.Scheduler, now, 10000)[0]
	if math.Abs(ev.Effective["runningNorm"]-64.0/256.0) > 1e-9 {
		t.Fatalf("8 台 runningNorm 应为 64/(32×8)=0.25, got %v", ev.Effective["runningNorm"])
	}
	mk(rt8, 0, 0, 4000)
	ev = scheduler.EvaluateCandidates([]*scheduler.Runtime{rt8}, cfg.Scheduler, now, 10000)[0]
	if math.Abs(ev.Effective["inflight"]-0.5) > 1e-9 {
		t.Fatalf("8 台 inflight 应为 4000/(1000×8)=0.5, got %v", ev.Effective["inflight"])
	}
}
