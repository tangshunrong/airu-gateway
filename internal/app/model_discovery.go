package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

type discoveredUpstreamState struct {
	models    []string
	lastCheck int64
	lastOK    int64
	lastErr   string
}

// ModelDiscovery periodically probes upstream /v1/models endpoints and maintains a discovered model index.
type ModelDiscovery struct {
	g         *Gateway
	mu        sync.RWMutex
	cfg       config.ModelDiscoveryConfig
	upstreams []config.Upstream
	proxyCfg  config.ProxyConfig
	states    map[string]*discoveredUpstreamState
	byModel   map[string][]string
	cancel    context.CancelFunc
	done      chan struct{}
	running   bool
	sig       string
	gen       uint64
}

func newModelDiscovery(g *Gateway) *ModelDiscovery {
	return &ModelDiscovery{
		g:       g,
		states:  map[string]*discoveredUpstreamState{},
		byModel: map[string][]string{},
	}
}

// Configure updates discovery settings and restarts the background probe loop when enabled.
func (md *ModelDiscovery) Configure(cfg config.ModelDiscoveryConfig, upstreams []config.Upstream, proxyCfg config.ProxyConfig) {
	if md == nil {
		return
	}
	sigBytes, _ := json.Marshal(struct {
		Cfg      config.ModelDiscoveryConfig
		Upstream []config.Upstream
		Proxy    config.ProxyConfig
	}{Cfg: cfg, Upstream: upstreams, Proxy: proxyCfg})
	sig := string(sigBytes)
	md.mu.Lock()
	if cfg.Enabled && md.running && md.sig == sig {
		// Unrelated config updates must not restart the probe loop or drop discovered state.
		md.mu.Unlock()
		return
	}
	prevCancel := md.cancel
	prevDone := md.done
	md.running = false
	md.cancel = nil
	md.gen++
	md.sig = sig
	md.cfg = cfg
	md.proxyCfg = proxyCfg
	md.upstreams = append([]config.Upstream(nil), upstreams...)
	if !cfg.Enabled {
		md.states = map[string]*discoveredUpstreamState{}
		md.byModel = map[string][]string{}
	} else {
		// Drop states for removed/disabled upstreams immediately so stale discovered models disappear.
		md.pruneStatesLocked()
	}
	md.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
		if prevDone != nil {
			select {
			case <-prevDone:
			case <-time.After(time.Second):
			}
		}
	}
	if !cfg.Enabled {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	md.mu.Lock()
	// Another Configure may have raced in; latest config wins only if still disabled/unstarted.
	if !md.cfg.Enabled || md.running {
		md.mu.Unlock()
		cancel()
		return
	}
	md.cancel = cancel
	md.done = done
	md.running = true
	md.mu.Unlock()
	interval := time.Duration(cfg.IntervalMs) * time.Millisecond
	if interval < time.Second {
		interval = time.Minute
	}
	go func() {
		defer close(done)
		md.Refresh(ctx)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				md.Refresh(ctx)
			case <-ctx.Done():
				return
			}
		}
	}()
}

