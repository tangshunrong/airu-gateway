package app

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
)

type hedgeMeta struct {
	rt    *scheduler.Runtime
	route *config.ModelRoute
}

type hedgeAttempt struct {
	idx         int
	rt          *scheduler.Runtime
	route       *config.ModelRoute
	writer      *bufferedResponseWriter
	cancel      context.CancelFunc
	releasePool func()
	upLease     *upstreamLease
	promptToks  int
	startedAt   int64
	done        bool
	cleaned     bool
}

type hedgeResult struct {
	idx int
	res proxyResult
}

func (g *Gateway) cleanupHedgeAttempt(a *hedgeAttempt, tokensOut int) {
	if a == nil || a.cleaned {
		return
	}
	a.cleaned = true
	if a.cancel != nil {
		a.cancel()
	}
	if a.releasePool != nil {
		a.releasePool()
		a.releasePool = nil
	}
	if a.upLease != nil && g.upstreamLimiter != nil {
		g.upstreamLimiter.Release(a.upLease, tokensOut, time.Now().UnixMilli())
		a.upLease = nil
	}
	g.mu.Lock()
	if a.rt != nil {
		a.rt.InflightRequests--
		if a.rt.InflightRequests < 0 {
			a.rt.InflightRequests = 0
		}
		a.rt.InflightTokens -= a.promptToks
		if a.rt.InflightTokens < 0 {
			a.rt.InflightTokens = 0
		}
	}
	g.mu.Unlock()
}

