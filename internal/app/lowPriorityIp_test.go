package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
)

func poolAcquireWithPriorityAsync(pool *DynamicPool, ctx context.Context, rt *scheduler.Runtime, cfg *config.Config, vip, low bool) chan poolAcquireRes {
	ch := make(chan poolAcquireRes, 1)
	go func() {
		rel, err := pool.AcquireWithPriority(ctx, rt, cfg, vip, low)
		ch <- poolAcquireRes{rel, err}
	}()
	return ch
}

func TestLowPriorityMatcherAndConfigGo(t *testing.T) {
	m := NewLowPriorityMatcher(&Gateway{})
	m.Configure(config.LowPriorityIpsConfig{
		Enabled: true,
		Rules:   []string{"203.0.113.0/24", "192.168.1.10-192.168.1.20", "172.16.*.*", "2001:db8::/32"},
	})
	cases := map[string]bool{
		"203.0.113.9":    true,
		"203.0.114.9":    false,
		"192.168.1.15":   true,
		"192.168.1.21":   false,
		"172.16.3.4":     true,
		"172.17.3.4":     false,
		"2001:db8::abcd": true,
		"2001:db9::1":    false,
		"8.8.8.8":        false,
		"":               false,
	}
	for ip, want := range cases {
		if got := m.Match(ip); got != want {
			t.Fatalf("Match(%q)=%v want %v", ip, got, want)
		}
	}
	s := m.Snapshot()
	if s["enabled"] != true || s["ruleCount"] != 4 || s["matched"] != int64(4) {
		t.Fatalf("snapshot wrong: %+v", s)
	}
	if _, ok := s["rules"].([]string); !ok {
		t.Fatalf("snapshot rules wrong: %+v", s)
	}
	m.Configure(config.LowPriorityIpsConfig{Enabled: false, Rules: []string{"203.0.113.0/24"}})
	if m.Match("203.0.113.9") {
		t.Fatalf("disabled matcher should not match")
	}
	if m.Snapshot()["enabled"] != false {
		t.Fatalf("disabled snapshot wrong")
	}
}

