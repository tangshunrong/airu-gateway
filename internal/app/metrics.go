package app

import (
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	requestDurationBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}
	ttftBuckets            = []float64{0.02, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30}
)

type histData struct {
	counts []uint64
	sum    float64
	count  uint64
}

func newHist(buckets []float64) *histData {
	return &histData{counts: make([]uint64, len(buckets))}
}

func (h *histData) observe(buckets []float64, v float64) {
	if v < 0 {
		v = 0
	}
	h.sum += v
	h.count++
	for i, b := range buckets {
		if v <= b {
			h.counts[i]++
		}
	}
}

type AppMetrics struct {
	mu            sync.Mutex
	requests      map[string]uint64
	reqDuration   map[string]*histData
	ttftHist      map[string]*histData
	rateLimited   map[string]uint64
	poolFailures  map[string]uint64
	httpRequests  map[string]uint64
	httpDuration  map[string]*histData
	configReloads map[string]uint64
	guardrails    map[string]uint64
	auditShip     map[string]uint64
}

func NewAppMetrics() *AppMetrics {
	return &AppMetrics{
		requests: map[string]uint64{}, reqDuration: map[string]*histData{}, ttftHist: map[string]*histData{},
		rateLimited: map[string]uint64{}, poolFailures: map[string]uint64{},
		httpRequests: map[string]uint64{}, httpDuration: map[string]*histData{}, configReloads: map[string]uint64{},
		guardrails: map[string]uint64{}, auditShip: map[string]uint64{},
	}
}

// ObserveHTTP records one non-inference (admin/dashboard/asset) HTTP request.
func (m *AppMetrics) ObserveHTTP(method, pathGroup string, status int, duration time.Duration) {
	if m == nil {
		return
	}
	statusStr := strconv.Itoa(status)
	key := labelPair("method", method) + "," + labelPair("path", pathGroup) + "," + labelPair("status", statusStr)
	histKey := labelPair("method", method) + "," + labelPair("path", pathGroup)
	m.mu.Lock()
	m.httpRequests[key]++
	h := m.httpDuration[histKey]
	if h == nil {
		h = newHist(requestDurationBuckets)
		m.httpDuration[histKey] = h
	}
	h.observe(requestDurationBuckets, duration.Seconds())
	m.mu.Unlock()
}

// IncGuardrail counts guardrail/hook outcomes by name and action.
func (m *AppMetrics) IncGuardrail(guardrail, action string) {
	if m == nil {
		return
	}
	key := labelPair("guardrail", guardrail) + "," + labelPair("action", action)
	m.mu.Lock()
	m.guardrails[key]++
	m.mu.Unlock()
}

// IncAuditShip counts external audit shipping outcomes (success/failure/dropped).
func (m *AppMetrics) IncAuditShip(result string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.auditShip[labelPair("result", result)]++
	m.mu.Unlock()
}

// IncConfigReload counts configuration apply results (success/failure).
func (m *AppMetrics) IncConfigReload(ok bool) {
	if m == nil {
		return
	}
	res := "failure"
	if ok {
		res = "success"
	}
	m.mu.Lock()
	m.configReloads[labelPair("result", res)]++
	m.mu.Unlock()
}

func metricLabelValue(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\n", "\\n")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	return s
}

func labelPair(k, v string) string { return k + `="` + metricLabelValue(v) + `"` }

// ObserveInference records one finished inference request (including failed/aborted attempts).
func (m *AppMetrics) ObserveInference(model, upstream string, status int, stream bool, duration time.Duration, ttftMs *float64) {
	if m == nil {
		return
	}
	streamStr := "false"
	if stream {
		streamStr = "true"
	}
	statusStr := strconv.Itoa(status)
	base := labelPair("model", model) + "," + labelPair("upstream", upstream) + "," + labelPair("status", statusStr) + "," + labelPair("stream", streamStr)
	histKey := labelPair("model", model) + "," + labelPair("upstream", upstream) + "," + labelPair("stream", streamStr)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[base]++
	h := m.reqDuration[histKey]
	if h == nil {
		h = newHist(requestDurationBuckets)
		m.reqDuration[histKey] = h
	}
	h.observe(requestDurationBuckets, duration.Seconds())
	if ttftMs != nil {
		th := m.ttftHist[histKey]
		if th == nil {
			th = newHist(ttftBuckets)
			m.ttftHist[histKey] = th
		}
		th.observe(ttftBuckets, *ttftMs/1000.0)
	}
}

