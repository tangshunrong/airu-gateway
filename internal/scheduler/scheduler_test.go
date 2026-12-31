package scheduler

import (
	"math"
	"testing"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

type rtOpts struct {
	kv, waiting, running, npu, hbm, temp *float64
	inflight                             int
	weight                               float64
	cooldownUntil                        int64
	ageMs                                int64
}

func fp(v float64) *float64 { return &v }

func mkRt(id string, o rtOpts) *Runtime {
	weight := o.weight
	if weight == 0 {
		weight = 1
	}
	rt := CreateRuntime(&config.Upstream{ID: id, Name: id, Weight: weight, Enabled: true})
	at := time.Now().UnixMilli() - o.ageMs
	if o.ageMs == 0 && (o.kv != nil || o.waiting != nil || o.running != nil || o.npu != nil || o.hbm != nil || o.temp != nil) {
		at = time.Now().UnixMilli() - 500
	}
	set := func(key string, v *float64) {
		if v != nil {
			c := *v
			rt.Metrics[key] = &Metric{Value: &c, At: at, Source: "direct"}
		}
	}
	set("kvCache", o.kv)
	set("waiting", o.waiting)
	set("running", o.running)
	set("npuUtil", o.npu)
	set("npuHbm", o.hbm)
	set("npuTemp", o.temp)
	rt.InflightTokens = o.inflight
	rt.CooldownUntil = o.cooldownUntil
	return rt
}

func schedCfg() config.SchedulerConfig {
	c := config.DefaultScheduler()
	c.InflightTokenCapacity = 100000
	c.LongContextThreshold = 16000
	return c
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestSchedulerKVAndNumerics(t *testing.T) {
	now := time.Now().UnixMilli()
	cfg := schedCfg()
	a := mkRt("a", rtOpts{kv: fp(70), waiting: fp(0), npu: fp(20), hbm: fp(20)})
	b := mkRt("b", rtOpts{kv: fp(10), waiting: fp(0), npu: fp(30), hbm: fp(20)})
	c := mkRt("c", rtOpts{kv: fp(50), waiting: fp(0), npu: fp(5), hbm: fp(20)})
	sel := SelectUpstream(SelectOptions{Candidates: []*Runtime{a, b, c}, ReqTokens: 1000, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if sel.RT.ID != "b" || sel.Reason != "score" || sel.Overloaded {
		t.Fatalf("unexpected selection: %+v", sel)
	}
	evals := EvaluateCandidates([]*Runtime{a, b, c}, cfg, now, 10000)
	scores := map[string]float64{}
	for _, e := range evals {
		scores[e.RT.ID] = e.Score
	}
	if !(scores["b"] < scores["c"] && scores["c"] < scores["a"]) {
		t.Fatalf("scores not ordered: %+v", scores)
	}
	if !near(scores["b"], 0.10+0.15+0.08) {
		t.Fatalf("score b = %v, want 0.33", scores["b"])
	}
}

func TestSchedulerWeightsAndInflight(t *testing.T) {
	now := time.Now().UnixMilli()
	cfg := schedCfg()
	a := mkRt("a", rtOpts{kv: fp(10), waiting: fp(0), npu: fp(0), hbm: fp(0), inflight: 0})
	b := mkRt("b", rtOpts{kv: fp(10), waiting: fp(0), npu: fp(0), hbm: fp(0), inflight: 60000})
	sel := SelectUpstream(SelectOptions{Candidates: []*Runtime{a, b}, ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if sel.RT.ID != "a" {
		t.Fatalf("inflight should prefer a, got %s", sel.RT.ID)
	}
	c := mkRt("c", rtOpts{kv: fp(15), weight: 2})
	d := mkRt("d", rtOpts{kv: fp(10), weight: 1})
	evals := EvaluateCandidates([]*Runtime{c, d}, cfg, now, 10000)
	m := map[string]float64{}
	for _, e := range evals {
		m[e.RT.ID] = e.Score
	}
	if !near(m["c"], 0.075) || !near(m["d"], 0.1) {
		t.Fatalf("weight division wrong: %+v", m)
	}
	sel = SelectUpstream(SelectOptions{Candidates: []*Runtime{c, d}, ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if sel.RT.ID != "c" {
		t.Fatalf("weight 2 should win, got %s", sel.RT.ID)
	}
}

func TestSchedulerWaitingAndRunningScore(t *testing.T) {
	now := time.Now().UnixMilli()
	d := config.DefaultScheduler()
	if d.Weights.Waiting != 1.0 || d.Weights.Running != 0.4 {
		t.Fatalf("default weights wrong: %+v", d.Weights)
	}
	if d.FullScale.Waiting != 4 || d.FullScale.Running != 32 {
		t.Fatalf("default fullScale wrong: %+v", d.FullScale)
	}
	cfg := schedCfg()
	ev := EvaluateCandidates([]*Runtime{mkRt("a", rtOpts{kv: fp(0), waiting: fp(2), running: fp(16), npu: fp(0), hbm: fp(0)})}, cfg, now, 10000)[0]
	if !near(ev.Breakdown["waiting"], 0.5) || !near(ev.Breakdown["running"], 0.2) || !near(ev.Score, 0.7) {
		t.Fatalf("waiting/running breakdown wrong: %+v score=%v", ev.Breakdown, ev.Score)
	}
	ev2 := EvaluateCandidates([]*Runtime{mkRt("b", rtOpts{kv: fp(0), waiting: fp(9), running: fp(100), npu: fp(0), hbm: fp(0)})}, cfg, now, 10000)[0]
	if !near(ev2.Breakdown["waiting"], 1.0) || !near(ev2.Breakdown["running"], 0.4) {
		t.Fatalf("waiting/running cap wrong: %+v", ev2.Breakdown)
	}
	// waiting=1（未触发过载阈值 2）也会拉高负载分
	sel := SelectUpstream(SelectOptions{
		Candidates: []*Runtime{
			mkRt("q", rtOpts{kv: fp(20), waiting: fp(0), running: fp(0), npu: fp(0), hbm: fp(0)}),
			mkRt("w", rtOpts{kv: fp(20), waiting: fp(1), running: fp(0), npu: fp(0), hbm: fp(0)}),
		},
		ReqTokens: 10, Scheduler: cfg, Now: now, StaleAfterMs: 10000,
	})
	if sel.RT.ID != "q" {
		t.Fatalf("waiting=1 should lose to waiting=0, got %s", sel.RT.ID)
	}
	selRun := SelectUpstream(SelectOptions{
		Candidates: []*Runtime{
			mkRt("r1", rtOpts{kv: fp(20), running: fp(0), npu: fp(0), hbm: fp(0)}),
			mkRt("r2", rtOpts{kv: fp(20), running: fp(32), npu: fp(0), hbm: fp(0)}),
		},
		ReqTokens: 10, Scheduler: cfg, Now: now, StaleAfterMs: 10000,
	})
	if selRun.RT.ID != "r1" {
		t.Fatalf("running=32 should lose, got %s", selRun.RT.ID)
	}
}

func TestSchedulerOverloadAndLongContext(t *testing.T) {
	now := time.Now().UnixMilli()
	cfg := schedCfg()
	sel := SelectUpstream(SelectOptions{Candidates: []*Runtime{mkRt("a", rtOpts{kv: fp(90)}), mkRt("b", rtOpts{kv: fp(91)})}, ReqTokens: 10, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if sel.PoolKind != "overloaded" || sel.RT.ID != "a" || sel.Reason != "overloaded" {
		t.Fatalf("kv overload selection wrong: %+v", sel)
	}
	for _, tc := range []struct {
		name string
		o    rtOpts
	}{
		{"waiting", rtOpts{waiting: fp(3)}},
		{"npuUtil", rtOpts{npu: fp(95)}},
		{"npuHbm", rtOpts{hbm: fp(95)}},
		{"npuTemp", rtOpts{temp: fp(90)}},
	} {
		over := mkRt("over", tc.o)
		normal := mkRt("normal", rtOpts{kv: fp(80), npu: fp(80), hbm: fp(80), temp: fp(70), waiting: fp(0)})
		s := SelectUpstream(SelectOptions{Candidates: []*Runtime{over, normal}, ReqTokens: 10, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
		if s.RT.ID != "normal" {
			t.Fatalf("%s overloaded node should be avoided, got %s", tc.name, s.RT.ID)
		}
	}

	a := mkRt("a", rtOpts{kv: fp(15), waiting: fp(0), npu: fp(5), hbm: fp(10), inflight: 0})
	b := mkRt("b", rtOpts{kv: fp(5), waiting: fp(0), npu: fp(90), hbm: fp(10), inflight: 30000})
	short := SelectUpstream(SelectOptions{Candidates: []*Runtime{a, b}, ReqTokens: 1000, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if short.RT.ID != "a" || short.LongContext {
		t.Fatalf("short context should pick a: %+v", short)
	}
	long := SelectUpstream(SelectOptions{Candidates: []*Runtime{a, b}, ReqTokens: 20000, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if long.RT.ID != "b" || !long.LongContext || long.Reason != "long-context" {
		t.Fatalf("long context should pick lowest kv b: %+v", long)
	}
	edge := SelectUpstream(SelectOptions{Candidates: []*Runtime{a, b}, ReqTokens: 16000, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	below := SelectUpstream(SelectOptions{Candidates: []*Runtime{a, b}, ReqTokens: 15999, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if !edge.LongContext || below.LongContext {
		t.Fatalf("long context threshold edge wrong")
	}
	off := 0.0
	noLong := SelectUpstream(SelectOptions{Candidates: []*Runtime{a, b}, ReqTokens: 1000, Scheduler: cfg, Now: now, StaleAfterMs: 10000, LongContextThreshold: &off})
	if noLong.LongContext {
		t.Fatalf("threshold 0 should disable long-context")
	}
}

func TestSchedulerMissingMetricsAndCooldown(t *testing.T) {
	now := time.Now().UnixMilli()
	cfg := schedCfg()
	// A 无 KV，B/C 有 → A 用池内均值
	a := mkRt("a", rtOpts{inflight: 0})
	b := mkRt("b", rtOpts{kv: fp(80), inflight: 0})
	c := mkRt("c", rtOpts{kv: fp(80), inflight: 0})
	evals := EvaluateCandidates([]*Runtime{a, b, c}, cfg, now, 10000)
	ea, eb := evals[0], evals[1]
	if ea.Fresh["kvCache"] || !near(ea.Effective["kvCache"], 0.8) || !near(ea.Score, eb.Score) {
		t.Fatalf("missing KV fallback wrong: ea=%+v eb=%+v", ea, eb)
	}
	// 全员无指标 → 用飞行中 Token
	x := mkRt("x", rtOpts{inflight: 10000})
	y := mkRt("y", rtOpts{inflight: 5000})
	sel := SelectUpstream(SelectOptions{Candidates: []*Runtime{x, y}, ReqTokens: 500, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if sel.RT.ID != "y" || sel.Fresh["kvCache"] {
		t.Fatalf("inflight fallback wrong: %+v", sel)
	}
	// 过期指标视同缺失
	staleRt := mkRt("s", rtOpts{kv: fp(100), waiting: fp(99), ageMs: 60000})
	freshRt := mkRt("f", rtOpts{kv: fp(50), waiting: fp(0)})
	ev2 := EvaluateCandidates([]*Runtime{staleRt, freshRt}, cfg, now, 10000)
	var es *Eval
	for _, e := range ev2 {
		if e.RT.ID == "s" {
			es = e
		}
	}
	if es.Overloaded || !near(es.Effective["kvCache"], 0.5) {
		t.Fatalf("stale metrics handling wrong: %+v", es)
	}
	// NPU 全缺失不计分
	evN := EvaluateCandidates([]*Runtime{mkRt("n", rtOpts{kv: fp(10)})}, cfg, now, 10000)[0]
	if evN.Breakdown["npuUtil"] != 0 || evN.Breakdown["npuHbm"] != 0 || !near(evN.Score, 0.1) {
		t.Fatalf("missing NPU should not score: %+v score=%v", evN.Breakdown, evN.Score)
	}
	// 冷却实例被延后；全部冷却仍兜底
	ca := mkRt("a", rtOpts{kv: fp(1), cooldownUntil: now + 2000})
	cb := mkRt("b", rtOpts{kv: fp(50)})
	sel = SelectUpstream(SelectOptions{Candidates: []*Runtime{ca, cb}, ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if sel.RT.ID != "b" {
		t.Fatalf("cooling should be avoided: %s", sel.RT.ID)
	}
	cc := mkRt("c", rtOpts{kv: fp(2), cooldownUntil: now + 2000})
	cd := mkRt("d", rtOpts{kv: fp(1), cooldownUntil: now + 2000})
	sel = SelectUpstream(SelectOptions{Candidates: []*Runtime{cc, cd}, ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if sel.RT.ID != "d" || sel.Reason != "all-cooling" {
		t.Fatalf("all cooling fallback wrong: %+v", sel)
	}
}

func TestSchedulerAffinitySelection(t *testing.T) {
	now := time.Now().UnixMilli()
	cfg := schedCfg()
	a := mkRt("a", rtOpts{kv: fp(60), waiting: fp(0), npu: fp(10), hbm: fp(10)})
	b := mkRt("b", rtOpts{kv: fp(5), waiting: fp(0), npu: fp(5), hbm: fp(5)})
	sel := SelectUpstream(SelectOptions{Candidates: []*Runtime{a, b}, ReqTokens: 10, Scheduler: cfg, Now: now, StaleAfterMs: 10000, AffinityID: "a"})
	if sel.RT.ID != "a" || sel.Reason != "affinity" || !sel.Affinity || sel.PoolKind != "ready" {
		t.Fatalf("affinity hit selection wrong: %+v", sel)
	}
	// 亲和实例过载 → 回退正常评分
	sel = SelectUpstream(SelectOptions{Candidates: []*Runtime{mkRt("a", rtOpts{kv: fp(95)}), b}, ReqTokens: 10, Scheduler: cfg, Now: now, StaleAfterMs: 10000, AffinityID: "a"})
	if sel.RT.ID != "b" || sel.Reason != "score" || sel.Affinity {
		t.Fatalf("affinity overload fallback wrong: %+v", sel)
	}
	// 亲和实例冷却 → 回退
	sel = SelectUpstream(SelectOptions{Candidates: []*Runtime{mkRt("a", rtOpts{kv: fp(5), cooldownUntil: now + 2000}), mkRt("b", rtOpts{kv: fp(50)})}, ReqTokens: 10, Scheduler: cfg, Now: now, StaleAfterMs: 10000, AffinityID: "a"})
	if sel.RT.ID != "b" || sel.Affinity {
		t.Fatalf("affinity cooldown fallback wrong: %+v", sel)
	}
	// 长上下文下亲和实例仍可用：保持粘性
	sel = SelectUpstream(SelectOptions{Candidates: []*Runtime{mkRt("a", rtOpts{kv: fp(60)}), mkRt("b", rtOpts{kv: fp(5)})}, ReqTokens: 20000, Scheduler: cfg, Now: now, StaleAfterMs: 10000, AffinityID: "a"})
	if sel.RT.ID != "a" || !sel.LongContext || sel.Reason != "affinity" {
		t.Fatalf("long-context affinity should stick: %+v", sel)
	}
	// 未知亲和 ID → 正常选择
	sel = SelectUpstream(SelectOptions{Candidates: []*Runtime{mkRt("a", rtOpts{kv: fp(60)}), mkRt("b", rtOpts{kv: fp(5)})}, ReqTokens: 10, Scheduler: cfg, Now: now, StaleAfterMs: 10000, AffinityID: "nope"})
	if sel.RT.ID != "b" || sel.Affinity {
		t.Fatalf("unknown affinity id should fall back normal: %+v", sel)
	}
}

func TestSchedulerRoundRobinTieAndSolo(t *testing.T) {
	now := time.Now().UnixMilli()
	cfg := schedCfg()
	mk := func() []*Runtime {
		ids := []string{"a", "b", "c", "d"}
		out := make([]*Runtime, 0, len(ids))
		for _, id := range ids {
			out = append(out, mkRt(id, rtOpts{kv: fp(10), waiting: fp(0), npu: fp(10)}))
		}
		return out
	}
	sched := &Scheduler{}
	picks := map[string]bool{}
	for i := 0; i < 4; i++ {
		sel := sched.Select(SelectOptions{Candidates: mk(), ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
		picks[sel.RT.ID] = true
	}
	if len(picks) != 4 {
		t.Fatalf("round robin tie should hit all 4 ids, got %v", picks)
	}
	only := SelectUpstream(SelectOptions{Candidates: []*Runtime{mkRt("solo", rtOpts{kv: fp(99), waiting: fp(9)})}, ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if only.RT.ID != "solo" || only.Reason != "only" || !only.Overloaded {
		t.Fatalf("solo selection wrong: %+v", only)
	}
}
