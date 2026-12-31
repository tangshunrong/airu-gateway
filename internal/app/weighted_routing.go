package app

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
)

// weightedRRState holds smooth weighted round-robin residual credits for a model route.
type weightedRRState struct {
	sig     string
	current map[string]float64
}

func weightedStateSig(weights map[string]float64) string {
	ids := make([]string, 0, len(weights))
	for id := range weights {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var b strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&b, "%s=%g;", id, weights[id])
	}
	return b.String()
}

// pickWeightedRuntime returns the strict weighted-round-robin pick for the current
// highest-priority candidate tier when its model route has weightedRouting enabled.
// It returns nil when normal load-score scheduling should be used instead.
func (g *Gateway) pickWeightedRuntime(remaining []*scheduler.Runtime, candidateRoute map[string]*config.ModelRoute, candidateTier map[string]int, now int64) *scheduler.Runtime {
	if g == nil || len(remaining) == 0 {
		return nil
	}
	tierOf := func(rt *scheduler.Runtime) int {
		if candidateTier == nil {
			return 0
		}
		if t, ok := candidateTier[rt.ID]; ok {
			return t
		}
		return 0
	}
	minTier := tierOf(remaining[0])
	for _, rt := range remaining[1:] {
		if t := tierOf(rt); t < minTier {
			minTier = t
		}
	}
	tierCands := make([]*scheduler.Runtime, 0, len(remaining))
	for _, rt := range remaining {
		if tierOf(rt) == minTier {
			tierCands = append(tierCands, rt)
		}
	}
	if len(tierCands) == 0 {
		return nil
	}
	var route *config.ModelRoute
	for _, rt := range tierCands {
		rte := candidateRoute[rt.ID]
		if rte == nil {
			return nil
		}
		if route == nil {
			route = rte
		} else if route.Name != rte.Name {
			return nil
		}
	}
	if route == nil || !route.WeightedRouting.Enabled {
		return nil
	}
	return g.weightedSWRR(route, tierCands, now)
}

type weightedCandidate struct {
	rt     *scheduler.Runtime
	weight float64
}

// weightedSWRR implements classic smooth weighted round-robin (nginx-style):
// over a full cycle the selections match the configured weights exactly while
// interleaving instances instead of sending contiguous batches.
func (g *Gateway) weightedSWRR(route *config.ModelRoute, candidates []*scheduler.Runtime, now int64) *scheduler.Runtime {
	weights := route.WeightedRouting.Weights
	all := make([]weightedCandidate, 0, len(candidates))
	for _, rt := range candidates {
		if rt == nil || rt.Cfg == nil || !rt.Cfg.Enabled {
			continue
		}
		w := weights[rt.ID]
		if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
			continue
		}
		all = append(all, weightedCandidate{rt: rt, weight: w})
	}
	if len(all) == 0 {
		return nil
	}
	healthy := make([]weightedCandidate, 0, len(all))
	for _, c := range all {
		if now >= c.rt.CooldownUntil {
			healthy = append(healthy, c)
		}
	}
	pool := healthy
	if len(pool) == 0 {
		pool = all
	}
	sig := weightedStateSig(weights)
	g.weightedMu.Lock()
	defer g.weightedMu.Unlock()
	if g.weightedRR == nil {
		g.weightedRR = map[string]*weightedRRState{}
	}
	st := g.weightedRR[route.Name]
	if st == nil || st.sig != sig {
		st = &weightedRRState{sig: sig, current: map[string]float64{}}
		g.weightedRR[route.Name] = st
	}
	total := 0.0
	for i := range pool {
		st.current[pool[i].rt.ID] += pool[i].weight
		total += pool[i].weight
	}
	best := 0
	for i := 1; i < len(pool); i++ {
		if st.current[pool[i].rt.ID] > st.current[pool[best].rt.ID] {
			best = i
		}
	}
	st.current[pool[best].rt.ID] -= total
	return pool[best].rt
}
