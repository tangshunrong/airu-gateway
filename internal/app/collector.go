package app

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/prom"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

const (
	maxMetricsBytes = 16 * 1024 * 1024
	promConcurrency = 8
)

var promToRuntimeKey = map[string]string{
	"vllmRunning":     "running",
	"vllmWaiting":     "waiting",
	"vllmKvCache":     "kvCache",
	"vllmPrefixCache": "prefixCacheHit",
}

func setMetric(rt *scheduler.Runtime, key string, value float64, source string, at int64) {
	v := value
	rt.Metrics[key] = &scheduler.Metric{Value: &v, At: at, Source: source}
}

func httpGetText(ctx context.Context, urlString, apiKey string, timeoutMs float64, client *http.Client) (string, int64, error) {
	timeout := time.Duration(timeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, urlString, nil)
	if err != nil {
		return "", 0, fmt.Errorf("创建请求失败：%v", err)
	}
	req.Header.Set("Accept", "text/plain, */*;q=0.8")
	req.Header.Set("User-Agent", "airu/"+util.Version)
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	if client == nil {
		client = &http.Client{}
	}
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		if reqCtx.Err() == context.DeadlineExceeded {
			return "", 0, fmt.Errorf("请求超时（%dms）", int(timeoutMs))
		}
		return "", 0, fmt.Errorf("%v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetricsBytes+1))
	if err != nil {
		return "", 0, fmt.Errorf("响应错误：%v", err)
	}
	if len(body) > maxMetricsBytes {
		return "", 0, fmt.Errorf("响应过大")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.Join(strings.Fields(string(body)), " ")
		if len([]rune(snippet)) > 160 {
			snippet = string([]rune(snippet)[:160])
		}
		if snippet != "" {
			return "", 0, fmt.Errorf("HTTP %d：%s", resp.StatusCode, snippet)
		}
		return "", 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return string(body), time.Since(started).Milliseconds(), nil
}

func aggregatePromValue(key string, values []float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	var result float64
	switch key {
	case "npuUtil":
		sum := 0.0
		for _, v := range values {
			sum += v
		}
		result = util.Round(util.Clamp(sum/float64(len(values)), 0, 100), 2)
	case "npuHbm":
		maxV := -math.MaxFloat64
		for _, v := range values {
			p, ok := prom.NormalizePercent(v)
			if !ok {
				p = 0
			}
			if p > maxV {
				maxV = p
			}
		}
		result = util.Round(util.Clamp(maxV, 0, 100), 2)
	case "npuTemp":
		maxV := -math.MaxFloat64
		for _, v := range values {
			if v > maxV {
				maxV = v
			}
		}
		result = util.Round(util.Clamp(maxV, -50, 300), 2)
	case "vllmRunning", "vllmWaiting":
		sum := 0.0
		for _, v := range values {
			sum += math.Max(0, v)
		}
		result = util.Round(math.Max(0, sum), 2)
	case "vllmKvCache", "vllmPrefixCache":
		maxV := -math.MaxFloat64
		for _, v := range values {
			p, ok := prom.NormalizePercent(v)
			if !ok {
				p = 0
			}
			if p > maxV {
				maxV = p
			}
		}
		result = util.Round(util.Clamp(maxV, 0, 100), 2)
	default:
		return nil
	}
	return &result
}

func aggregatePromGroup(metricKey string, values []float64) *float64 {
	vals := make([]float64, 0, len(values))
	for _, v := range values {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			vals = append(vals, v)
		}
	}
	if len(vals) == 0 {
		return nil
	}
	var result float64
	switch metricKey {
	case "npuUtil":
		sum := 0.0
		for _, v := range vals {
			sum += v
		}
		result = util.Round(sum/float64(len(vals)), 2)
	case "npuHbm", "npuTemp", "vllmKvCache", "vllmPrefixCache":
		maxV := vals[0]
		for _, v := range vals[1:] {
			if v > maxV {
				maxV = v
			}
		}
		result = util.Round(maxV, 2)
	case "vllmRunning", "vllmWaiting":
		sum := 0.0
		for _, v := range vals {
			sum += v
		}
		result = util.Round(sum, 2)
	default:
		result = util.Round(vals[0], 2)
	}
	return &result
}

type promResult struct {
	rt        *scheduler.Runtime
	metricKey string
	kind      string
	value     float64
	target    string
	at        int64
}

func applyPromResultsToGateway(g *Gateway, results []promResult) {
	type group struct {
		rt        *scheduler.Runtime
		kind      string
		metricKey string
		values    []float64
		at        int64
	}
	groups := map[string]*group{}
	order := []string{}
	for _, r := range results {
		key := r.kind + "\x00" + r.rt.ID + "\x00" + r.metricKey
		gr := groups[key]
		if gr == nil {
			gr = &group{rt: r.rt, kind: r.kind, metricKey: r.metricKey}
			groups[key] = gr
			order = append(order, key)
		}
		gr.values = append(gr.values, r.value)
		if r.at > gr.at {
			gr.at = r.at
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, key := range order {
		gr := groups[key]
		value := aggregatePromGroup(gr.metricKey, gr.values)
		if value == nil {
			continue
		}
		runtimeKey := gr.metricKey
		if gr.kind != "npu" {
			if k, ok := promToRuntimeKey[gr.metricKey]; ok {
				runtimeKey = k
			}
		}
		at := gr.at
		if at == 0 {
			at = time.Now().UnixMilli()
		}
		if cur := g.runtimes[gr.rt.ID]; cur == gr.rt {
			setMetric(gr.rt, runtimeKey, *value, "prom", at)
		}
	}
}

type Collector struct {
	g          *Gateway
	mu         sync.Mutex
	started    bool
	stopped    bool
	ctx        context.Context
	cancel     context.CancelFunc
	directKick chan struct{}
	promKick   chan struct{}
	directBusy map[string]bool
	promBusy   map[string]bool
	logAt      map[string]int64
}

func NewCollector(g *Gateway) *Collector {
	ctx, cancel := context.WithCancel(context.Background())
	return &Collector{
		g:          g,
		ctx:        ctx,
		cancel:     cancel,
		directKick: make(chan struct{}, 1),
		promKick:   make(chan struct{}, 1),
		directBusy: map[string]bool{},
		promBusy:   map[string]bool{},
		logAt:      map[string]int64{},
	}
}

func (c *Collector) Start() {
	c.mu.Lock()
	if c.started || c.stopped {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.mu.Unlock()
	go c.directLoop()
	go c.promLoop()
}

func (c *Collector) Stop() {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	c.stopped = true
	c.mu.Unlock()
	c.cancel()
}

func (c *Collector) Update() {
	c.mu.Lock()
	started, stopped := c.started, c.stopped
	c.mu.Unlock()
	if !started || stopped {
		return
	}
	select {
	case c.directKick <- struct{}{}:
	default:
	}
	select {
	case c.promKick <- struct{}{}:
	default:
	}
}

func (c *Collector) throttledLog(key, level, message string, intervalMs int64) {
	if intervalMs <= 0 {
		intervalMs = 60000
	}
	c.mu.Lock()
	now := time.Now().UnixMilli()
	prev := c.logAt[key]
	if now-prev < intervalMs {
		c.mu.Unlock()
		return
	}
	c.logAt[key] = now
	c.mu.Unlock()
	c.g.Logger.Collector(level, message)
}

func (c *Collector) clearLog(key string) {
	c.mu.Lock()
	delete(c.logAt, key)
	c.mu.Unlock()
}

func (c *Collector) directLoop() {
	for {
		c.mu.Lock()
		if c.stopped {
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
		c.runDirect()
		cfg := c.g.Config()
		delay := time.Duration(cfg.Collector.DirectIntervalMs) * time.Millisecond
		if delay < 250*time.Millisecond {
			delay = 250 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-c.directKick:
			timer.Stop()
			select {
			case <-time.After(50 * time.Millisecond):
			case <-c.ctx.Done():
				return
			}
		case <-timer.C:
		}
	}
}

type directTask struct {
	rt           *scheduler.Runtime
	baseURL      string
	metricsURL   string
	apiKey       string
	vllmMode     string
	vllmSourceID string
	upstreamName string
}

func (c *Collector) runDirect() {
	cfg := c.g.Config()
	if cfg == nil {
		return
	}
	c.mu.Lock()
	tasks := make([]directTask, 0)
	c.g.mu.RLock()
	for _, rt := range c.g.runtimes {
		if !rt.Cfg.Enabled {
			continue
		}
		mode := rt.Cfg.Monitor.VllmMode
		if mode != "auto" && mode != "direct" {
			continue
		}
		if c.directBusy[rt.ID] {
			continue
		}
		c.directBusy[rt.ID] = true
		tasks = append(tasks, directTask{
			rt: rt, baseURL: rt.Cfg.BaseURL, apiKey: rt.Cfg.APIKey,
			metricsURL: rt.Cfg.Monitor.MetricsURL, vllmMode: mode,
			vllmSourceID: rt.Cfg.Monitor.VllmSourceID, upstreamName: rt.Cfg.Name,
		})
	}
	c.g.mu.RUnlock()
	c.mu.Unlock()
	var wg sync.WaitGroup
	for _, task := range tasks {
		t := task
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				c.mu.Lock()
				delete(c.directBusy, t.rt.ID)
				c.mu.Unlock()
			}()
			c.scrapeDirect(t, cfg)
		}()
	}
	wg.Wait()
}

func (c *Collector) scrapeDirect(task directTask, cfg *config.Config) {
	metricsURL, err := util.DeriveMetricsURL(task.baseURL, task.metricsURL)
	if err != nil {
		c.g.mu.Lock()
		if cur := c.g.runtimes[task.rt.ID]; cur == task.rt {
			task.rt.DirectOk = false
			task.rt.DirectError = err.Error()
		}
		c.g.mu.Unlock()
		c.throttledLog("direct:"+task.rt.ID, "warn", fmt.Sprintf("[采集] 实例「%s」metrics 地址无效：%v", task.upstreamName, err), 60000)
		return
	}
	client := c.g.getUpstreamClient(task.rt)
	c.g.mu.RLock()
	prevError := task.rt.DirectError
	c.g.mu.RUnlock()
	text, latency, err := httpGetText(c.ctx, metricsURL, task.apiKey, cfg.Collector.DirectTimeoutMs, client)
	if err != nil {
		c.g.mu.Lock()
		if cur := c.g.runtimes[task.rt.ID]; cur == task.rt {
			task.rt.DirectOk = false
			task.rt.DirectError = err.Error()
		}
		c.g.mu.Unlock()
		fallback := "，vLLM 指标改用网关本地飞行中 Token 估算"
		if task.vllmMode == "auto" && task.vllmSourceID != "" {
			fallback = "，vLLM 指标回退到普罗米修斯"
		}
		c.throttledLog("direct:"+task.rt.ID+":"+err.Error(), "warn",
			fmt.Sprintf("[采集] 实例「%s」直连 /metrics 失败：%v%s", task.upstreamName, err, fallback), 60000)
		return
	}
	parsed := prom.ParseVllmMetrics(text)
	if !parsed.Found {
		msg := "未在 /metrics 中找到 vLLM 指标（running / waiting / kv cache）"
		c.g.mu.Lock()
		if cur := c.g.runtimes[task.rt.ID]; cur == task.rt {
			task.rt.DirectOk = false
			task.rt.DirectError = msg
		}
		c.g.mu.Unlock()
		fallback := "，vLLM 指标改用网关本地飞行中 Token 估算"
		if task.vllmMode == "auto" && task.vllmSourceID != "" {
			fallback = "，vLLM 指标回退到普罗米修斯"
		}
		c.throttledLog("direct:"+task.rt.ID+":"+msg, "warn",
			fmt.Sprintf("[采集] 实例「%s」直连 /metrics 失败：%s%s", task.upstreamName, msg, fallback), 60000)
		return
	}
	now := time.Now().UnixMilli()
	lat := latency
	c.g.mu.Lock()
	if cur := c.g.runtimes[task.rt.ID]; cur == task.rt {
		if parsed.Running != nil {
			setMetric(task.rt, "running", *parsed.Running, "direct", now)
		}
		if parsed.Waiting != nil {
			setMetric(task.rt, "waiting", *parsed.Waiting, "direct", now)
		}
		if parsed.KVCache != nil {
			setMetric(task.rt, "kvCache", *parsed.KVCache, "direct", now)
		}
		if parsed.PrefixCacheHit != nil {
			setMetric(task.rt, "prefixCacheHit", *parsed.PrefixCacheHit, "direct", now)
		}
		task.rt.DirectOk = true
		task.rt.DirectError = ""
		task.rt.LastDirectAt = now
		task.rt.LastDirectLatencyMs = &lat
	}
	c.g.mu.Unlock()
	if prevError != "" {
		c.clearLog("direct:" + task.rt.ID)
		c.g.Logger.Collector("info", fmt.Sprintf("[采集] 实例「%s」vLLM /metrics 直连已恢复（%dms）", task.upstreamName, latency))
	}
}

func (c *Collector) promLoop() {
	for {
		c.mu.Lock()
		if c.stopped {
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
		c.runProm()
		cfg := c.g.Config()
		delay := time.Duration(cfg.Collector.PromIntervalMs) * time.Millisecond
		if delay < 500*time.Millisecond {
			delay = 500 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-c.promKick:
			timer.Stop()
			select {
			case <-time.After(50 * time.Millisecond):
			case <-c.ctx.Done():
				return
			}
		case <-timer.C:
		}
	}
}

type promJob struct {
	ds           *config.Datasource
	rt           *scheduler.Runtime
	metricKey    string
	query        string
	kind         string
	target       string
	upstreamName string
}

func (c *Collector) buildPromJobs(cfg *config.Config) []promJob {
	jobs := make([]promJob, 0)
	dsMap := map[string]*config.Datasource{}
	for i := range cfg.Datasources {
		dsMap[cfg.Datasources[i].ID] = &cfg.Datasources[i]
	}
	type rtSnap struct {
		rt       *scheduler.Runtime
		up       config.Upstream
		directOk bool
	}
	snaps := make([]rtSnap, 0, len(cfg.Upstreams))
	c.g.mu.RLock()
	for _, up := range cfg.Upstreams {
		if rt := c.g.runtimes[up.ID]; rt != nil && rt.Cfg != nil {
			snaps = append(snaps, rtSnap{rt: rt, up: *rt.Cfg, directOk: rt.DirectOk})
		}
	}
	c.g.mu.RUnlock()
	for _, snap := range snaps {
		rt := snap.rt
		up := snap.up
		if !up.Enabled {
			continue
		}
		m := up.Monitor
		if m.NpuEnabled && m.NpuSourceID != "" {
			if ds := dsMap[m.NpuSourceID]; ds != nil {
				queries, err := prom.ResolveNPUQueries(ds.ID, ds.ChipLabel, ds.Queries, m.NpuEnabled, m.NpuTarget, m.NpuChips)
				if err != nil {
					c.throttledLog("tpl-npu:"+rt.ID, "warn", fmt.Sprintf("[采集] 实例「%s」NPU 查询模板解析失败：%v", up.Name, err), 60000)
				} else {
					for _, q := range queries {
						jobs = append(jobs, promJob{ds: ds, rt: rt, metricKey: q.MetricKey, query: q.Query, kind: "npu", target: q.Target, upstreamName: up.Name})
					}
				}
			}
		}
		wantVllmProm := m.VllmMode == "prom" || (m.VllmMode == "auto" && m.VllmSourceID != "" && !snap.directOk)
		if wantVllmProm && m.VllmSourceID != "" {
			if ds := dsMap[m.VllmSourceID]; ds != nil {
				var queries []prom.QuerySpec
				var err error
				if m.VllmMatchMode == "model" {
					queries, err = prom.ResolveVllmModelQueries(ds.ID, m.VllmTarget)
				} else {
					queries, err = prom.ResolveVllmQueries(ds.ID, ds.Queries, m.VllmTarget, up.BaseURL)
				}
				if err != nil {
					c.throttledLog("tpl-vllm:"+rt.ID, "warn", fmt.Sprintf("[采集] 实例「%s」vLLM 查询解析失败：%v", up.Name, err), 60000)
				} else {
					for _, q := range queries {
						jobs = append(jobs, promJob{ds: ds, rt: rt, metricKey: q.MetricKey, query: q.Query, kind: "vllm", target: q.Target, upstreamName: up.Name})
					}
				}
			}
		}
	}
	return jobs
}

func (c *Collector) runProm() {
	cfg := c.g.Config()
	if cfg == nil {
		return
	}
	jobs := c.buildPromJobs(cfg)
	if len(jobs) == 0 {
		return
	}
	resultsCh := make(chan promResult, len(jobs))
	sem := make(chan struct{}, promConcurrency)
	var wg sync.WaitGroup
	for _, job := range jobs {
		j := job
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if r, ok := c.runPromJob(j, cfg); ok {
				resultsCh <- r
			}
		}()
	}
	wg.Wait()
	close(resultsCh)
	results := make([]promResult, 0, len(resultsCh))
	for r := range resultsCh {
		results = append(results, r)
	}
	if len(results) > 0 {
		applyPromResultsToGateway(c.g, results)
	}
}

func (c *Collector) runPromJob(job promJob, cfg *config.Config) (promResult, bool) {
	ds := job.ds
	rt := job.rt
	target := job.target
	logKey := fmt.Sprintf("prom-empty:%s:%s:%s", rt.ID, job.metricKey, target)
	targetText := ""
	if target != "" {
		targetText = "（target " + target + "）"
	}
	timeoutMs := cfg.Collector.PromQueryTimeoutMs
	t0 := time.Now()
	client := c.g.getPromClient(ds)
	spec := datasourceSpec(ds)
	res, err := prom.QueryPrometheus(c.ctx, spec, job.query, time.Duration(timeoutMs)*time.Millisecond, client)
	now := time.Now().UnixMilli()
	if err != nil {
		msg := err.Error()
		c.g.mu.Lock()
		st := c.g.getDsStatusLocked(ds.ID)
		st.FailedQueries++
		lat := time.Since(t0).Milliseconds()
		st.LastLatencyMs = &lat
		st.LastError = msg
		st.LastErrorAt = now
		c.g.mu.Unlock()
		c.throttledLog("prom-ds:"+ds.ID+":"+msg, "warn", fmt.Sprintf("[采集] 普罗数据源「%s」查询失败：%s", ds.Name, msg), 30000)
		return promResult{}, false
	}
	c.g.mu.Lock()
	st := c.g.getDsStatusLocked(ds.ID)
	st.TotalQueries++
	lat := time.Since(t0).Milliseconds()
	st.LastLatencyMs = &lat
	st.LastOkAt = now
	recovered := st.LastError != ""
	if recovered {
		st.LastError = ""
	}
	c.g.mu.Unlock()
	if recovered {
		c.clearLog("prom-ds:" + ds.ID)
		c.g.Logger.Collector("info", fmt.Sprintf("[采集] 普罗数据源「%s」已恢复（%dms）", ds.Name, lat))
	}
	if len(res.Values) == 0 {
		c.g.mu.Lock()
		c.g.getDsStatusLocked(ds.ID).LastWarning = fmt.Sprintf("指标 %s 查询结果为空", job.metricKey)
		c.g.mu.Unlock()
		c.throttledLog(logKey, "warn",
			fmt.Sprintf("[采集] 实例「%s」指标 %s%s 无数据（数据源「%s」）。请检查数据源查询模板、target 或对应 exporter 是否上报该指标。",
				job.upstreamName, job.metricKey, targetText, ds.Name), 60000)
		return promResult{}, false
	}
	val := aggregatePromValue(job.metricKey, res.Values)
	if val == nil {
		return promResult{}, false
	}
	c.g.mu.Lock()
	c.g.getDsStatusLocked(ds.ID).LastWarning = ""
	c.g.mu.Unlock()
	c.clearLog(logKey)
	return promResult{rt: rt, metricKey: job.metricKey, kind: job.kind, value: *val, target: target, at: now}, true
}

func datasourceSpec(ds *config.Datasource) prom.DatasourceSpec {
	return prom.DatasourceSpec{
		URL: ds.URL, TimeoutMs: ds.TimeoutMs, Auth: ds.Auth, Token: ds.Token,
		Username: ds.Username, Password: ds.Password, Insecure: ds.Insecure,
		HostHeader: ds.HostHeader, Hosts: ds.Hosts,
	}
}
