package scheduler

import (
	"testing"
	"time"
)

func setRtMetric(rt *Runtime, key string, v float64) {
	now := time.Now().UnixMilli()
	val := v
	rt.Metrics[key] = &Metric{Value: &val, At: now, Source: "direct"}
}

func TestQueueDepthAwareScoringGo(t *testing.T) {
	now := time.Now().UnixMilli()
	cfg := schedCfg()
	a := mkRt("a", rtOpts{kv: fp(30)})
	b := mkRt("b", rtOpts{kv: fp(30)})
	sel := SelectUpstream(SelectOptions{
		Candidates: []*Runtime{a, b}, ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000,
		QueueInfo: map[string]QueueSample{
			"a": {Queued: 9, Limit: 1}, // norm = 9/(9+1) = 0.9 → penalty 0.72
			"b": {Queued: 0, Limit: 10},
		},
	})
	if sel.RT.ID != "b" {
		t.Fatalf("queued upstream should lose, chose %s score=%v breakdown=%+v", sel.RT.ID, sel.Score, sel.Breakdown)
	}
	evals := EvaluateCandidatesWithQueues([]*Runtime{a, b}, cfg, now, 10000, map[string]QueueSample{
		"a": {Queued: 9, Limit: 1}, "b": {Queued: 0, Limit: 10},
	})
	byID := map[string]*Eval{}
	for _, e := range evals {
		byID[e.RT.ID] = e
	}
	if !near(byID["a"].Breakdown["queue"], 0.8*0.9) || !near(byID["b"].Breakdown["queue"], 0) {
		t.Fatalf("queue breakdown wrong: a=%v b=%v", byID["a"].Breakdown["queue"], byID["b"].Breakdown["queue"])
	}
	if !byID["a"].Fresh["queue"] || byID["a"].Effective["queueNorm"] < 0.89 {
		t.Fatalf("queue effective/fresh wrong: %+v", byID["a"])
	}
	// A fully occupied pool (active == limit, no waiter) also gets full queue pressure so new
	// requests prefer an idle upstream instead of waiting.
	c := mkRt("c", rtOpts{kv: fp(30)})
	d := mkRt("d", rtOpts{kv: fp(30)})
	sel2 := SelectUpstream(SelectOptions{
		Candidates: []*Runtime{c, d}, ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000,
		QueueInfo: map[string]QueueSample{"c": {Active: 1, Limit: 1}, "d": {Active: 0, Limit: 1}},
	})
	if sel2.RT.ID != "d" || !near(sel2.Breakdown["queue"], 0) {
		t.Fatalf("saturated pool should lose to idle pool: rt=%s breakdown=%+v", sel2.RT.ID, sel2.Breakdown)
	}
}

func TestPrefixCacheHitRatePenaltyGo(t *testing.T) {
	now := time.Now().UnixMilli()
	cfg := schedCfg()
	a := mkRt("a", rtOpts{kv: fp(30)})
	b := mkRt("b", rtOpts{kv: fp(30)})
	setRtMetric(a, "prefixCacheHit", 90)
	setRtMetric(b, "prefixCacheHit", 10)
	sel := SelectUpstream(SelectOptions{Candidates: []*Runtime{a, b}, ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000})
	if sel.RT.ID != "a" || !near(sel.Breakdown["prefixCache"], 0.15*0.1) {
		t.Fatalf("higher prefix hit rate should win: rt=%s breakdown=%+v", sel.RT.ID, sel.Breakdown)
	}
	// missing metric → no prefix penalty (neutral)
	c := mkRt("c", rtOpts{kv: fp(30)})
	evals := EvaluateCandidates([]*Runtime{a, c}, cfg, now, 10000)
	for _, e := range evals {
		if e.RT.ID == "c" && (e.Breakdown["prefixCache"] != 0 || e.Fresh["prefixCacheHit"]) {
			t.Fatalf("missing prefix metric should be neutral: %+v", e)
		}
	}
}

func TestPrefixSoftHintRoutingGo(t *testing.T) {
	now := time.Now().UnixMilli()
	cfg := schedCfg()
	cfg.PrefixCache.Enabled = true
	cfg.PrefixCache.Weight = 0.5
	a := mkRt("a", rtOpts{kv: fp(30)})
	b := mkRt("b", rtOpts{kv: fp(30)})
	sel := SelectUpstream(SelectOptions{Candidates: []*Runtime{a, b}, ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000, PrefixID: "b"})
	if sel.RT.ID != "b" || sel.Reason != "prefix-cache" || !sel.PrefixCache {
		t.Fatalf("prefix hint should select b: %+v", sel)
	}
	// overloaded preferred instance must not stay sticky
	over := mkRt("b", rtOpts{kv: fp(95), waiting: fp(100)})
	sel = SelectUpstream(SelectOptions{Candidates: []*Runtime{a, over}, ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000, PrefixID: "b"})
	if sel.RT.ID != "a" || sel.PrefixCache {
		t.Fatalf("overloaded prefix target must yield to healthy upstream: %+v", sel)
	}
	// hard session affinity still wins over soft prefix hint
	sel = SelectUpstream(SelectOptions{Candidates: []*Runtime{a, b}, ReqTokens: 100, Scheduler: cfg, Now: now, StaleAfterMs: 10000, PrefixID: "b", AffinityID: "a"})
	if sel.RT.ID != "a" || sel.Reason != "affinity" {
		t.Fatalf("affinity should override prefix hint: %+v", sel)
	}
}
