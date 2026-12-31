package scheduler

import (
	"testing"

	"github.com/tangshunrong/airu-gateway/internal/config"
)

func TestSmartRoutingLatencyAndCostPenalties(t *testing.T) {
	cfg := config.DefaultScheduler()
	cfg.SmartRouting.LatencyWeight = 0.8
	cfg.SmartRouting.CostWeight = 0.5
	now := int64(1_700_000_000_000)
	mk := func(id string, latencySum int64, count int64, inCost, outCost float64) *Runtime {
		rt := CreateRuntime(&config.Upstream{ID: id, Name: id, BaseURL: "http://" + id, Enabled: true, Weight: 1, InputCostPer1M: inCost, OutputCostPer1M: outCost})
		rt.Counters.DurationSumMs = latencySum
		rt.Counters.DurationCount = count
		return rt
	}
	fastCheap := mk("fast", 100, 10, 1, 2)      // avg 10ms, cost cheap
	slowPricey := mk("slow", 900, 10, 100, 200) // avg 90ms, cost high
	evals := EvaluateCandidates([]*Runtime{slowPricey, fastCheap}, cfg, now, 10000)
	if len(evals) != 2 {
		t.Fatalf("evals: %d", len(evals))
	}
	var fast, slow *Eval
	for _, e := range evals {
		if e.RT.ID == "fast" {
			fast = e
		} else {
			slow = e
		}
	}
	if fast.Breakdown["latency"] <= 0 || slow.Breakdown["latency"] <= 0 {
		t.Fatalf("latency breakdown missing: fast=%+v slow=%+v", fast.Breakdown, slow.Breakdown)
	}
	if slow.Breakdown["latency"] <= fast.Breakdown["latency"] {
		t.Fatalf("slower upstream should have larger latency penalty: fast=%v slow=%v", fast.Breakdown["latency"], slow.Breakdown["latency"])
	}
	if slow.Breakdown["cost"] <= fast.Breakdown["cost"] {
		t.Fatalf("pricier upstream should have larger cost penalty: fast=%v slow=%v", fast.Breakdown["cost"], slow.Breakdown["cost"])
	}
	if fast.Score >= slow.Score {
		t.Fatalf("fast/cheap upstream should score lower: fast=%v slow=%v", fast.Score, slow.Score)
	}
	// Disabled weights must keep breakdown zero.
	cfg2 := config.DefaultScheduler()
	evals2 := EvaluateCandidates([]*Runtime{slowPricey, fastCheap}, cfg2, now, 10000)
	for _, e := range evals2 {
		if e.Breakdown["latency"] != 0 || e.Breakdown["cost"] != 0 {
			t.Fatalf("smart weights disabled should not penalize: %+v", e.Breakdown)
		}
	}
}

func TestSmartRoutingPromptTokensScalesCost(t *testing.T) {
	cfg := config.DefaultScheduler()
	cfg.SmartRouting.CostWeight = 1.0
	now := int64(1_700_000_000_000)
	a := CreateRuntime(&config.Upstream{ID: "a", Name: "A", BaseURL: "http://a", Enabled: true, Weight: 1})
	b := CreateRuntime(&config.Upstream{ID: "b", Name: "B", BaseURL: "http://b", Enabled: true, Weight: 1})
	evals := evaluateCandidatesWithPrompt([]*Runtime{a, b}, cfg, now, 10000, nil, 1000)
	for _, e := range evals {
		if e.Breakdown["cost"] != 0 {
			t.Fatalf("no upstream costs configured -> cost penalty must be 0: %+v", e.Breakdown)
		}
	}
}

func TestLatencySLOAutoWeightAndPenalty(t *testing.T) {
	cfg := config.DefaultScheduler()
	cfg.SmartRouting.SloAutoWeight = true
	cfg.SmartRouting.SloWeight = 2.0
	cfg.SmartRouting.SloMinSamples = 3
	now := int64(1_700_000_000_000)
	mk := func(id string, slo float64, avgMs int64, samples int64) *Runtime {
		rt := CreateRuntime(&config.Upstream{ID: id, Name: id, BaseURL: "http://" + id, Enabled: true, Weight: 1, LatencySloMs: slo})
		rt.Counters.DurationSumMs = avgMs * samples
		rt.Counters.DurationCount = samples
		return rt
	}
	slow := mk("slow", 100, 200, 5) // 2x SLO -> autoWeight 0.5, slo penalty 2.0
	fast := mk("fast", 100, 50, 5)  // 0.5x SLO -> autoWeight 2.0
	evals := EvaluateCandidates([]*Runtime{slow, fast}, cfg, now, 10000)
	var slowEv, fastEv *Eval
	for _, e := range evals {
		if e.RT.ID == "slow" {
			slowEv = e
		} else {
			fastEv = e
		}
	}
	if slowEv.AutoWeight >= slowEv.Weight || fastEv.AutoWeight <= fastEv.Weight {
		t.Fatalf("auto weights should adjust around SLO: slow=%v fast=%v", slowEv.AutoWeight, fastEv.AutoWeight)
	}
	if slowEv.Breakdown["slo"] <= 0 || fastEv.Breakdown["slo"] != 0 {
		t.Fatalf("slo breakdown wrong: slow=%v fast=%v", slowEv.Breakdown["slo"], fastEv.Breakdown["slo"])
	}
	if slowEv.Score <= fastEv.Score {
		t.Fatalf("slow SLO offender should score higher: slow=%v fast=%v", slowEv.Score, fastEv.Score)
	}
	if slowEv.AvgLatencyMs != 200 || fastEv.AvgLatencyMs != 50 {
		t.Fatalf("avg latency reporting wrong: slow=%v fast=%v", slowEv.AvgLatencyMs, fastEv.AvgLatencyMs)
	}
	// Insufficient samples -> no SLO penalty and no auto weight adjustment.
	few := mk("few", 100, 500, 2)
	evFew := EvaluateCandidates([]*Runtime{few}, cfg, now, 10000)[0]
	if evFew.AutoWeight != evFew.Weight || evFew.Breakdown["slo"] != 0 {
		t.Fatalf("insufficient samples must not trigger SLO logic: %+v", evFew)
	}
}
