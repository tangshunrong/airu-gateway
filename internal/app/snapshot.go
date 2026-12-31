package app

import (
	"fmt"
	"os"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

func roundMap(m map[string]float64, digits int) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = util.Round(v, digits)
	}
	return out
}

func roundMapAny(m map[string]float64, has map[string]bool, digits int) map[string]any {
	out := make(map[string]any, len(m)+3)
	for k, v := range m {
		if has != nil && !has[k] {
			out[k] = nil
			continue
		}
		out[k] = util.Round(v, digits)
	}
	return out
}

func ptrOrNil[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func (g *Gateway) buildSnapshot() map[string]any {
	now := time.Now().UnixMilli()
	listeners := g.getListeners()

	g.mu.RLock()
	cfg := g.cfg
	distStore := g.distributed
	jwtRt := g.jwtRuntime
	revision := g.revision
	startedAt := g.startedAt
	role := g.Role
	ver := util.Version
	_ = revision
	dsStatuses := map[string]DsStatus{}
	for id, st := range g.dsStatuses {
		if st != nil {
			dsStatuses[id] = *st
		}
	}
	runtimeList := make(map[string]*scheduler.Runtime, len(g.runtimes))
	for id, rt := range g.runtimes {
		runtimeList[id] = rt
	}
	if cfg == nil {
		g.mu.RUnlock()
		return map[string]any{"now": now, "version": ver, "role": role, "pid": os.Getpid(), "uptimeSec": 0, "models": []any{}, "upstreams": []any{}, "datasources": []any{}, "listeners": listeners}
	}
	schedCfg := cfg.Scheduler
	stale := cfg.Collector.StaleAfterMs
	allRts := make([]*scheduler.Runtime, 0, len(runtimeList))
	for _, rt := range runtimeList {
		allRts = append(allRts, rt)
	}
	enabledRts := make([]*scheduler.Runtime, 0, len(allRts))
	for _, rt := range allRts {
		if rt.Cfg != nil && rt.Cfg.Enabled {
			enabledRts = append(enabledRts, rt)
		}
	}
	var queueInfo map[string]scheduler.QueueSample
	if g.Pool != nil {
		queueInfo = g.Pool.QueueSnapshot()
	}
	evals := scheduler.EvaluateCandidatesWithQueues(enabledRts, schedCfg, now, stale, queueInfo)
	evalByID := map[string]*scheduler.Eval{}
	for _, ev := range evals {
		evalByID[ev.RT.ID] = ev
	}

	models := make([]map[string]any, 0, len(cfg.Models))
	for _, m := range cfg.Models {
		ms := g.Stats.GetModelSummary(m.Name, now)
		upIDs := append([]string{}, m.Upstreams...)
		enabledUps := []string{}
		for _, id := range m.Upstreams {
			if rt := runtimeList[id]; rt != nil && rt.Cfg != nil && rt.Cfg.Enabled {
				enabledUps = append(enabledUps, rt.ID)
			}
		}
		models = append(models, map[string]any{
			"name": m.Name, "enabled": m.Enabled, "note": m.Note, "upstreamModel": m.UpstreamModel, "upstreamModels": m.UpstreamModels,
			"canary": m.Canary, "costRouting": m.CostRouting, "weightedRouting": m.WeightedRouting, "tokenSchedule": m.TokenSchedule, "org": m.Org, "regions": m.Regions,
			"inputPricePer1M": m.InputPricePer1M, "outputPricePer1M": m.OutputPricePer1M,
			"cachedInputPricePer1M": ptrOrNil(m.CachedInputPricePer1M), "audioInputPricePer1M": m.AudioInputPricePer1M,
			"audioOutputPricePer1M": m.AudioOutputPricePer1M, "imagePrice": m.ImagePrice,
			"aliases":        m.Aliases,
			"maxConcurrency": ptrOrNil(m.MaxConcurrency), "requestTimeoutMs": ptrOrNil(m.RequestTimeoutMs),
			"idleTimeoutMs": ptrOrNil(m.IdleTimeoutMs), "activeModelConcurrency": g.modelConcurrencyActive(m.Name),
			"upstreams": upIDs, "enabledUpstreams": enabledUps,
			"activeRequests": ms.ActiveRequests, "activeStreams": ms.ActiveStreams,
			"activeTokens": ms.ActiveTokens, "completed": ms.Completed, "success": ms.Success,
			"errors": ms.Errors, "clientAborts": ms.ClientAborts,
			"requests1m": ms.Requests1m, "qps1m": ms.Qps1m, "avgTtftMs1m": ptrOrNil(ms.AvgTtftMs1m),
		})
	}

	upstreams := make([]map[string]any, 0, len(cfg.Upstreams))
	for i := range cfg.Upstreams {
		up := &cfg.Upstreams[i]
		rt := runtimeList[up.ID]
		if rt == nil {
			continue
		}
		ev := evalByID[up.ID]
		metrics := map[string]any{}
		type msnap struct {
			value  any
			at     any
			ageMs  any
			source string
			fresh  bool
		}
		snaps := map[string]msnap{}
		for _, key := range scheduler.MetricKeys {
			m := rt.Metrics[key]
			at := int64(0)
			var value any
			source := ""
			if m != nil {
				at = m.At
				if m.Value != nil {
					value = *m.Value
				}
				source = m.Source
			}
			fresh := scheduler.IsFresh(m, now, stale)
			var atVal any
			var ageVal any
			if at > 0 {
				atVal = at
				age := now - at
				if age < 0 {
					age = 0
				}
				ageVal = age
			}
			snaps[key] = msnap{value: value, at: atVal, ageMs: ageVal, source: source, fresh: fresh}
			metrics[key] = map[string]any{"value": value, "at": atVal, "ageMs": ageVal, "source": source, "fresh": fresh}
		}
		engineKeys := []string{"kvCache", "waiting", "running", "prefixCacheHit"}
		engineFresh := false
		engineHasValue := false
		engineSrc := ""
		for _, k := range engineKeys {
			if snaps[k].fresh {
				engineFresh = true
				if engineSrc == "" && snaps[k].source != "" {
					engineSrc = snaps[k].source
				}
			}
			if snaps[k].value != nil {
				engineHasValue = true
			}
		}
		npuFresh := snaps["npuUtil"].fresh || snaps["npuHbm"].fresh || snaps["npuTemp"].fresh
		vllmSource := "none"
		if engineSrc != "" {
			vllmSource = engineSrc
		} else if engineHasValue {
			vllmSource = "stale"
		}
		monitor := up.Monitor
		monitorConfigured := monitor.NpuEnabled || monitor.VllmMode != "off"
		status := "ok"
		statusText := "正常"
		if !up.Enabled {
			status = "disabled"
			statusText = "已停用"
		} else if now < rt.CooldownUntil {
			status = "cooling"
			statusText = "故障冷却"
		} else if ev != nil && ev.Overloaded {
			status = "overloaded"
			statusText = "过载"
		} else if !monitorConfigured {
			status = "local"
			statusText = "未配置监控·本地估算"
		} else if !engineFresh && !npuFresh {
			status = "degraded"
			if monitor.VllmMode == "off" {
				statusText = "NPU 监控失联·本地兜底"
			} else {
				statusText = "监控失联·本地兜底"
			}
		}
		modelsUsing := []string{}
		for _, m := range cfg.Models {
			if contains(m.Upstreams, up.ID) {
				modelsUsing = append(modelsUsing, m.Name)
			}
		}
		npuSourceName := ""
		if monitor.NpuSourceID != "" {
			for _, ds := range cfg.Datasources {
				if ds.ID == monitor.NpuSourceID {
					npuSourceName = ds.Name
					break
				}
			}
		}
		vllmSourceName := ""
		if monitor.VllmSourceID != "" {
			for _, ds := range cfg.Datasources {
				if ds.ID == monitor.VllmSourceID {
					vllmSourceName = ds.Name
					break
				}
			}
		}
		overloadReasons := []string{}
		overloadLabels := []string{}
		var scoreVal, rawScoreVal, autoWeightVal, avgLatencyVal any
		var breakdownVal, effectiveVal, freshVal any
		overloaded := false
		if ev != nil {
			overloaded = ev.Overloaded
			overloadReasons = append(overloadReasons, ev.OverloadReasons...)
			for _, r := range ev.OverloadReasons {
				if label, ok := scheduler.OverloadLabels[r]; ok {
					overloadLabels = append(overloadLabels, label)
				} else {
					overloadLabels = append(overloadLabels, r)
				}
			}
			scoreVal = util.Round(ev.Score, 4)
			rawScoreVal = util.Round(ev.RawScore, 4)
			autoWeightVal = util.Round(ev.AutoWeight, 4)
			avgLatencyVal = util.Round(ev.AvgLatencyMs, 2)
			breakdownVal = roundMap(ev.Breakdown, 4)
			effectiveVal = roundMapAny(ev.Effective, ev.HasEffective, 4)
			freshVal = ev.Fresh
		}
		var lastErrorAt any
		if rt.LastErrorAt > 0 {
			lastErrorAt = rt.LastErrorAt
		}
		var lastDirectAt any
		if rt.LastDirectAt > 0 {
			lastDirectAt = rt.LastDirectAt
		}
		var lastDirectLatency any
		if rt.LastDirectLatencyMs != nil {
			lastDirectLatency = *rt.LastDirectLatencyMs
		}
		var avgTtft any
		if rt.Counters.TtftCount > 0 {
			avgTtft = util.Round(float64(rt.Counters.TtftSum)/float64(rt.Counters.TtftCount), 0)
		}
		coolRemain := rt.CooldownUntil - now
		if coolRemain < 0 {
			coolRemain = 0
		}
		var poolSnap any
		if g.Pool != nil {
			poolSnap = g.Pool.StatsWithHealth(rt, cfg, now, ComputePoolHealthCap(rt, cfg, now))
		}
		upstreams = append(upstreams, map[string]any{
			"id": rt.ID, "name": rt.Cfg.Name, "baseUrl": rt.Cfg.BaseURL,
			"enabled": rt.Cfg.Enabled, "weight": rt.Cfg.Weight, "models": modelsUsing,
			"inputCostPer1M": rt.Cfg.InputCostPer1M, "outputCostPer1M": rt.Cfg.OutputCostPer1M,
			"maxRpm": rt.Cfg.MaxRPM, "maxTpm": rt.Cfg.MaxTPM, "maxConcurrency": rt.Cfg.MaxConcurrency,
			"requestTimeoutMs": ptrOrNil(rt.Cfg.RequestTimeoutMs), "idleTimeoutMs": ptrOrNil(rt.Cfg.IdleTimeoutMs),
			"outlierUntil": rt.OutlierUntil, "org": rt.Cfg.Org, "region": rt.Cfg.Region,
			"status": status, "statusText": statusText,
			"overloaded": overloaded, "overloadReasons": overloadReasons, "overloadLabels": overloadLabels,
			"cooling": now < rt.CooldownUntil, "cooldownRemainingMs": coolRemain,
			"consecutiveFailures": rt.ConsecutiveFailures, "lastError": rt.LastError, "lastErrorAt": lastErrorAt,
			"score": scoreVal, "rawScore": rawScoreVal, "breakdown": breakdownVal, "effective": effectiveVal, "fresh": freshVal,
			"autoWeight": autoWeightVal, "avgLatencyMs": avgLatencyVal, "latencySloMs": rt.Cfg.LatencySloMs, "latencySamples": rt.Counters.DurationCount,
			"inflightRequests": rt.InflightRequests, "inflightTokens": rt.InflightTokens,
			"pool":    poolSnap,
			"metrics": metrics,
			"telemetry": map[string]any{
				"vllmSource": vllmSource, "npuSource": map[bool]string{true: "prom", false: "none"}[npuFresh],
				"directOk": rt.DirectOk, "directError": rt.DirectError,
				"lastDirectAt": lastDirectAt, "lastDirectLatencyMs": lastDirectLatency,
				"vllmMode": monitor.VllmMode,
			},
			"counters": map[string]any{
				"attempts": rt.Counters.Attempts, "errors": rt.Counters.Errors,
				"tokens": rt.Counters.Tokens, "avgTtftMs": avgTtft,
			},
			"monitor": map[string]any{
				"npuEnabled": monitor.NpuEnabled, "npuSourceId": monitor.NpuSourceID,
				"npuTarget": monitor.NpuTarget, "npuChips": monitor.NpuChips,
				"vllmMode": monitor.VllmMode, "vllmMatchMode": monitor.VllmMatchMode,
				"vllmSourceId": monitor.VllmSourceID, "vllmTarget": monitor.VllmTarget,
				"metricsUrl":    monitor.MetricsURL,
				"npuSourceName": npuSourceName, "vllmSourceName": vllmSourceName,
			},
		})
	}

	datasources := make([]map[string]any, 0, len(cfg.Datasources))
	for _, ds := range cfg.Datasources {
		st, ok := dsStatuses[ds.ID]
		if !ok {
			st = DsStatus{}
		}
		var lastOkAt, lastErrorAt, lastLatency any
		if st.LastOkAt > 0 {
			lastOkAt = st.LastOkAt
		}
		if st.LastErrorAt > 0 {
			lastErrorAt = st.LastErrorAt
		}
		if st.LastLatencyMs != nil {
			lastLatency = *st.LastLatencyMs
		}
		healthy := any(nil)
		if st.TotalQueries > 0 {
			if st.LastError == "" {
				healthy = true
			} else {
				healthy = false
			}
		}
		datasources = append(datasources, map[string]any{
			"id": ds.ID, "name": ds.Name, "url": ds.URL, "auth": ds.Auth,
			"lastOkAt": lastOkAt, "lastError": st.LastError, "lastErrorAt": lastErrorAt,
			"lastWarning": st.LastWarning, "lastLatencyMs": lastLatency,
			"totalQueries": st.TotalQueries, "failedQueries": st.FailedQueries, "healthy": healthy,
		})
	}
	totals := g.Stats.GetSummary(now)
	weights := schedCfg.Weights
	fullScale := schedCfg.FullScale
	thresholds := schedCfg.Thresholds
	schedOut := map[string]any{
		"weights": map[string]any{
			"kvCache": weights.KvCache, "waiting": weights.Waiting, "running": weights.Running,
			"npuUtil": weights.NpuUtil, "npuHbm": weights.NpuHbm, "npuTemp": weights.NpuTemp, "inflight": weights.Inflight,
			"queue": weights.Queue, "prefixCache": weights.PrefixCache,
		},
		"fullScale": map[string]any{"waiting": fullScale.Waiting, "running": fullScale.Running},
		"thresholds": map[string]any{
			"kvCache": thresholds.KvCache, "waiting": thresholds.Waiting,
			"npuUtil": thresholds.NpuUtil, "npuHbm": thresholds.NpuHbm, "npuTemp": thresholds.NpuTemp,
		},
		"tempWarn": schedCfg.TempWarn, "longContextThreshold": schedCfg.LongContextThreshold,
		"inflightTokenCapacity": schedCfg.InflightTokenCapacity, "maxAttempts": schedCfg.MaxAttempts,
		"retryOnStatuses": schedCfg.RetryOnStatuses, "failureCooldownMs": schedCfg.FailureCooldownMs,
		"smartRouting": schedCfg.SmartRouting,
	}
	g.mu.RUnlock()

	uptimeSec := int64(0)
	if startedAt > 0 {
		uptimeSec = (now - startedAt) / 1000
		if uptimeSec < 0 {
			uptimeSec = 0
		}
	}
	health := g.GetHealth()
	worker, _ := health["worker"].(map[string]any)
	issues := []string{}
	if arr, ok := worker["issues"].([]string); ok {
		issues = arr
	}
	healthOut := map[string]any{
		"ok": health["ok"], "issues": issues,
		"eventLoopLagMs": worker["eventLoopLagMs"], "rssMb": worker["rssMb"],
		"heapUsedMb": worker["heapUsedMb"], "heapTotalMb": worker["heapTotalMb"],
	}
	_ = fmt.Sprint
	_ = config.DefaultConfig
	var rateLimit any
	if g.RateLimiter != nil {
		rateLimit = g.RateLimiter.Snapshot(now)
	}
	var report any
	if g.Recorder != nil {
		report = g.Recorder.StatusBrief(now)
	}
	var ipBlock any
	if g.IPBlock != nil {
		ipBlock = g.IPBlock.Snapshot()
	}
	var lowPriorityIps any
	if g.LowPriority != nil {
		lowPriorityIps = g.LowPriority.Snapshot()
	}
	var vip any
	if g.VIP != nil {
		vip = g.VIP.Snapshot()
	}
	var apiKeys any
	if g.APIKeys != nil {
		active, revoked, expired, total := g.APIKeys.Stats()
		list := g.APIKeys.List()
		records := make([]map[string]any, 0, len(list))
		expiringSoon := 0
		for _, k := range list {
			if k.ExpiringSoon {
				expiringSoon++
			}
			records = append(records, map[string]any{
				"id": k.ID, "name": k.Name, "active": k.Active, "expiresAt": k.ExpiresAt,
				"requests": k.Requests, "tokens": k.Tokens, "promptTokens": k.PromptTokens, "completionTokens": k.CompletionTokens,
				"costUsd": k.CostUsd, "dailyCostUsd": k.DailyCostUsd, "monthlyCostUsd": k.MonthlyCostUsd,
				"team": k.Team, "org": k.Org, "errors": k.Errors,
			})
		}
		apiKeys = map[string]any{
			"active": active, "revoked": revoked, "expired": expired, "total": total,
			"expiringSoon": expiringSoon, "records": records,
		}
	}
	var cache any
	if g.Cache != nil {
		cache = g.Cache.Snapshot()
	}
	var distributed any
	if distStore != nil {
		distributed = map[string]any{
			"enabled": true, "backend": "redis", "errors": distStore.Errors(),
			"sharedAudit": true, "sharedLedger": true, "sharedAPIKeyStats": true,
			"sharedSessions": g.Auth != nil, "sharedReports": g.Recorder != nil,
		}
	}
	leaderSnap := map[string]any{"enabled": false}
	if g.Cluster != nil {
		leaderSnap = g.Cluster.LeaderStatus()
	}
	var discoverySnap any
	if g.modelDisc != nil {
		discoverySnap = g.modelDisc.Snapshot()
	}
	var jwtSnap any
	if jwtRt != nil {
		st := jwtRt.Stats()
		jwtSnap = map[string]any{
			"enabled": true, "issuer": jwtRt.Config().Issuer, "jwksUrl": jwtRt.Config().JWKSURL,
			"keyCount": st.KeyCount, "keyIds": st.KeyIDs, "fetchTotal": st.FetchTotal, "fetchSuccess": st.FetchSuccess,
			"fetchFailure": st.FetchFailure, "cacheHits": st.CacheHits, "cacheMisses": st.CacheMisses,
			"unknownKidRefreshes": st.UnknownKidRefreshes, "verifySuccess": st.VerifySuccess, "verifyFailure": st.VerifyFailure,
			"lastAttemptAt": st.LastAttemptAt, "lastSuccessAt": st.LastSuccessAt, "lastError": st.LastError,
			"refreshSec": st.RefreshSec, "hasJwks": st.HasJWKS,
		}
	}
	return map[string]any{
		"now": now, "version": util.Version, "role": role, "pid": os.Getpid(), "configRevision": revision,
		"timeSchedule": timeScheduleStatusAt(cfg, time.UnixMilli(now)),
		"uptimeSec":    uptimeSec, "health": healthOut,
		"totals": totals, "listeners": listeners, "models": models,
		"upstreams": upstreams, "datasources": datasources,
		"rateLimit": rateLimit, "report": report, "ipBlock": ipBlock, "lowPriorityIps": lowPriorityIps, "vip": vip, "apiKeys": apiKeys, "cache": cache, "distributed": distributed, "jwtAuth": jwtSnap, "modelDiscovery": discoverySnap, "leader": leaderSnap,
		"watchdog": health["watchdog"], "scheduler": schedOut,
	}
}