func TestDynamicPoolLowPriorityGo(t *testing.T) {
	bg := context.Background()
	mkCfg := func(max, reserve int, tokens []string, maxQueue int) *config.Config {
		c := config.DefaultConfig()
		c.Proxy.MaxSocketsPerHost = 20
		c.DynamicPool = config.DynamicPoolConfig{
			Enabled: true, MinConcurrency: 1, MaxConcurrency: float64(max), InitialConcurrency: float64(max),
			OverloadConcurrency: 1, DecreaseFactor: 0.5, RecoveryIntervalMs: 10000, RecoveryStep: 0,
			QueueTimeoutMs: 2000, MaxQueue: float64(maxQueue), MetricPressure: false, PressureStart: 0.6,
		}
		c.VIP = config.VipConfig{Enabled: true, Tokens: tokens, BypassRateLimit: true, BypassTokenCaps: true, PoolPriority: true, PoolReserve: float64(reserve)}
		return c
	}
	mkPool := func(c *config.Config) (*DynamicPool, *scheduler.Runtime) {
		rt := scheduler.CreateRuntime(&config.Upstream{ID: "u1", Name: "U1", BaseURL: "http://127.0.0.1:1", Enabled: true})
		return NewDynamicPool(&Gateway{cfg: c, runtimes: map[string]*scheduler.Runtime{"u1": rt}}), rt
	}
	statsOf := func(pool *DynamicPool, rt *scheduler.Runtime, cfg *config.Config) map[string]any {
		return poolStatsQuick(pool, rt, cfg)
	}

	// 没有配置 VIP（tokens 为空）：不预留 VIP 槽位，整个动态连接池有效上限归普通用户
	{
		cfg := mkCfg(2, 2, []string{}, 5)
		pool, rt := mkPool(cfg)
		r1, err := pool.Acquire(bg, rt, cfg)
		if err != nil {
			t.Fatal(err)
		}
		r2, err := pool.Acquire(bg, rt, cfg)
		if err != nil {
			t.Fatal(err)
		}
		st := statsOf(pool, rt, cfg)
		if st["limit"] != 2 || st["active"] != 2 || st["normalActive"] != 2 || st["vipCap"] != 2 || st["vipActive"] != 0 {
			t.Fatalf("no-VIP pool stats wrong: %+v", st)
		}
		q3 := poolAcquireAsync(pool, bg, rt, cfg, false)
		expectPoolWaiting(t, q3, "third normal waits when no-VIP pool full")
		r1()
		r3 := expectPoolGranted(t, q3, "freed slot goes to normal user")
		r2()
		r3()
		st = statsOf(pool, rt, cfg)
		if st["active"] != 0 {
			t.Fatalf("pool should drain: %+v", st)
		}
		pool.Close()
	}

	// 低优先级只在 active < eff 且无普通/VIP 排队时放行，不占用 VIP 预留槽位
	{
		cfg := mkCfg(2, 2, []string{"vip"}, 5)
		pool, rt := mkPool(cfg)
		rl1, err := pool.AcquireWithPriority(bg, rt, cfg, false, true)
		if err != nil {
			t.Fatal(err)
		}
		rl2, err := pool.AcquireWithPriority(bg, rt, cfg, false, true)
		if err != nil {
			t.Fatal(err)
		}
		st := statsOf(pool, rt, cfg)
		if st["lowActive"] != 2 || st["normalActive"] != 0 || st["limit"] != 2 || st["vipCap"] != 4 {
			t.Fatalf("low active stats wrong: %+v", st)
		}
		ql3 := poolAcquireWithPriorityAsync(pool, bg, rt, cfg, false, true)
		waitUntil(t, func() bool { return statsOf(pool, rt, cfg)["lowQueued"] == 1 }, time.Second, "low queued at eff")
		expectPoolWaiting(t, ql3, "low waits when active >= eff")
		rv1, err := pool.AcquirePriority(bg, rt, cfg, true)
		if err != nil {
			t.Fatal(err)
		}
		rv2, err := pool.AcquirePriority(bg, rt, cfg, true)
		if err != nil {
			t.Fatal(err)
		}
		st = statsOf(pool, rt, cfg)
		if st["active"] != 4 || st["vipActive"] != 2 || st["lowActive"] != 2 || st["normalActive"] != 0 {
			t.Fatalf("VIP reserve stats wrong: %+v", st)
		}
		expectPoolWaiting(t, ql3, "low continues waiting while VIP uses total capacity")
		rv1()
		waitUntil(t, func() bool { return statsOf(pool, rt, cfg)["active"] == 3 }, time.Second, "rv1 released")
		expectPoolWaiting(t, ql3, "low does not take VIP reserve slots")
		rl1()
		waitUntil(t, func() bool { return statsOf(pool, rt, cfg)["active"] == 2 }, time.Second, "rl1 released")
		expectPoolWaiting(t, ql3, "low waits at active == eff")
		rv2()
		rl3 := expectPoolGranted(t, ql3, "low granted only when active < eff")
		rl2()
		rl3()
		st = statsOf(pool, rt, cfg)
		if st["active"] != 0 || st["lowActive"] != 0 {
			t.Fatalf("pool should drain: %+v", st)
		}
		pool.Close()
	}

	// 普通请求 + 低优先级队列 + 低优先级 maxQueue：槽位先给普通，普通清空后才放行低优先级
	{
		cfg := mkCfg(1, 1, []string{"vip"}, 1)
		pool, rt := mkPool(cfg)
		n1, err := pool.Acquire(bg, rt, cfg)
		if err != nil {
			t.Fatal(err)
		}
		qn := poolAcquireAsync(pool, bg, rt, cfg, false)
		ql := poolAcquireWithPriorityAsync(pool, bg, rt, cfg, false, true)
		waitUntil(t, func() bool {
			st := statsOf(pool, rt, cfg)
			return st["queued"] == 2 && st["lowQueued"] == 1
		}, time.Second, "normal and low queued")
		_, err = pool.AcquireWithPriority(bg, rt, cfg, false, true)
		pe, ok := err.(*PoolError)
		if !ok || pe.Code != "queue_full" || pe.HTTPStatus != 503 || !strings.Contains(pe.Message, "低优先级连接池排队已满") {
			t.Fatalf("low maxQueue should return queue_full 503, got %v", err)
		}
		n1()
		rn := expectPoolGranted(t, qn, "normal takes freed slot before low")
		expectPoolWaiting(t, ql, "low does not bypass normal queue")
		rn()
		rl := expectPoolGranted(t, ql, "low granted after normal queue drains")
		rl()
		if st := statsOf(pool, rt, cfg); st["active"] != 0 {
			t.Fatalf("pool should drain: %+v", st)
		}
		pool.Close()
	}

	// VIP 排队优先于低优先级 IP；低优先级必须等 VIP 全部释放且 active < eff
	{
		cfg := mkCfg(1, 1, []string{"vip"}, 3)
		pool, rt := mkPool(cfg)
		n1, err := pool.Acquire(bg, rt, cfg)
		if err != nil {
			t.Fatal(err)
		}
		v1, err := pool.AcquirePriority(bg, rt, cfg, true)
		if err != nil {
			t.Fatal(err)
		}
		qv := poolAcquireAsync(pool, bg, rt, cfg, true)
		ql := poolAcquireWithPriorityAsync(pool, bg, rt, cfg, false, true)
		waitUntil(t, func() bool {
			st := statsOf(pool, rt, cfg)
			return st["vipQueued"] == 1 && st["lowQueued"] == 1
		}, time.Second, "VIP and low queued")
		n1()
		rv2 := expectPoolGranted(t, qv, "VIP queue beats low queue")
		expectPoolWaiting(t, ql, "low waits behind VIP")
		v1()
		waitUntil(t, func() bool { return statsOf(pool, rt, cfg)["active"] == 1 }, time.Second, "v1 released")
		expectPoolWaiting(t, ql, "low waits while active == eff")
		rv2()
		rl := expectPoolGranted(t, ql, "low granted after VIP fully released")
		rl()
		if st := statsOf(pool, rt, cfg); st["active"] != 0 {
			t.Fatalf("pool should drain: %+v", st)
		}
		pool.Close()
	}
}