// Stop terminates the background probe loop.
func (md *ModelDiscovery) Stop() {
	if md == nil {
		return
	}
	md.mu.Lock()
	cancel, done := md.cancel, md.done
	md.cancel = nil
	md.running = false
	md.mu.Unlock()
	if cancel != nil {
		cancel()
		if done != nil {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func parseDiscoveredModels(data []byte) []string {
	var out []string
	seen := map[string]bool{}
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || len([]rune(id)) > 256 || seen[id] {
			return
		}
		for _, r := range id {
			if r < 0x20 || r == 0x7f {
				return
			}
		}
		seen[id] = true
		out = append(out, id)
	}
	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if json.Unmarshal(data, &resp) == nil {
		for _, d := range resp.Data {
			add(d.ID)
		}
		for _, m := range resp.Models {
			if m.ID != "" {
				add(m.ID)
			} else if m.Name != "" {
				add(m.Name)
			} else {
				add(m.Model)
			}
		}
	}
	if len(out) > 1000 {
		out = out[:1000]
	}
	return out
}

func (md *ModelDiscovery) probeUpstream(ctx context.Context, up config.Upstream, proxyCfg config.ProxyConfig, timeoutMs float64) ([]string, error) {
	target, err := util.BuildUpstreamURL(up.BaseURL, "/v1/models", "")
	if err != nil {
		return nil, err
	}
	if len(up.Query) > 0 {
		u, perr := url.Parse(target)
		if perr != nil {
			return nil, perr
		}
		q := u.Query()
		for k, v := range up.Query {
			q.Set(k, v)
		}
		u.RawQuery = q.Encode()
		target = u.String()
	}
	timeout := time.Duration(timeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if up.HostHeader != "" {
		req.Host = up.HostHeader
	}
	for k, v := range up.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	if up.APIKey != "" {
		setUpstreamCredential(req.Header, &up, up.APIKey)
	}
	client, tr, _ := buildUpstreamClient(&up, proxyCfg)
	if tr != nil {
		defer tr.CloseIdleConnections()
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 120 {
			msg = msg[:120]
		}
		return nil, fmt.Errorf("HTTP %d %s", resp.StatusCode, msg)
	}
	models := parseDiscoveredModels(body)
	return models, nil
}

// Refresh probes all enabled upstreams once and rebuilds the discovered model index.
func (md *ModelDiscovery) Refresh(ctx context.Context) {
	if md == nil {
		return
	}
	md.mu.RLock()
	cfg := md.cfg
	ups := append([]config.Upstream(nil), md.upstreams...)
	proxyCfg := md.proxyCfg
	gen := md.gen
	md.mu.RUnlock()
	if !cfg.Enabled {
		return
	}
	var wg sync.WaitGroup
	results := make(chan struct {
		id     string
		models []string
		err    error
		at     int64
	}, len(ups))
	sem := make(chan struct{}, 16)
	for _, up := range ups {
		if !up.Enabled {
			continue
		}
		wg.Add(1)
		go func(up config.Upstream) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			models, err := md.probeUpstream(ctx, up, proxyCfg, cfg.TimeoutMs)
			results <- struct {
				id     string
				models []string
				err    error
				at     int64
			}{id: up.ID, models: models, err: err, at: time.Now().UnixMilli()}
		}(up)
	}
	go func() { wg.Wait(); close(results) }()
	type res struct {
		models []string
		err    error
		at     int64
	}
	latest := map[string]res{}
	for r := range results {
		latest[r.id] = res{models: r.models, err: r.err, at: r.at}
	}
	md.mu.Lock()
	if md.gen != gen || !md.cfg.Enabled {
		// A newer Configure superseded this probe round; discard stale results.
		md.mu.Unlock()
		return
	}
	md.pruneStatesLocked()
	for id, r := range latest {
		if _, ok := md.upstreamMetaLocked(id); !ok {
			continue
		}
		st := md.states[id]
		if st == nil {
			st = &discoveredUpstreamState{}
			md.states[id] = st
		}
		st.lastCheck = r.at
		if r.err != nil {
			st.lastErr = r.err.Error()
			if md.g != nil && md.g.Logger != nil {
				md.g.Logger.Proxy("warn", fmt.Sprintf("[模型发现] 实例 %s 探测 /v1/models 失败：%v", id, r.err), nil)
			}
			continue
		}
		st.models = append([]string(nil), r.models...)
		st.lastErr = ""
		st.lastOK = r.at
		if md.g != nil && md.g.Logger != nil {
			md.g.Logger.Proxy("info", fmt.Sprintf("[模型发现] 实例 %s 发现 %d 个模型", id, len(st.models)), nil)
		}
	}
	md.rebuildIndexLocked()
	md.mu.Unlock()
}

func (md *ModelDiscovery) pruneStatesLocked() {
	allowed := map[string]bool{}
	for i := range md.upstreams {
		if md.upstreams[i].Enabled {
			allowed[md.upstreams[i].ID] = true
		}
	}
	for id := range md.states {
		if !allowed[id] {
			delete(md.states, id)
		}
	}
	md.rebuildIndexLocked()
}

func (md *ModelDiscovery) rebuildIndexLocked() {
	byModel := map[string][]string{}
	// Deterministic upstream order.
	ids := make([]string, 0, len(md.states))
	for id := range md.states {
		if _, ok := md.upstreamMetaLocked(id); ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		st := md.states[id]
		if st == nil {
			continue
		}
		for _, m := range st.models {
			byModel[m] = append(byModel[m], id)
		}
	}
	md.byModel = byModel
}

// upstreamMetaLocked returns org and whether the upstream is currently configured and enabled.
func (md *ModelDiscovery) upstreamMetaLocked(id string) (string, bool) {
	for i := range md.upstreams {
		if md.upstreams[i].ID == id {
			return md.upstreams[i].Org, md.upstreams[i].Enabled
		}
	}
	return "", false
}

func (md *ModelDiscovery) enabledLocked() bool { return md != nil && md.cfg.Enabled }

// DiscoveredModels returns discovered model IDs visible to an organization (empty org = global scope).
func (md *ModelDiscovery) DiscoveredModels(org string) []string {
	if md == nil {
		return nil
	}
	md.mu.RLock()
	defer md.mu.RUnlock()
	if !md.enabledLocked() {
		return nil
	}
	out := make([]string, 0, len(md.byModel))
	for model, upIDs := range md.byModel {
		if len(md.filterUpstreamsLocked(upIDs, org)) > 0 {
			out = append(out, model)
		}
	}
	sort.Strings(out)
	return out
}

func (md *ModelDiscovery) filterUpstreamsLocked(ids []string, org string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		upOrg, ok := md.upstreamMetaLocked(id)
		if !ok {
			continue
		}
		if upOrg == "" {
			// Global upstream: discoverable by global scope; org keys may also use global upstreams.
			out = append(out, id)
		} else if org != "" && upOrg == org {
			out = append(out, id)
		}
	}
	return out
}

// UpstreamsForModel returns upstream IDs advertising a model and visible to the org.
func (md *ModelDiscovery) UpstreamsForModel(model, org string) []string {
	if md == nil {
		return nil
	}
	md.mu.RLock()
	defer md.mu.RUnlock()
	if !md.enabledLocked() {
		return nil
	}
	return md.filterUpstreamsLocked(md.byModel[model], org)
}

// Snapshot returns discovery state for /api/overview and metrics.
func (md *ModelDiscovery) Snapshot() map[string]any {
	if md == nil {
		return nil
	}
	md.mu.RLock()
	defer md.mu.RUnlock()
	ups := map[string]any{}
	for id, st := range md.states {
		ups[id] = map[string]any{
			"models": st.models, "count": len(st.models), "lastCheckAt": st.lastCheck,
			"lastSuccessAt": st.lastOK, "lastError": st.lastErr,
		}
	}
	return map[string]any{
		"enabled": md.cfg.Enabled, "intervalMs": md.cfg.IntervalMs, "timeoutMs": md.cfg.TimeoutMs,
		"autoRoute": md.cfg.AutoRoute, "exposeUnconfigured": md.cfg.ExposeUnconfigured,
		"models": len(md.byModel), "upstreams": ups,
	}
}