// tryHedgedNonStream runs up to maxParallel non-streaming attempts, launching additional attempts
// after hedging.delayMs, and returns as soon as one attempt produces a non-error response.
// It returns false without writing anything when no attempt succeeded or hedging is ineligible,
// letting the caller fall back to the regular attempt loop.
func (g *Gateway) tryHedgedNonStream(
	w http.ResponseWriter, r *http.Request,
	cfg *config.Config, route *config.ModelRoute,
	candidates []*scheduler.Runtime, candidateRoute map[string]*config.ModelRoute, candidateTier map[string]int,
	rawBody []byte, rawInfo AnalyzeResult, sendBody []byte, info AnalyzeResult,
	rawPath, search string,
	tokens int, keyRec APIKeyRecord, hasKeyRec bool,
	clientIP, traceID string, isVip, isLowPriority bool, idleOverrideMs float64,
	affinityKey, prefixKey, affinityID, prefixID string,
	finish func(rt *scheduler.Runtime, rte *config.ModelRoute, res proxyResult, attempt int),
) bool {
	if g == nil || cfg == nil || route == nil || len(candidates) < 2 {
		return false
	}
	hedgeCfg := cfg.Scheduler.Hedging
	if !hedgeCfg.Enabled {
		return false
	}
	maxParallel := int(hedgeCfg.MaxParallel)
	if maxParallel < 2 {
		maxParallel = 2
	}
	if maxParallel > 4 {
		maxParallel = 4
	}
	// Pick the best candidates using the normal scheduler scoring.
	var metas []hedgeMeta
	remaining := append([]*scheduler.Runtime(nil), candidates...)
	var queueInfo map[string]scheduler.QueueSample
	if cfg.DynamicPool.Enabled && g.Pool != nil {
		queueInfo = g.Pool.QueueSnapshot()
	}
	for len(metas) < maxParallel && len(remaining) > 0 {
		g.mu.Lock()
		sel := g.Scheduler.Select(scheduler.SelectOptions{
			Candidates: remaining, ReqTokens: tokens, Scheduler: cfg.Scheduler,
			Now: time.Now().UnixMilli(), StaleAfterMs: cfg.Collector.StaleAfterMs,
			AffinityID: affinityID, PrefixID: prefixID, QueueInfo: queueInfo, CandidateTier: candidateTier,
		})
		g.mu.Unlock()
		if sel == nil {
			break
		}
		rte := candidateRoute[sel.RT.ID]
		if rte == nil {
			rte = route
		}
		metas = append(metas, hedgeMeta{rt: sel.RT, route: rte})
		next := remaining[:0]
		for _, c := range remaining {
			if c.ID != sel.RT.ID {
				next = append(next, c)
			}
		}
		remaining = next
	}
	if len(metas) < 2 {
		return false
	}
	delay := time.Duration(hedgeCfg.DelayMs) * time.Millisecond
	if delay <= 0 {
		delay = 500 * time.Millisecond
	}
	results := make(chan hedgeResult, len(metas))
	attempts := make([]*hedgeAttempt, len(metas))
	launched := 0
	inFlight := 0

	startNext := func() bool {
		for launched < len(metas) {
			idx := launched
			launched++
			meta := metas[idx]
			rt := meta.rt
			if rt == nil || rt.Cfg == nil || !rt.Cfg.Enabled {
				continue
			}
			a := &hedgeAttempt{idx: idx, rt: rt, route: meta.route, writer: newBufferedResponseWriter(), promptToks: tokens, startedAt: time.Now().UnixMilli()}
			g.mu.Lock()
			rt.InflightRequests++
			rt.InflightTokens += tokens
			rt.Counters.Attempts++
			rt.Counters.Tokens += int64(tokens)
			g.mu.Unlock()
			if cfg.DynamicPool.Enabled && g.Pool != nil {
				rel, perr := g.Pool.AcquireWithModel(r.Context(), rt, cfg, meta.route.Name, isVip, isLowPriority)
				if perr != nil {
					g.cleanupHedgeAttempt(a, 0)
					if g.Logger != nil {
						msg := perr.Error()
						g.Logger.Proxy("warn", fmt.Sprintf("[对冲] [%s] 实例「%s」连接池排队失败，跳过：%s", traceID, g.runtimeName(rt), msg), map[string]any{"ip": clientIP})
					}
					continue
				}
				a.releasePool = rel
			}
			if g.upstreamLimiter != nil {
				ulease, ureason, uok := g.upstreamLimiter.Admit(rt.Cfg, int64(tokens), time.Now().UnixMilli())
				if !uok {
					g.cleanupHedgeAttempt(a, 0)
					if g.Logger != nil {
						g.Logger.Proxy("warn", fmt.Sprintf("[对冲] [%s] 实例「%s」%s，跳过", traceID, g.runtimeName(rt), ureason), map[string]any{"ip": clientIP})
					}
					continue
				}
				a.upLease = ulease
			}
			attemptBody := sendBody
			if b2, _, changed := buildRouteBody(rawBody, rawInfo, meta.route, rt.ID); changed {
				attemptBody = b2
			}
			attemptIdle := idleOverrideMs
			if meta.route != route && meta.route.IdleTimeoutMs != nil && *meta.route.IdleTimeoutMs > 0 {
				attemptIdle = *meta.route.IdleTimeoutMs
			}
			if rt.Cfg.IdleTimeoutMs != nil && *rt.Cfg.IdleTimeoutMs > 0 {
				attemptIdle = *rt.Cfg.IdleTimeoutMs
			}
			ctx := r.Context()
			var cancel context.CancelFunc
			if rt.Cfg.RequestTimeoutMs != nil && *rt.Cfg.RequestTimeoutMs > 0 {
				ctx, cancel = context.WithTimeout(ctx, time.Duration(*rt.Cfg.RequestTimeoutMs)*time.Millisecond)
			} else {
				ctx, cancel = context.WithCancel(ctx)
			}
			a.cancel = cancel
			attempts[idx] = a
			inFlight++
			g.Stats.IncAttempt()
			attemptIdx := idx + 1
			attemptStart := time.Now().UnixMilli()
			go func(a *hedgeAttempt, attemptBody []byte, attemptIdle float64, ctx context.Context) {
				res := g.forwardOnce(r.WithContext(ctx), a.writer, a.rt, attemptBody, rawPath, search, traceID, attemptIdx, attemptStart, false, route.Name, attemptIdle)
				results <- hedgeResult{idx: a.idx, res: res}
			}(a, attemptBody, attemptIdle, ctx)
			return true
		}
		return false
	}
	if !startNext() {
		return false
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	timerC := timer.C
	var winner *hedgeAttempt
	var winnerRes proxyResult

waitLoop:
	for {
		select {
		case out := <-results:
			inFlight--
			a := attempts[out.idx]
			if a != nil {
				a.done = true
			}
			if out.res.kind == "done" && !out.res.upstreamError {
				winner = a
				winnerRes = out.res
				break waitLoop
			}
			if inFlight == 0 && (launched >= len(metas) || timerC == nil) {
				break waitLoop
			}
		case <-timerC:
			if startNext() {
				timer.Reset(delay)
				timerC = timer.C
			} else {
				timerC = nil
			}
		case <-r.Context().Done():
			for _, a := range attempts {
				if a != nil {
					g.cleanupHedgeAttempt(a, 0)
				}
			}
			return false
		}
		if inFlight == 0 && launched >= len(metas) {
			break
		}
	}
	if winner == nil {
		for _, a := range attempts {
			if a != nil {
				if a.cancel != nil {
					a.cancel()
				}
				g.cleanupHedgeAttempt(a, 0)
			}
		}
		return false
	}
	// Cancel losers and wait briefly for their goroutines to unwind.
	pending := 0
	for _, a := range attempts {
		if a == nil || a == winner {
			continue
		}
		if a.cancel != nil {
			a.cancel()
		}
		if !a.done {
			pending++
		}
	}
	if pending > 0 {
		deadline := time.NewTimer(1500 * time.Millisecond)
		for pending > 0 {
			select {
			case out := <-results:
				if attempts[out.idx] != nil {
					attempts[out.idx].done = true
				}
				pending--
			case <-deadline.C:
				pending = 0
			}
		}
		deadline.Stop()
	}
	tokensOut := 0
	if winnerRes.status >= 200 && winnerRes.status < 400 && winnerRes.CompletionTokens > 0 {
		tokensOut = winnerRes.CompletionTokens
	}
	for _, a := range attempts {
		if a == nil {
			continue
		}
		out := 0
		if a == winner {
			out = tokensOut
		}
		g.cleanupHedgeAttempt(a, out)
	}
	rt := winner.rt
	elapsedMs := time.Now().UnixMilli() - winner.startedAt
	if elapsedMs < 0 {
		elapsedMs = 0
	}
	g.mu.Lock()
	if winnerRes.status >= 200 && winnerRes.status < 400 {
		rt.Counters.DurationSumMs += elapsedMs
		rt.Counters.DurationCount++
	}
	g.mu.Unlock()
	if winnerRes.status >= 200 && winnerRes.status < 400 {
		g.recordUpstreamOutcome(rt, true, cfg, clientIP)
		g.markHealthy(rt)
	} else {
		g.recordUpstreamOutcome(rt, false, cfg, clientIP)
	}
	cp := winner.writer
	if cp.status == 0 {
		if winnerRes.status != 0 {
			cp.status = winnerRes.status
		} else {
			cp.status = http.StatusOK
		}
	}
	if cp.header == nil {
		cp.header = http.Header{}
	}
	cp.header.Set("X-Gateway-Upstream-Id", rt.ID)
	cp.header.Set("X-Gateway-Upstream-Name", urlQueryEscape(g.runtimeName(rt)))
	cp.header.Set("X-Gateway-Model", urlQueryEscape(route.Name))
	cp.header.Set("X-Gateway-Trace-Id", traceID)
	cp.header.Set("X-Gateway-Attempt", "1")
	cp.header.Set("X-Gateway-Hedge", "true")
	nowMs := time.Now().UnixMilli()
	if affinityKey != "" && g.Affinity != nil {
		g.Affinity.Set(affinityKey, rt.ID, nowMs)
	}
	if prefixKey != "" && g.PrefixCache != nil {
		g.PrefixCache.Set(prefixKey, rt.ID, nowMs)
	}
	if g.Logger != nil {
		g.Logger.Proxy("info", fmt.Sprintf("[对冲] [%s] model=%s 对冲请求命中实例「%s」", traceID, route.Name, g.runtimeName(rt)), map[string]any{"ip": clientIP, "upstreamId": rt.ID})
	}
	if err := copyBufferedResponse(w, cp, ""); err != nil && r.Context().Err() == nil {
		winnerRes.clientAborted = true
	}
	if winnerRes.status == 0 {
		winnerRes.status = cp.status
	}
	finish(rt, winner.route, winnerRes, 1)
	return true
}