func (m *AppMetrics) IncRateLimited(code, scope string) {
	if m == nil {
		return
	}
	key := labelPair("code", code) + "," + labelPair("scope", scope)
	m.mu.Lock()
	m.rateLimited[key]++
	m.mu.Unlock()
}

func (m *AppMetrics) IncPoolFailure(code, upstream string) {
	if m == nil {
		return
	}
	key := labelPair("code", code) + "," + labelPair("upstream", upstream)
	m.mu.Lock()
	m.poolFailures[key]++
	m.mu.Unlock()
}

func writeMetricHeader(b *strings.Builder, name, typ, help string) {
	b.WriteString("# HELP " + name + " " + help + "\n")
	b.WriteString("# TYPE " + name + " " + typ + "\n")
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asList(v any) []map[string]any {
	arr, ok := v.([]map[string]any)
	if ok {
		return arr
	}
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func metricNum(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case jsonNumber:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

// jsonNumber avoids importing encoding/json only for float parsing; json.Number is a string alias.
type jsonNumber interface{ Float64() (float64, error) }

// Render produces Prometheus text exposition format from live gateway state plus internal counters.
func (m *AppMetrics) Render(snapshot map[string]any, cfg interface{}) string {
	var b strings.Builder
	ver := ""
	if snapshot != nil {
		if s, ok := snapshot["version"].(string); ok {
			ver = s
		}
	}
	writeMetricHeader(&b, "airu_build_info", "gauge", "Build and service information.")
	b.WriteString("airu_build_info{" + labelPair("service", "airu") + "," + labelPair("version", ver) + "} 1\n")

	if snapshot != nil {
		if up, ok := metricNum(snapshot["uptimeSec"]); ok {
			writeMetricHeader(&b, "airu_uptime_seconds", "gauge", "Process uptime in seconds.")
			fmt.Fprintf(&b, "airu_uptime_seconds %g\n", up)
		}
		if totals := asMap(snapshot["totals"]); totals != nil {
			totalMetrics := []struct {
				key  string
				name string
				help string
			}{
				{"activeRequests", "airu_inference_active_requests", "In-flight inference requests."},
				{"activeStreams", "airu_inference_active_streams", "In-flight streaming inference requests."},
				{"activeTokens", "airu_inference_active_tokens", "Estimated in-flight prompt tokens."},
				{"attempts", "airu_inference_attempts_total", "Upstream attempts (including retries)."},
				{"completed", "airu_inference_completed_total", "Finished inference requests."},
				{"success", "airu_inference_success_total", "Successful inference requests."},
				{"errors", "airu_inference_errors_total", "Failed inference requests."},
				{"clientErrors", "airu_inference_client_errors_total", "Rejected client requests."},
				{"clientAborts", "airu_inference_client_aborts_total", "Client-aborted requests."},
				{"retries", "airu_inference_retries_total", "Retries triggered before first byte."},
			}
			for _, tm := range totalMetrics {
				if v, ok := metricNum(totals[tm.key]); ok {
					writeMetricHeader(&b, tm.name, "gauge", tm.help)
					fmt.Fprintf(&b, "%s %g\n", tm.name, v)
				}
			}
		}
		if ups := asList(snapshot["upstreams"]); ups != nil {
			writeMetricHeader(&b, "airu_upstream_enabled", "gauge", "Whether the upstream is enabled (1/0).")
			writeMetricHeader(&b, "airu_upstream_overloaded", "gauge", "Whether the upstream is currently overloaded (1/0).")
			writeMetricHeader(&b, "airu_upstream_cooling", "gauge", "Whether the upstream is in failure cooldown (1/0).")
			writeMetricHeader(&b, "airu_upstream_load_score", "gauge", "Current scheduling load score (lower is preferred).")
			writeMetricHeader(&b, "airu_upstream_inflight_requests", "gauge", "Gateway in-flight requests for the upstream.")
			writeMetricHeader(&b, "airu_upstream_inflight_tokens", "gauge", "Gateway in-flight prompt tokens for the upstream.")
			writeMetricHeader(&b, "airu_upstream_pool_active", "gauge", "Dynamic pool active slots.")
			writeMetricHeader(&b, "airu_upstream_pool_limit", "gauge", "Dynamic pool effective concurrency limit.")
			writeMetricHeader(&b, "airu_upstream_pool_queued", "gauge", "Dynamic pool queued requests.")
			writeMetricHeader(&b, "airu_upstream_pool_machines", "gauge", "Machine count used for per-machine scaling.")
			writeMetricHeader(&b, "airu_upstream_prefix_cache_hit_rate", "gauge", "vLLM engine prefix-cache hit rate percentage (0-100).")
			writeMetricHeader(&b, "airu_config_revision", "gauge", "Configuration revision.")
			if rev, ok := metricNum(snapshot["configRevision"]); ok {
				fmt.Fprintf(&b, "airu_config_revision %g\n", rev)
			}
			for _, up := range ups {
				id := fmt.Sprint(up["id"])
				lbl := labelPair("upstream", id)
				enabled := 0.0
				if bv, ok := up["enabled"].(bool); ok && bv {
					enabled = 1
				}
				overloaded := 0.0
				if bv, ok := up["overloaded"].(bool); ok && bv {
					overloaded = 1
				}
				cooling := 0.0
				if bv, ok := up["cooling"].(bool); ok && bv {
					cooling = 1
				}
				fmt.Fprintf(&b, "airu_upstream_enabled{%s} %g\n", lbl, enabled)
				fmt.Fprintf(&b, "airu_upstream_overloaded{%s} %g\n", lbl, overloaded)
				fmt.Fprintf(&b, "airu_upstream_cooling{%s} %g\n", lbl, cooling)
				for key, name := range map[string]string{
					"score":            "airu_upstream_load_score",
					"inflightRequests": "airu_upstream_inflight_requests",
					"inflightTokens":   "airu_upstream_inflight_tokens",
				} {
					if v, ok := metricNum(up[key]); ok {
						fmt.Fprintf(&b, "%s{%s} %g\n", name, lbl, v)
					}
				}
				if pool := asMap(up["pool"]); pool != nil {
					for key, name := range map[string]string{
						"active":   "airu_upstream_pool_active",
						"limit":    "airu_upstream_pool_limit",
						"queued":   "airu_upstream_pool_queued",
						"machines": "airu_upstream_pool_machines",
					} {
						if v, ok := metricNum(pool[key]); ok {
							fmt.Fprintf(&b, "%s{%s} %g\n", name, lbl, v)
						}
					}
				}
				if ms := asMap(up["metrics"]); ms != nil {
					if pc := asMap(ms["prefixCacheHit"]); pc != nil {
						if v, ok := metricNum(pc["value"]); ok {
							fmt.Fprintf(&b, "airu_upstream_prefix_cache_hit_rate{%s} %g\n", lbl, v)
						}
					}
				}
			}
		}
		if models := asList(snapshot["models"]); models != nil {
			writeMetricHeader(&b, "airu_model_concurrency_active", "gauge", "Current in-flight requests per model.")
			writeMetricHeader(&b, "airu_model_concurrency_limit", "gauge", "Configured per-model max concurrency (0 = unlimited).")
			for _, mo := range models {
				lbl := labelPair("model", fmt.Sprint(mo["name"]))
				limit := 0.0
				if v, ok := metricNum(mo["maxConcurrency"]); ok {
					limit = v
				}
				active := 0.0
				if v, ok := metricNum(mo["activeModelConcurrency"]); ok {
					active = v
				}
				fmt.Fprintf(&b, "airu_model_concurrency_active{%s} %g\n", lbl, active)
				fmt.Fprintf(&b, "airu_model_concurrency_limit{%s} %g\n", lbl, limit)
			}
		}
		if dss := asList(snapshot["datasources"]); dss != nil {
			writeMetricHeader(&b, "airu_datasource_healthy", "gauge", "Datasource healthy state (1 healthy, 0 failing, omitted when unknown).")
			for _, ds := range dss {
				if bv, ok := ds["healthy"].(bool); ok {
					v := 0.0
					if bv {
						v = 1
					}
					fmt.Fprintf(&b, "airu_datasource_healthy{%s} %g\n", labelPair("datasource", fmt.Sprint(ds["id"])), v)
				}
			}
		}
	}

	if m != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		if len(m.requests) > 0 {
			writeMetricHeader(&b, "airu_inference_requests_total", "counter", "Finished inference requests by model/upstream/status/stream.")
			keys := make([]string, 0, len(m.requests))
			for k := range m.requests {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(&b, "airu_inference_requests_total{%s} %d\n", k, m.requests[k])
			}
		}
		writeHist := func(metric string, data map[string]*histData, buckets []float64, help string) {
			if len(data) == 0 {
				return
			}
			writeMetricHeader(&b, metric+"_bucket", "histogram", help)
			writeMetricHeader(&b, metric+"_sum", "histogram", help)
			writeMetricHeader(&b, metric+"_count", "histogram", help)
			hkeys := make([]string, 0, len(data))
			for k := range data {
				hkeys = append(hkeys, k)
			}
			sort.Strings(hkeys)
			for _, k := range hkeys {
				h := data[k]
				for i, bound := range buckets {
					fmt.Fprintf(&b, "%s_bucket{%s,le=\"%g\"} %d\n", metric, k, bound, h.counts[i])
				}
				fmt.Fprintf(&b, "%s_bucket{%s,le=\"+Inf\"} %d\n", metric, k, h.count)
				fmt.Fprintf(&b, "%s_sum{%s} %g\n", metric, k, h.sum)
				fmt.Fprintf(&b, "%s_count{%s} %d\n", metric, k, h.count)
			}
		}
		writeHist("airu_inference_request_duration_seconds", m.reqDuration, requestDurationBuckets, "Gateway inference request duration in seconds.")
		writeHist("airu_inference_ttft_seconds", m.ttftHist, ttftBuckets, "Time to first response byte in seconds.")
		if len(m.rateLimited) > 0 {
			writeMetricHeader(&b, "airu_rate_limited_total", "counter", "Requests rejected by rate limit/quota policies.")
			keys := make([]string, 0, len(m.rateLimited))
			for k := range m.rateLimited {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(&b, "airu_rate_limited_total{%s} %d\n", k, m.rateLimited[k])
			}
		}
		if len(m.httpRequests) > 0 {
			writeMetricHeader(&b, "airu_http_requests_total", "counter", "Non-inference HTTP requests by method/path/status.")
			keys := make([]string, 0, len(m.httpRequests))
			for k := range m.httpRequests {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(&b, "airu_http_requests_total{%s} %d\n", k, m.httpRequests[k])
			}
		}
		if len(m.httpDuration) > 0 {
			writeHist("airu_http_request_duration_seconds", m.httpDuration, requestDurationBuckets, "Non-inference HTTP request duration in seconds.")
		}
		if len(m.configReloads) > 0 {
			writeMetricHeader(&b, "airu_config_reloads_total", "counter", "Configuration apply attempts by result.")
			keys := make([]string, 0, len(m.configReloads))
			for k := range m.configReloads {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(&b, "airu_config_reloads_total{%s} %d\n", k, m.configReloads[k])
			}
		}
		if len(m.auditShip) > 0 {
			writeMetricHeader(&b, "airu_audit_ship_total", "counter", "External audit shipping outcomes (success/failure/dropped).")
			keys := make([]string, 0, len(m.auditShip))
			for k := range m.auditShip {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(&b, "airu_audit_ship_total{%s} %d\n", k, m.auditShip[k])
			}
		}
		if len(m.guardrails) > 0 {
			writeMetricHeader(&b, "airu_guardrail_hits_total", "counter", "Guardrail and external hook outcomes by guardrail/action.")
			keys := make([]string, 0, len(m.guardrails))
			for k := range m.guardrails {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(&b, "airu_guardrail_hits_total{%s} %d\n", k, m.guardrails[k])
			}
		}
		if len(m.poolFailures) > 0 {
			writeMetricHeader(&b, "airu_pool_failures_total", "counter", "Dynamic pool queue full/timeout failures.")
			keys := make([]string, 0, len(m.poolFailures))
			for k := range m.poolFailures {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(&b, "airu_pool_failures_total{%s} %d\n", k, m.poolFailures[k])
			}
		}
	}

	// Go runtime metrics.
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	writeMetricHeader(&b, "airu_go_goroutines", "gauge", "Number of goroutines that currently exist.")
	fmt.Fprintf(&b, "airu_go_goroutines %d\n", runtime.NumGoroutine())
	writeMetricHeader(&b, "airu_go_memstats_alloc_bytes", "gauge", "Bytes of allocated heap objects.")
	fmt.Fprintf(&b, "airu_go_memstats_alloc_bytes %d\n", ms.Alloc)
	writeMetricHeader(&b, "airu_go_memstats_heap_alloc_bytes", "gauge", "Bytes of allocated heap objects (heap).")
	fmt.Fprintf(&b, "airu_go_memstats_heap_alloc_bytes %d\n", ms.HeapAlloc)
	writeMetricHeader(&b, "airu_go_memstats_heap_inuse_bytes", "gauge", "Bytes in in-use heap spans.")
	fmt.Fprintf(&b, "airu_go_memstats_heap_inuse_bytes %d\n", ms.HeapInuse)
	writeMetricHeader(&b, "airu_go_memstats_sys_bytes", "gauge", "Bytes of memory obtained from the OS.")
	fmt.Fprintf(&b, "airu_go_memstats_sys_bytes %d\n", ms.Sys)
	writeMetricHeader(&b, "airu_go_gc_cycles_total", "counter", "Total number of completed GC cycles.")
	fmt.Fprintf(&b, "airu_go_gc_cycles_total %d\n", ms.NumGC)
	writeMetricHeader(&b, "airu_go_gc_pause_seconds_total", "counter", "Total GC stop-the-world pause time in seconds.")
	fmt.Fprintf(&b, "airu_go_gc_pause_seconds_total %g\n", float64(ms.PauseTotalNs)/1e9)
	writeMetricHeader(&b, "airu_go_gc_last_time_seconds", "gauge", "Unix timestamp of the last completed GC cycle.")
	fmt.Fprintf(&b, "airu_go_gc_last_time_seconds %g\n", float64(ms.LastGC)/1e9)

	// Gateway API key & cache summary (from snapshot).
	if snapshot != nil {
		if cs := asMap(snapshot["cache"]); cs != nil {
			writeMetricHeader(&b, "airu_cache_hits_total", "counter", "Response cache hits.")
			writeMetricHeader(&b, "airu_cache_misses_total", "counter", "Response cache misses.")
			writeMetricHeader(&b, "airu_cache_entries", "gauge", "Current response cache entries.")
			if v, ok := metricNum(cs["hits"]); ok {
				fmt.Fprintf(&b, "airu_cache_hits_total %g\n", v)
			}
			if v, ok := metricNum(cs["misses"]); ok {
				fmt.Fprintf(&b, "airu_cache_misses_total %g\n", v)
			}
			if v, ok := metricNum(cs["entries"]); ok {
				fmt.Fprintf(&b, "airu_cache_entries %g\n", v)
			}
			writeMetricHeader(&b, "airu_cache_semantic_hits_total", "counter", "Semantic response cache hits.")
			writeMetricHeader(&b, "airu_cache_semantic_stores_total", "counter", "Semantic cache index stores.")
			writeMetricHeader(&b, "airu_cache_semantic_errors_total", "counter", "Semantic cache embedding errors.")
			writeMetricHeader(&b, "airu_cache_semantic_entries", "gauge", "Current semantic cache index entries.")
			writeMetricHeader(&b, "airu_cache_invalidations_total", "counter", "Cache invalidation operations.")
			writeMetricHeader(&b, "airu_cache_coalesced_total", "counter", "Requests served by singleflight coalescing after another identical request filled the cache.")
			if v, ok := metricNum(cs["coalesced"]); ok {
				fmt.Fprintf(&b, "airu_cache_coalesced_total %g\n", v)
			}
			if v, ok := metricNum(cs["semanticHits"]); ok {
				fmt.Fprintf(&b, "airu_cache_semantic_hits_total %g\n", v)
			}
			if v, ok := metricNum(cs["semanticStores"]); ok {
				fmt.Fprintf(&b, "airu_cache_semantic_stores_total %g\n", v)
			}
			if v, ok := metricNum(cs["semanticErrors"]); ok {
				fmt.Fprintf(&b, "airu_cache_semantic_errors_total %g\n", v)
			}
			if v, ok := metricNum(cs["semanticEntries"]); ok {
				fmt.Fprintf(&b, "airu_cache_semantic_entries %g\n", v)
			}
			if v, ok := metricNum(cs["invalidations"]); ok {
				fmt.Fprintf(&b, "airu_cache_invalidations_total %g\n", v)
			}
		}
		if md := asMap(snapshot["modelDiscovery"]); md != nil {
			if ups := asMap(md["upstreams"]); ups != nil {
				writeMetricHeader(&b, "airu_discovered_models", "gauge", "Models discovered from upstream /v1/models endpoints.")
				writeMetricHeader(&b, "airu_model_discovery_last_success_timestamp_seconds", "gauge", "Last successful model discovery per upstream.")
				for id, raw := range ups {
					if u := asMap(raw); u != nil {
						if v, ok := metricNum(u["count"]); ok {
							fmt.Fprintf(&b, "airu_discovered_models{%s} %g\n", labelPair("upstream", id), v)
						}
						if v, ok := metricNum(u["lastSuccessAt"]); ok && v > 0 {
							fmt.Fprintf(&b, "airu_model_discovery_last_success_timestamp_seconds{%s} %g\n", labelPair("upstream", id), v/1000)
						}
					}
				}
			}
		}
		if js := asMap(snapshot["jwtAuth"]); js != nil {
			writeMetricHeader(&b, "airu_jwt_jwks_keys", "gauge", "Cached JWKS signing keys for inference JWT auth.")
			writeMetricHeader(&b, "airu_jwt_jwks_fetches_total", "counter", "JWKS fetch attempts by result.")
			writeMetricHeader(&b, "airu_jwt_jwks_last_success_timestamp_seconds", "gauge", "Last successful JWKS refresh time.")
			writeMetricHeader(&b, "airu_jwt_verifications_total", "counter", "Inference JWT verification results.")
			if v, ok := metricNum(js["keyCount"]); ok {
				fmt.Fprintf(&b, "airu_jwt_jwks_keys %g\n", v)
			}
			if v, ok := metricNum(js["fetchSuccess"]); ok {
				fmt.Fprintf(&b, "airu_jwt_jwks_fetches_total{%s} %g\n", labelPair("result", "success"), v)
			}
			if v, ok := metricNum(js["fetchFailure"]); ok {
				fmt.Fprintf(&b, "airu_jwt_jwks_fetches_total{%s} %g\n", labelPair("result", "failure"), v)
			}
			if v, ok := metricNum(js["lastSuccessAt"]); ok && v > 0 {
				fmt.Fprintf(&b, "airu_jwt_jwks_last_success_timestamp_seconds %g\n", v/1000)
			}
			if v, ok := metricNum(js["verifySuccess"]); ok {
				fmt.Fprintf(&b, "airu_jwt_verifications_total{%s} %g\n", labelPair("result", "success"), v)
			}
			if v, ok := metricNum(js["verifyFailure"]); ok {
				fmt.Fprintf(&b, "airu_jwt_verifications_total{%s} %g\n", labelPair("result", "failure"), v)
			}
		}
		if ds := asMap(snapshot["distributed"]); ds != nil {
			if v, ok := metricNum(ds["errors"]); ok {
				writeMetricHeader(&b, "airu_distributed_errors_total", "counter", "Redis distributed state errors.")
				fmt.Fprintf(&b, "airu_distributed_errors_total %g\n", v)
			}
		}
		if ld := asMap(snapshot["leader"]); ld != nil {
			writeMetricHeader(&b, "airu_cluster_leader", "gauge", "Whether this replica currently holds the cluster leader lease (1=leader).")
			writeMetricHeader(&b, "airu_cluster_leader_term", "counter", "Leader election term observed by this replica.")
			writeMetricHeader(&b, "airu_cluster_leader_enabled", "gauge", "Whether Redis-backed cluster leader election is enabled.")
			if ld["enabled"] == true {
				fmt.Fprintf(&b, "airu_cluster_leader_enabled 1\n")
				if ld["leader"] == true {
					fmt.Fprintf(&b, "airu_cluster_leader 1\n")
				} else {
					fmt.Fprintf(&b, "airu_cluster_leader 0\n")
				}
				if v, ok := metricNum(ld["term"]); ok {
					fmt.Fprintf(&b, "airu_cluster_leader_term %g\n", v)
				}
			} else {
				fmt.Fprintf(&b, "airu_cluster_leader_enabled 0\n")
			}
		}
		if ks := asMap(snapshot["apiKeys"]); ks != nil {
			writeMetricHeader(&b, "airu_api_keys", "gauge", "Gateway API key counts by state.")
			for _, state := range []string{"active", "revoked", "expired"} {
				if v, ok := metricNum(ks[state]); ok {
					fmt.Fprintf(&b, "airu_api_keys{%s} %g\n", labelPair("state", state), v)
				}
			}
			writeMetricHeader(&b, "airu_api_keys_expiring_soon", "gauge", "Active API keys expiring within 7 days.")
			if v, ok := metricNum(ks["expiringSoon"]); ok {
				fmt.Fprintf(&b, "airu_api_keys_expiring_soon %g\n", v)
			}
			if list := asList(ks["records"]); list != nil {
				writeMetricHeader(&b, "airu_api_key_requests_total", "counter", "Inference requests observed per gateway API key.")
				writeMetricHeader(&b, "airu_api_key_errors_total", "counter", "Failed inference requests observed per gateway API key.")
				writeMetricHeader(&b, "airu_api_key_tokens_total", "counter", "Prompt+completion tokens observed per gateway API key.")
				writeMetricHeader(&b, "airu_api_key_cost_usd_total", "counter", "Estimated spend in USD observed per gateway API key (lifetime).")
				writeMetricHeader(&b, "airu_api_key_daily_cost_usd", "gauge", "Estimated spend in USD observed per gateway API key today.")
				writeMetricHeader(&b, "airu_api_key_monthly_cost_usd", "gauge", "Estimated spend in USD observed per gateway API key this month.")
				writeMetricHeader(&b, "airu_api_key_active", "gauge", "Whether the API key is currently active (1/0).")
				writeMetricHeader(&b, "airu_api_key_expires_timestamp_seconds", "gauge", "API key expiry as Unix timestamp (0 = never).")
				for _, kr := range list {
					lbl := labelPair("key_id", fmt.Sprint(kr["id"])) + "," + labelPair("name", fmt.Sprint(kr["name"]))
					if v, ok := metricNum(kr["requests"]); ok {
						fmt.Fprintf(&b, "airu_api_key_requests_total{%s} %g\n", lbl, v)
					}
					if v, ok := metricNum(kr["errors"]); ok {
						fmt.Fprintf(&b, "airu_api_key_errors_total{%s} %g\n", lbl, v)
					}
					if v, ok := metricNum(kr["tokens"]); ok {
						fmt.Fprintf(&b, "airu_api_key_tokens_total{%s} %g\n", lbl, v)
					}
					if v, ok := metricNum(kr["costUsd"]); ok {
						fmt.Fprintf(&b, "airu_api_key_cost_usd_total{%s} %g\n", lbl, v)
					}
					if v, ok := metricNum(kr["dailyCostUsd"]); ok {
						fmt.Fprintf(&b, "airu_api_key_daily_cost_usd{%s} %g\n", lbl, v)
					}
					if v, ok := metricNum(kr["monthlyCostUsd"]); ok {
						fmt.Fprintf(&b, "airu_api_key_monthly_cost_usd{%s} %g\n", lbl, v)
					}
					active := 0.0
					if bv, ok := kr["active"].(bool); ok && bv {
						active = 1
					}
					fmt.Fprintf(&b, "airu_api_key_active{%s} %g\n", lbl, active)
					exp := 0.0
					if v, ok := metricNum(kr["expiresAt"]); ok && v > 0 {
						exp = v / 1000.0
					}
					fmt.Fprintf(&b, "airu_api_key_expires_timestamp_seconds{%s} %g\n", lbl, exp)
				}
			}
		}
	}
	return b.String()
}
