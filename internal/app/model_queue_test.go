package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
)

func TestModelMaxQueueInDynamicPoolGo(t *testing.T) {
	cfg := poolUnitConfig()
	cfg.DynamicPool.QueueTimeoutMs = 0
	one, zero := 1.0, 0.0
	cfg.Models = []config.ModelRoute{
		{Name: "mA", Enabled: true, Upstreams: []string{"u1"}, MaxQueue: &one},
		{Name: "mB", Enabled: true, Upstreams: []string{"u1"}},
		{Name: "mC", Enabled: true, Upstreams: []string{"u1"}, MaxQueue: &zero},
	}
	rt := scheduler.CreateRuntime(&config.Upstream{ID: "u1", Name: "U1", Enabled: true})
	g := &Gateway{cfg: cfg, runtimes: map[string]*scheduler.Runtime{"u1": rt}}
	pool := NewDynamicPool(g)
	bg := context.Background()
	r1, err := pool.Acquire(bg, rt, cfg)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	r2, err := pool.Acquire(bg, rt, cfg)
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}
	r3, err := pool.Acquire(bg, rt, cfg)
	if err != nil {
		t.Fatalf("acquire 3: %v", err)
	}

	// mC 设置 maxQueue=0：并发已满时立即拒绝，不排队
	_, err = pool.AcquireWithModel(bg, rt, cfg, "mC", false, false)
	pe, ok := err.(*PoolError)
	if !ok || pe.Code != "queue_full" || !strings.Contains(pe.Message, "模型「mC」") || !strings.Contains(pe.Message, "队列上限 0") {
		t.Fatalf("mC maxQueue=0 should reject immediately with model message, got %v", err)
	}

	// mA 模型级上限 1：第 1 个排队成功，第 2 个被模型级上限拒绝
	chA := make(chan acquireResult, 1)
	go func() {
		rel, e := pool.AcquireWithModel(bg, rt, cfg, "mA", false, false)
		chA <- acquireResult{rel, e}
	}()
	waitUntil(t, func() bool {
		return pool.Stats(rt, cfg, time.Now().UnixMilli())["queued"] == 1
	}, time.Second, "mA queued")
	_, err = pool.AcquireWithModel(bg, rt, cfg, "mA", false, false)
	pe, ok = err.(*PoolError)
	if !ok || pe.Code != "queue_full" || !strings.Contains(pe.Message, "模型「mA」") || !strings.Contains(pe.Message, "队列上限 1") {
		t.Fatalf("second mA should hit model queue cap 1, got %v", err)
	}

	// mB 未设置 maxQueue：沿用全局 maxQueue=2（队列里已有 mA 的 1 个，所以 mB 只能再排 1 个）
	chB := make(chan acquireResult, 1)
	go func() {
		rel, e := pool.AcquireWithModel(bg, rt, cfg, "mB", false, false)
		chB <- acquireResult{rel, e}
	}()
	waitUntil(t, func() bool {
		return pool.Stats(rt, cfg, time.Now().UnixMilli())["queued"] == 2
	}, time.Second, "mB queued using global cap")
	_, err = pool.AcquireWithModel(bg, rt, cfg, "mB", false, false)
	pe, ok = err.(*PoolError)
	if !ok || pe.Code != "queue_full" || strings.Contains(pe.Message, "模型「mB」") || !strings.Contains(pe.Message, "队列上限 2") {
		t.Fatalf("second mB should use global queue cap 2 without model override, got %v", err)
	}

	// 释放后按 FIFO 依次放行
	r1()
	var qa acquireResult
	select {
	case qa = <-chA:
	case <-time.After(time.Second):
		t.Fatalf("mA waiter should be granted after release")
	}
	if qa.err != nil {
		t.Fatalf("mA waiter error: %v", qa.err)
	}
	qa.rel()
	var qb acquireResult
	select {
	case qb = <-chB:
	case <-time.After(time.Second):
		t.Fatalf("mB waiter should be granted after release")
	}
	if qb.err != nil {
		t.Fatalf("mB waiter error: %v", qb.err)
	}
	qb.rel()
	r2()
	r3()
	if st := pool.Stats(rt, cfg, time.Now().UnixMilli()); st["active"] != 0 || st["queued"] != 0 {
		t.Fatalf("pool should be drained: %+v", st)
	}
	pool.Close()
}
