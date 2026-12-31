package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/logger"
	"github.com/tangshunrong/airu-gateway/internal/prom"
	"github.com/tangshunrong/airu-gateway/internal/scheduler"
	"github.com/tangshunrong/airu-gateway/internal/stats"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

type Options struct {
	ConfigPath        string
	DataDir           string
	AdminToken        string
	AdminUser         string
	AdminPassword     string
	SuperUser         string
	SuperPassword     string
	SessionTTLMs      int64
	ClusterSecret     string
	AutoBootstrapAuth bool
	AuthDisabled      bool
	Role              string
	Host              string
	Port              int
	ExitOnShutdown    bool
}

type DsStatus struct {
	Sig           string
	LastOkAt      int64
	LastError     string
	LastErrorAt   int64
	LastLatencyMs *int64
	LastWarning   string
	TotalQueries  int64
	FailedQueries int64
}

type promClientEntry struct {
	sig    string
	client *http.Client
}

type upClientEntry struct {
	sig       string
	client    *http.Client
	transport *http.Transport
}

type listenerCtx struct {
	Port      int
	Models    []string
	AdminOnly bool
	Primary   bool
}

type extraListener struct {
	Port       int
	Host       string
	ActualPort int
	ctxVal     atomic.Value // listenerCtx
	server     *http.Server
	ln         net.Listener
}

func (e *extraListener) ctx() listenerCtx {
	if v := e.ctxVal.Load(); v != nil {
		if c, ok := v.(listenerCtx); ok {
			return c
		}
	}
	return listenerCtx{Port: e.Port}
}

type ListenerInfo struct {
	Port       int      `json:"port"`
	Host       string   `json:"host"`
	ActualPort int      `json:"actualPort"`
	Models     []string `json:"models"`
	Primary    bool     `json:"primary"`
	AdminOnly  bool     `json:"adminOnly"`
}

type Gateway struct {
	ConfigPath     string
	DataDir        string
	AdminToken     string
	Role           string
	Host           string
	Port           int
	ActualPort     int
	ExitOnShutdown bool
	Supervised     bool
	initErr        error

	mu             sync.RWMutex
	cfg            *config.Config
	revision       int64
	runtimes       map[string]*scheduler.Runtime
	dsStatuses     map[string]*DsStatus
	extraListeners map[int]*extraListener
	mainServer     *http.Server
	mainListener   net.Listener
	started        bool
	startedAt      int64
	shuttingDown   bool
	shutdownReason string

	listenerMu  sync.Mutex
	clientMu    sync.Mutex
	weightedMu  sync.Mutex
	weightedRR  map[string]*weightedRRState
	promClients map[string]*promClientEntry
	upClients   map[string]*upClientEntry
	oauthMu     sync.Mutex
	oauthTokens map[string]*oauthTokenEntry

	stopMu      sync.Mutex
	stopStarted bool
	stopDone    chan struct{}
	stopErr     error

	supervisorCache struct {
		at   int64
		info map[string]any
	}

	Logger            *logger.Logger
	Stats             *stats.Tracker
	Scheduler         *scheduler.Scheduler
	Affinity          *AffinityStore
	Pool              *DynamicPool
	RateLimiter       *RateLimiter
	Recorder          *ReportRecorder
	IPBlock           *IPBlocker
	LowPriority       *LowPriorityMatcher
	VIP               *VipMatcher
	Auth              *AuthManager
	Watchdog          *Watchdog
	Collector         *Collector
	Metrics           *AppMetrics
	Tracer            *Tracer
	APIKeys           *APIKeyStore
	Audit             *AuditLogger
	LoginGuard        *LoginGuard
	Cache             *responseCache
	PrefixCache       *AffinityStore
	modelConcMu       sync.Mutex
	modelInflight     map[string]int
	ClusterSecret     string
	AutoBootstrapAuth bool
	Cluster           *ClusterManager
	oidcClient        *OIDCClient
	jwtRuntime        *JWTAuthRuntime
	distributed       *DistributedStore
	upstreamLimiter   *UpstreamLimiter
	moderation        *ModerationClient
	ledger            *UsageLedger
	modelDisc         *ModelDiscovery
	orgLimiter        *OrgLimiter
	nowFn             func() time.Time // test hook for time-dependent policies
}

func NewGateway(opts Options) *Gateway {
	if opts.Role == "" {
		opts.Role = "worker"
	}
	if opts.Host == "" {
		opts.Host = util.DefaultHost
	}
	g := &Gateway{
		ConfigPath: opts.ConfigPath, DataDir: opts.DataDir, AdminToken: opts.AdminToken,
		ClusterSecret: opts.ClusterSecret, AutoBootstrapAuth: opts.AutoBootstrapAuth,
		Role: opts.Role, Host: opts.Host, Port: opts.Port, ExitOnShutdown: opts.ExitOnShutdown,
		Supervised:     os.Getenv("AIRU_SUPERVISED") == "1",
		runtimes:       map[string]*scheduler.Runtime{},
		dsStatuses:     map[string]*DsStatus{},
		extraListeners: map[int]*extraListener{},
		promClients:    map[string]*promClientEntry{},
		upClients:      map[string]*upClientEntry{},
		oauthTokens:    map[string]*oauthTokenEntry{},
		stopDone:       make(chan struct{}),
		Logger:         logger.New(),
		Stats:          stats.New(),
		Scheduler:      &scheduler.Scheduler{},
		Affinity:       NewAffinityStore(config.AffinityConfig{Enabled: false}),
	}
	g.initErr = InitEncryptionForConfig(opts.ConfigPath)
	g.Auth = NewAuthManager(opts)
	g.Metrics = NewAppMetrics()
	g.Tracer = NewTracer()
	g.APIKeys = NewAPIKeyStore(opts.DataDir)
	g.LoginGuard = NewLoginGuard()
	g.Cache = NewResponseCache()
	g.PrefixCache = NewAffinityStore(config.AffinityConfig{Enabled: false})
	g.modelInflight = map[string]int{}
	g.upstreamLimiter = NewUpstreamLimiter()
	g.ledger = NewUsageLedger(opts.DataDir)
	g.modelDisc = newModelDiscovery(g)
	g.orgLimiter = NewOrgLimiter()
	g.Audit = NewAuditLogger(opts.DataDir, 5000, 20)
	g.Cluster = newClusterManager(g)
	g.Pool = NewDynamicPool(g)
	g.RateLimiter = NewRateLimiter(g)
	g.Recorder = NewReportRecorder(g)
	g.IPBlock = NewIPBlocker(g)
	g.LowPriority = NewLowPriorityMatcher(g)
	g.VIP = NewVipMatcher(g)
	g.Watchdog = NewWatchdog(g, func(reason string) {
		grace := 1200 * time.Millisecond
		if g.Supervised {
			grace = 500 * time.Millisecond
		}
		_ = g.Stop("watchdog: "+reason, 1, grace)
	})
	g.Collector = NewCollector(g)
	return g
}

// Distributed returns the active shared-state store (nil when disabled).
func (g *Gateway) Distributed() *DistributedStore {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.distributed
}

// OIDCClient returns the active OIDC login client (nil when disabled).
func (g *Gateway) OIDCClient() *OIDCClient {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.oidcClient
}

// JWTAuthRuntime returns the active inference JWT verifier (nil when disabled).
func (g *Gateway) JWTAuthRuntime() *JWTAuthRuntime {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.jwtRuntime
}

func (g *Gateway) Config() *config.Config {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.cfg
}

func (g *Gateway) runtimeName(rt *scheduler.Runtime) string {
	if rt == nil {
		return ""
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	if rt.Cfg == nil {
		return ""
	}
	return rt.Cfg.Name
}

func (g *Gateway) Revision() int64 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.revision
}

func (g *Gateway) getDsStatusLocked(id string) *DsStatus {
	st := g.dsStatuses[id]
	if st == nil {
		st = &DsStatus{}
		g.dsStatuses[id] = st
	}
	return st
}

func (g *Gateway) datasourceSpec(ds *config.Datasource) prom.DatasourceSpec {
	return prom.DatasourceSpec{
		URL: ds.URL, TimeoutMs: ds.TimeoutMs, Auth: ds.Auth, Token: ds.Token,
		Username: ds.Username, Password: ds.Password, Insecure: ds.Insecure,
		HostHeader: ds.HostHeader, Hosts: ds.Hosts,
	}
}

func (g *Gateway) getPromClient(ds *config.Datasource) *http.Client {
	raw, _ := json.Marshal(ds)
	sig := string(raw)
	g.clientMu.Lock()
	defer g.clientMu.Unlock()
	if item := g.promClients[ds.ID]; item != nil && item.sig == sig {
		return item.client
	}
	if old := g.promClients[ds.ID]; old != nil {
		old.client.CloseIdleConnections()
	}
	client := prom.NewHTTPClient(g.datasourceSpec(ds))
	g.promClients[ds.ID] = &promClientEntry{sig: sig, client: client}
	return client
}

func upstreamClientSig(up *config.Upstream, proxyCfg config.ProxyConfig) string {
	keyMark := ""
	if up.APIKey != "" {
		keyMark = "k"
	}
	return fmt.Sprintf("%s|%s|%s|%s|%v|%s|%s|%s|%s|%s|%s", up.BaseURL, keyMark, up.SNI, up.HostHeader, up.TLSInsecureSkipVerify, up.TLSMaxVersion,
		up.TLSClientCertFile, up.TLSClientKeyFile, up.TLSCAFile, util.FormatNumber(proxyCfg.MaxSocketsPerHost), util.FormatNumber(proxyCfg.ConnectTimeoutMs))
}

func buildUpstreamClient(up *config.Upstream, proxyCfg config.ProxyConfig) (*http.Client, *http.Transport, error) {
	connectTimeout := time.Duration(proxyCfg.ConnectTimeoutMs) * time.Millisecond
	if connectTimeout <= 0 {
		connectTimeout = 3 * time.Second
	}
	maxSockets := int(proxyCfg.MaxSocketsPerHost)
	if maxSockets < 1 {
		maxSockets = 500
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if up.SNI != "" {
		tlsCfg.ServerName = up.SNI
	}
	if up.TLSInsecureSkipVerify {
		tlsCfg.InsecureSkipVerify = true
	}
	if up.TLSMaxVersion == "1.2" {
		tlsCfg.MaxVersion = tls.VersionTLS12
	} else if up.TLSMaxVersion == "1.3" {
		tlsCfg.MaxVersion = tls.VersionTLS13
	}
	var retErr error
	if up.TLSClientCertFile != "" && up.TLSClientKeyFile != "" {
		if cert, err := tls.LoadX509KeyPair(up.TLSClientCertFile, up.TLSClientKeyFile); err != nil {
			retErr = fmt.Errorf("加载客户端证书失败：%w", err)
		} else {
			tlsCfg.Certificates = []tls.Certificate{cert}
		}
	}
	if up.TLSCAFile != "" {
		if pem, err := os.ReadFile(up.TLSCAFile); err != nil {
			if retErr == nil {
				retErr = fmt.Errorf("读取自定义 CA 失败：%w", err)
			}
		} else {
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				if retErr == nil {
					retErr = fmt.Errorf("自定义 CA 文件不含有效 PEM 证书")
				}
			} else {
				tlsCfg.RootCAs = pool
			}
		}
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       tlsCfg,
		MaxIdleConns:          maxSockets,
		MaxIdleConnsPerHost:   maxSockets,
		MaxConnsPerHost:       maxSockets,
		IdleConnTimeout:       90 * time.Second,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
		ExpectContinueTimeout: time.Second,
	}
	return &http.Client{Transport: tr}, tr, retErr
}

func newUpstreamClient(up *config.Upstream, proxyCfg config.ProxyConfig) (*http.Client, *http.Transport) {
	client, tr, _ := buildUpstreamClient(up, proxyCfg)
	return client, tr
}

func (g *Gateway) getUpstreamClient(rt *scheduler.Runtime) *http.Client {
	g.mu.RLock()
	up := rt.Cfg
	cfg := g.cfg
	g.mu.RUnlock()
	upCopy := *up
	proxyCfg := config.DefaultProxy()
	if cfg != nil {
		proxyCfg = cfg.Proxy
	}
	sig := upstreamClientSig(&upCopy, proxyCfg)
	g.clientMu.Lock()
	defer g.clientMu.Unlock()
	if item := g.upClients[rt.ID]; item != nil && item.sig == sig {
		return item.client
	}
	if old := g.upClients[rt.ID]; old != nil {
		if old.transport != nil {
			old.transport.CloseIdleConnections()
		}
	}
	client, tr, err := buildUpstreamClient(&upCopy, proxyCfg)
	if err != nil && g.Logger != nil {
		g.Logger.Warn(fmt.Sprintf("[上游] 实例「%s」TLS 配置加载失败：%v（已降级为默认 TLS 传输）", upCopy.Name, err))
	}
	g.upClients[rt.ID] = &upClientEntry{sig: sig, client: client, transport: tr}
	return client
}

func dsStatusSig(ds config.Datasource) string {
	b, _ := json.Marshal(ds)
	return string(b)
}

func (g *Gateway) configureLogger(cfg *config.Config) {
	if g.Logger == nil || cfg == nil {
		return
	}
	g.Logger.Configure(cfg.Logging.RingSize, cfg.Logging.Stdout, cfg.Logging.FlushIntervalMs, cfg.Logging.MaxStreamClients)
	accessPath := ""
	if name := strings.TrimSpace(cfg.Logging.AccessFile); name != "" && strings.TrimSpace(g.DataDir) != "" {
		accessPath = filepath.Join(g.DataDir, name)
		if err := os.MkdirAll(filepath.Dir(accessPath), 0o750); err != nil {
			g.Logger.Warn("[日志] 无法创建访问日志目录：" + err.Error())
			accessPath = ""
		}
	}
	if err := g.Logger.ConfigureOutput(logger.OutputOptions{
		Format: cfg.Logging.Format, Level: cfg.Logging.Level, AccessLog: cfg.Logging.AccessLog, AccessFile: accessPath,
	}); err != nil {
		g.Logger.Warn("[日志] 访问日志文件不可用：" + err.Error())
	}
}

func (g *Gateway) applyConfig(cfg *config.Config, initial bool) {
	g.mu.Lock()
	prev := g.cfg
	prevDsSig := ""
	promChanged := true
	if prev != nil {
		b, _ := json.Marshal(prev.Datasources)
		prevDsSig = string(b)
		b2, _ := json.Marshal(cfg.Datasources)
		promChanged = prevDsSig != string(b2)
	}
	g.cfg = cfg
	dsMap := map[string]*config.Datasource{}
	for i := range cfg.Datasources {
		dsMap[cfg.Datasources[i].ID] = &cfg.Datasources[i]
	}

	nextStatuses := map[string]*DsStatus{}
	for _, ds := range cfg.Datasources {
		sig := dsStatusSig(ds)
		if existing := g.dsStatuses[ds.ID]; existing != nil && existing.Sig == sig {
			nextStatuses[ds.ID] = existing
		} else {
			nextStatuses[ds.ID] = &DsStatus{Sig: sig}
		}
	}
	g.dsStatuses = nextStatuses

	nextRts := map[string]*scheduler.Runtime{}
	for i := range cfg.Upstreams {
		up := &cfg.Upstreams[i]
		rt := g.runtimes[up.ID]
		if rt == nil {
			rt = scheduler.CreateRuntime(up)
		} else {
			sig, _ := json.Marshal(up.Monitor)
			monitorChanged := rt.MonitorSig != string(sig)
			rt.Cfg = up
			rt.MonitorSig = string(sig)
			if monitorChanged || (promChanged && !initial) {
				scheduler.ClearRuntimeMetrics(rt)
			}
		}
		nextRts[up.ID] = rt
	}
	g.runtimes = nextRts
	g.configureLogger(cfg)
	if g.Auth != nil {
		g.Auth.ApplySSOConfig(cfg.SSO)
		g.Auth.ApplyMFAPolicy(cfg.MFAPolicy)
		g.Auth.mfaIssuer = "Airu"
	}
	if oc, oerr := NewOIDCClient(cfg.OIDC, g.ClusterSecret); oerr == nil {
		g.oidcClient = oc
	} else {
		g.oidcClient = nil
		if g.Logger != nil {
			g.Logger.Warn("[OIDC] 初始化失败：" + oerr.Error())
		}
	}
	oldJWT := g.jwtRuntime
	reuseJWT := false
	if oldJWT != nil {
		if a, aerr := json.Marshal(oldJWT.Config()); aerr == nil {
			if b, berr := json.Marshal(cfg.JWTAuth); berr == nil && string(a) == string(b) {
				reuseJWT = true
			}
		}
	}
	if !reuseJWT {
		if jr, jerr := NewJWTAuthRuntime(cfg.JWTAuth); jerr == nil {
			g.jwtRuntime = jr
			if jr != nil {
				jr.Start()
			}
		} else {
			g.jwtRuntime = nil
			if g.Logger != nil {
				g.Logger.Warn("[JWT] 初始化失败：" + jerr.Error())
			}
		}
		if oldJWT != nil {
			go oldJWT.Close()
		}
	}
	var oldDist *DistributedStore
	if cfg.Distributed.Enabled {
		if ds, derr := NewDistributedStore(cfg.Distributed); derr == nil {
			oldDist = g.distributed
			g.distributed = ds
		} else {
			g.distributed = nil
			if g.Logger != nil {
				g.Logger.Warn("[分布式] 初始化失败：" + derr.Error())
			}
		}
	} else {
		oldDist = g.distributed
		g.distributed = nil
	}
	if oldDist != nil {
		go oldDist.Close()
	}
	g.moderation = NewModerationClient(cfg.Guardrails.Moderation)
	if g.modelDisc != nil {
		g.modelDisc.Configure(cfg.ModelDiscovery, cfg.Upstreams, cfg.Proxy)
	}
	if g.ledger != nil {
		g.ledger.SetMaxMonths(int(cfg.Billing.LedgerMaxMonths))
	}
	if g.PrefixCache != nil {
		pc := cfg.Scheduler.PrefixCache
		g.PrefixCache.Configure(config.AffinityConfig{Enabled: pc.Enabled, TtlMs: pc.TtlMs, MaxEntries: pc.MaxEntries})
	}
	if g.Cache != nil {
		g.Cache.ConfigureWithDir(cfg.Cache, g.DataDir)
		if !initial {
			g.Cache.Reset()
		}
	}
	activeDist := g.distributed
	g.revision++
	rev := g.revision
	g.mu.Unlock()
	// Wire Redis-shared metadata/storage components outside g.mu to avoid lock-order inversion.
	if g.ledger != nil {
		g.ledger.SetDistributed(activeDist)
	}
	if g.APIKeys != nil {
		g.APIKeys.SetDistributed(activeDist)
	}
	if g.Auth != nil {
		g.Auth.SetSharedStore(activeDist)
	}
	if g.Audit != nil {
		g.Audit.SetDistributed(activeDist)
	}
	if g.Recorder != nil {
		g.Recorder.SetDistributed(activeDist)
	}
	if g.oauthMu.TryLock() {
		g.oauthTokens = map[string]*oauthTokenEntry{}
		g.oauthMu.Unlock()
	}

	if g.Watchdog != nil {
		g.Watchdog.UpdateConfig()
	}
	if g.Affinity != nil {
		g.Affinity.Configure(cfg.Affinity)
	}
	if g.Pool != nil {
		g.Pool.Configure(cfg)
	}
	if g.Recorder != nil {
		g.Recorder.Configure(cfg)
	}
	if g.IPBlock != nil {
		g.IPBlock.Configure(cfg.IPBlock)
	}
	if g.LowPriority != nil {
		g.LowPriority.Configure(cfg.LowPriorityIps)
	}
	if g.VIP != nil {
		g.VIP.Configure(cfg)
	}
	g.syncClientCaches(cfg, dsMap, prevDsSig, promChanged)

	if !initial {
		if g.Metrics != nil {
			g.Metrics.IncConfigReload(true)
		}
		g.Logger.Config(fmt.Sprintf("[配置] 已热更新（revision %d）：模型 %d 个、实例 %d 个、数据源 %d 个",
			rev, len(cfg.Models), len(cfg.Upstreams), len(cfg.Datasources)), map[string]any{"revision": rev})
		g.Collector.Update()
	}
}

func (g *Gateway) syncClientCaches(cfg *config.Config, dsMap map[string]*config.Datasource, prevDsSig string, promChanged bool) {
	g.clientMu.Lock()
	defer g.clientMu.Unlock()
	for id, item := range g.promClients {
		ds := dsMap[id]
		if ds == nil {
			_ = prevDsSig
			item.client.CloseIdleConnections()
			delete(g.promClients, id)
			continue
		}
		raw, _ := json.Marshal(ds)
		if string(raw) != item.sig {
			item.client.CloseIdleConnections()
			delete(g.promClients, id)
		}
	}
	upIDs := map[string]bool{}
	for i := range cfg.Upstreams {
		upIDs[cfg.Upstreams[i].ID] = true
	}
	for id, item := range g.upClients {
		if !upIDs[id] {
			if item.transport != nil {
				item.transport.CloseIdleConnections()
			}
			delete(g.upClients, id)
		}
	}
}

// UpdateConfig 校验 -> 先绑定新监听端口 -> 原子落盘 -> 热应用。
func (g *Gateway) UpdateConfig(raw any) (*config.Config, error) {
	cfg, err := config.NormalizeConfig(raw)
	if err != nil {
		if g.Metrics != nil {
			g.Metrics.IncConfigReload(false)
		}
		return nil, err
	}
	prevCfg := g.Config()
	if err := g.reconcileListeners(cfg); err != nil {
		if g.Metrics != nil {
			g.Metrics.IncConfigReload(false)
		}
		return nil, err
	}
	if err := config.SaveConfigAtomic(g.ConfigPath, cfg); err != nil {
		if prevCfg != nil {
			_ = g.reconcileListeners(prevCfg)
		}
		if g.Metrics != nil {
			g.Metrics.IncConfigReload(false)
		}
		return nil, err
	}
	g.applyConfig(cfg, false)
	return cfg, nil
}

// ---------------- 监听端口 ----------------

// listenerCtxForPort returns the model-listener context for an active port.
// The main port is only returned when it is itself configured as a model listener.
func (g *Gateway) listenerCtxForPort(port int) (listenerCtx, bool) {
	g.mu.RLock()
	actual := g.ActualPort
	g.mu.RUnlock()
	if port > 0 && port == actual {
		ctx := g.mainListenerCtx()
		if !ctx.AdminOnly {
			return ctx, true
		}
		return listenerCtx{}, false
	}
	g.listenerMu.Lock()
	defer g.listenerMu.Unlock()
	for _, e := range g.extraListeners {
		if e == nil {
			continue
		}
		if e.ActualPort == port || e.Port == port {
			return e.ctx(), true
		}
	}
	return listenerCtx{}, false
}

func (g *Gateway) mainListenerCtx() listenerCtx {
	g.mu.RLock()
	cfg := g.cfg
	actual := g.ActualPort
	port := g.Port
	g.mu.RUnlock()
	if cfg == nil || len(cfg.Listeners) == 0 {
		return listenerCtx{Port: actual, Primary: true}
	}
	if port > 0 {
		for _, l := range cfg.Listeners {
			if int(l.Port) == port && l.Port == float64(port) {
				models := make([]string, len(l.Models))
				copy(models, l.Models)
				return listenerCtx{Port: port, Models: models, Primary: true}
			}
		}
	}
	return listenerCtx{Port: actual, AdminOnly: true, Primary: true}
}

type apiKeyCtxKey struct{}
type apiKeyRecordCtxKey struct{}

func (g *Gateway) makeHandler(ctxFn func() listenerCtx) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// IP 段屏蔽：命中规则直接断开连接，不返回任何 HTTP 状态码/响应体/报错
		if g.IPBlock != nil {
			blockClientIP := util.GetClientIP(r.RemoteAddr, r.Header)
			blockPeerIP := util.SanitizeIP(r.RemoteAddr)
			if g.IPBlock.Blocked(blockPeerIP, blockClientIP) {
				target := blockClientIP
				if target == "" {
					target = blockPeerIP
				}
				g.IPBlock.Record(target)
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
						return
					}
				}
				panic(http.ErrAbortHandler)
			}
		}
		defer func() {
			if rec := recover(); rec != nil {
				ip := util.GetClientIP(r.RemoteAddr, r.Header)
				g.Logger.Proxy("error", fmt.Sprintf("[错误] %s %s：%v", r.Method, r.RequestURI, rec), map[string]any{"ip": ip})
				sendOpenAIError(w, 500, "网关内部错误", "api_error", "internal_error")
			}
		}()
		rawURL := r.RequestURI
		if rawURL == "" {
			rawURL = r.URL.RequestURI()
		}
		pathname := util.NormalizePathname(rawURL)
		search := util.SplitSearch(rawURL)
		method := strings.ToUpper(r.Method)
		if g.Metrics != nil && pathname != "/v1" && !strings.HasPrefix(pathname, "/v1/") {
			cap := &statusCaptureWriter{ResponseWriter: w}
			w = cap
			started := time.Now()
			defer func() {
				status := cap.status
				if status == 0 {
					status = 200
				}
				g.Metrics.ObserveHTTP(method, httpPathGroup(pathname), status, time.Since(started))
			}()
		}
		g.applySecurityHeaders(w)
		if g.applyCORS(w, r, pathname) {
			return
		}
		if strings.HasPrefix(pathname, "/internal/cluster/") {
			g.handleClusterInternal(w, r, pathname, method)
			return
		}
		// Playground same-origin port forward: /api/playground/port/<model-port>/v1/* is
		// evaluated with the target model listener's context, so the console can send
		// browser requests to per-model ports without CORS/CSP relaxation while keeping
		// listener model restrictions, API key/JWT checks, rate limits and metrics intact.
		if strings.HasPrefix(pathname, "/api/playground/port/") {
			rest := strings.TrimPrefix(pathname, "/api/playground/port/")
			slash := strings.IndexByte(rest, '/')
			portStr, targetPath := "", ""
			if slash > 0 {
				portStr, targetPath = rest[:slash], rest[slash:]
			}
			port, err := strconv.Atoi(portStr)
			if err != nil || port < 1 || port > 65535 || !(targetPath == "/v1" || strings.HasPrefix(targetPath, "/v1/")) {
				sendOpenAIError(w, 404, "无效的 Playground 端口转发路径", "invalid_request_error", "not_found")
				return
			}
			targetCtx, ok := g.listenerCtxForPort(port)
			if !ok {
				sendOpenAIError(w, 404, fmt.Sprintf("模型监听端口 %d 未启用", port), "invalid_request_error", "port_not_configured")
				return
			}
			pathname = targetPath
			rawURL = targetPath + search
			r.URL.Path = targetPath
			r.URL.RawPath = ""
			r.RequestURI = rawURL
			ctxFn = func() listenerCtx { return targetCtx }
		}
		if pathname == "/v1" || strings.HasPrefix(pathname, "/v1/") {
			if isAnthropicMessagesPath(pathname) {
				aw := newAnthropicResponseWriter(w, pathname == "/v1/messages")
				w = aw
				defer aw.finish()
			}
			if cfg := g.Config(); cfg != nil && g.APIKeys != nil {
				token := extractAPIKey(r.Header)
				requireKey := cfg.APIKeys.RequireForInference
				g.mu.RLock()
				jwtRT := g.jwtRuntime
				g.mu.RUnlock()
				jwtEnabled := cfg.JWTAuth.Enabled && jwtRT != nil
				if token == "" {
					if requireKey {
						sendOpenAIError(w, 401, "缺少 API Key：请在 Authorization: Bearer <key> 或 x-api-key 请求头中提供", "invalid_request_error", "missing_api_key")
						return
					}
				} else if rec, ok := g.APIKeys.Validate(token); ok {
					// A valid gateway key is recognised even when enforcement is off,
					// enabling model allowlists, quota overrides and usage tracking.
					r = r.WithContext(context.WithValue(r.Context(), apiKeyCtxKey{}, token))
					r = r.WithContext(context.WithValue(r.Context(), apiKeyRecordCtxKey{}, rec))
				} else if jwtEnabled && strings.Count(token, ".") == 2 {
					if rec, jerr := jwtRT.Validate(token); jerr == nil {
						r = r.WithContext(context.WithValue(r.Context(), apiKeyCtxKey{}, token))
						r = r.WithContext(context.WithValue(r.Context(), apiKeyRecordCtxKey{}, rec))
					} else if errors.Is(jerr, ErrJWTNoModels) {
						sendOpenAIError(w, 403, "当前 JWT 无权访问任何模型，请检查 token 的模型声明或网关白名单", "invalid_request_error", "model_not_allowed")
						return
					} else if requireKey {
						sendOpenAIError(w, 401, "JWT 无效或已过期："+jerr.Error(), "invalid_request_error", "invalid_jwt")
						return
					} else if g.Logger != nil {
						g.Logger.Proxy("warn", fmt.Sprintf("[JWT] 无效令牌：%v", jerr), map[string]any{"ip": util.GetClientIP(r.RemoteAddr, r.Header)})
					}
				} else if requireKey {
					sendOpenAIError(w, 401, "API Key 无效、已撤销或已过期", "invalid_request_error", "invalid_api_key")
					return
				}
			}
			ctx := ctxFn()
			if ctx.AdminOnly {
				portLabel := "主端口"
				if ctx.Port > 0 {
					portLabel = strconv.Itoa(ctx.Port)
				}
				sendOpenAIError(w, 404,
					fmt.Sprintf("当前端口（%s）仅用于管理看板、健康检查与管理接口，未开放模型调用；请在「调度设置 → 模型调用端口」中为该端口添加监听规则，或改用对应模型的监听端口调用", portLabel),
					"invalid_request_error", "port_not_configured")
				return
			}
			var allowed []string
			if len(ctx.Models) > 0 {
				allowed = ctx.Models
			}
			modelsOrg := ""
			var modelsAllowed keyModelFilter
			if rec, ok := r.Context().Value(apiKeyRecordCtxKey{}).(APIKeyRecord); ok {
				modelsOrg = resolveKeyOrg(g.Config(), rec)
				modelsAllowed = newKeyModelFilter(rec, g.timeScheduleBusy(g.Config()))
			}
			if (method == http.MethodGet || method == http.MethodHead) && pathname == "/v1/models" {
				resp := buildModelsResponse(g, allowed, modelsOrg, modelsAllowed)
				if wantsAnthropicFormat(r) {
					resp = anthropicModelsResponse(resp)
				}
				body, _ := json.Marshal(resp)
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusOK)
				if method != http.MethodHead {
					_, _ = w.Write(body)
				}
				return
			}
			if (method == http.MethodGet || method == http.MethodHead) && strings.HasPrefix(pathname, "/v1/models/") {
				id := strings.TrimPrefix(pathname, "/v1/models/")
				if id != "" && !strings.Contains(id, "/") {
					if wantsAnthropicFormat(r) {
						resp := buildModelsResponse(g, allowed, modelsOrg, modelsAllowed)
						serveAnthropicSingleModel(w, id, resp, method == http.MethodHead)
						return
					}
					g.serveSingleModel(w, id, allowed, method == http.MethodHead, modelsOrg, modelsAllowed)
					return
				}
			}
			if isAnthropicMessagesPath(pathname) {
				if method != http.MethodPost {
					sendOpenAIError(w, http.StatusMethodNotAllowed, "Method Not Allowed", "invalid_request_error", "method_not_allowed")
					return
				}
				if pathname == "/v1/messages" {
					g.handleAnthropicMessages(w, r, ctx)
				} else {
					g.handleAnthropicCountTokens(w, r, ctx)
				}
				return
			}
			rawPath := r.URL.EscapedPath()
			if rawPath == "" {
				rawPath = pathname
			}
			g.handleProxyRequest(w, r, rawPath, search, ctx)
			return
		}
		g.handleAdmin(w, r, pathname, search, method)
	})
}

func (g *Gateway) reconcileListeners(cfg *config.Config) error {
	g.listenerMu.Lock()
	defer g.listenerMu.Unlock()
	desiredAll := cfg.Listeners
	desired := make([]config.ListenerConfig, 0, len(desiredAll))
	for _, l := range desiredAll {
		if g.Port > 0 && l.Port == float64(g.Port) {
			continue
		}
		desired = append(desired, l)
	}
	desiredByPort := map[int]config.ListenerConfig{}
	for _, l := range desired {
		desiredByPort[int(l.Port)] = l
	}
	next := map[int]*extraListener{}
	toClose := make([]*extraListener, 0)
	closedPorts := map[int]bool{}
	type modelUpdate struct {
		entry  *extraListener
		old    []string
		models []string
	}
	pending := make([]modelUpdate, 0)

	for port, entry := range g.extraListeners {
		want, ok := desiredByPort[port]
		wantHost := ""
		if ok {
			wantHost = want.Host
			if wantHost == "" {
				wantHost = g.Host
			}
		}
		if ok && wantHost == entry.Host {
			oldModels := append([]string(nil), entry.ctx().Models...)
			pending = append(pending, modelUpdate{entry: entry, old: oldModels, models: append([]string(nil), want.Models...)})
			next[port] = entry
		} else {
			toClose = append(toClose, entry)
			if ok {
				_ = closeExtraListener(entry)
				closedPorts[port] = true
			}
		}
	}
	created := make([]*extraListener, 0)
	rollback := func() {
		for _, e := range created {
			_ = closeExtraListener(e)
		}
	}
	for _, l := range desired {
		port := int(l.Port)
		if _, exists := next[port]; exists {
			continue
		}
		host := l.Host
		if host == "" {
			host = g.Host
		}
		addr := net.JoinHostPort(host, strconv.Itoa(port))
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			rollback()
			var msg string
			if errors.Is(err, os.ErrPermission) || strings.Contains(strings.ToLower(err.Error()), "permission") {
				msg = fmt.Sprintf("无权限监听 %s", addr)
			} else if strings.Contains(strings.ToLower(err.Error()), "only one usage") || strings.Contains(strings.ToLower(err.Error()), "address already in use") || strings.Contains(strings.ToLower(err.Error()), "bind") {
				msg = fmt.Sprintf("监听端口 %d 已被占用", port)
			} else {
				msg = fmt.Sprintf("监听端口 %d 启动失败：%v", port, err)
			}
			return &config.ConfigError{Errors: []string{msg}}
		}
		entry := &extraListener{Port: port, Host: host, ln: ln}
		if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
			entry.ActualPort = tcpAddr.Port
		} else {
			entry.ActualPort = port
		}
		entry.ctxVal.Store(listenerCtx{Port: entry.ActualPort, Models: append([]string(nil), l.Models...)})
		entry.server = g.newHTTPServer(g.makeHandler(func() listenerCtx { return entry.ctx() }))
		created = append(created, entry)
		next[port] = entry
		go func(e *extraListener) {
			if err := e.server.Serve(e.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				g.Logger.Error(fmt.Sprintf("[系统] 模型监听端口 %d 服务异常：%v", e.Port, err))
			}
		}(entry)
	}
	for _, upd := range pending {
		upd.entry.ctxVal.Store(listenerCtx{Port: upd.entry.ActualPort, Models: upd.models})
	}
	for _, old := range toClose {
		if closedPorts[old.Port] {
			continue
		}
		_ = closeExtraListener(old)
		closedPorts[old.Port] = true
	}
	g.extraListeners = next
	for _, e := range created {
		desc := "模型：全部"
		if models := e.ctx().Models; len(models) > 0 {
			desc = "模型：" + strings.Join(models, "、")
		}
		g.Logger.Info(fmt.Sprintf("[系统] 模型监听端口已开启：http://%s:%d（%s）", util.FormatHostForDisplay(e.Host), e.ActualPort, desc))
	}
	for port := range closedPorts {
		if next[port] == nil {
			if _, was := desiredByPort[port]; !was {
				g.Logger.Info(fmt.Sprintf("[系统] 模型监听端口已关闭：%d", port))
			}
		}
	}
	for _, upd := range pending {
		if strings.Join(upd.old, ",") == strings.Join(upd.models, ",") {
			continue
		}
		desc := "模型：全部"
		if len(upd.models) > 0 {
			desc = "模型：" + strings.Join(upd.models, "、")
		}
		g.Logger.Info(fmt.Sprintf("[系统] 模型监听端口 %d 开放范围已更新（%s）", upd.entry.Port, desc))
	}
	return nil
}

func closeExtraListener(e *extraListener) error {
	if e == nil {
		return nil
	}
	if e.server != nil {
		_ = e.server.Close()
	}
	if e.ln != nil {
		_ = e.ln.Close()
	}
	return nil
}

func (g *Gateway) newHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 65 * time.Second,
		IdleTimeout:       65 * time.Second,
		ReadTimeout:       0,
		WriteTimeout:      0,
	}
}

func (g *Gateway) getListeners() []ListenerInfo {
	g.mu.RLock()
	cfg := g.cfg
	actualPort := g.ActualPort
	port := g.Port
	g.mu.RUnlock()
	out := make([]ListenerInfo, 0)
	listeners := []config.ListenerConfig{}
	if cfg != nil {
		listeners = cfg.Listeners
	}
	if len(listeners) == 0 {
		out = append(out, ListenerInfo{Port: actualPort, Host: g.Host, ActualPort: actualPort, Models: []string{}, Primary: true, AdminOnly: false})
		return out
	}
	var matched *config.ListenerConfig
	if port > 0 {
		for i := range listeners {
			if listeners[i].Port == float64(port) {
				matched = &listeners[i]
				break
			}
		}
	}
	mainInfo := ListenerInfo{Port: actualPort, Host: g.Host, ActualPort: actualPort, Models: []string{}, Primary: true, AdminOnly: matched == nil}
	if matched != nil {
		mainInfo.Port = int(matched.Port)
		mainInfo.Models = append([]string{}, matched.Models...)
	}
	out = append(out, mainInfo)
	g.listenerMu.Lock()
	for _, l := range listeners {
		if matched != nil && l.Port == matched.Port {
			continue
		}
		entry := g.extraListeners[int(l.Port)]
		if entry != nil {
			ec := entry.ctx()
			out = append(out, ListenerInfo{Port: entry.Port, Host: entry.Host, ActualPort: entry.ActualPort, Models: append([]string{}, ec.Models...), Primary: false, AdminOnly: false})
		} else {
			host := l.Host
			if host == "" {
				host = g.Host
			}
			out = append(out, ListenerInfo{Port: int(l.Port), Host: host, ActualPort: 0, Models: append([]string{}, l.Models...), Primary: false, AdminOnly: false})
		}
	}
	g.listenerMu.Unlock()
	return out
}

// ---------------- 生命周期 ----------------

func (g *Gateway) Start() (map[string]any, error) {
	g.mu.RLock()
	started := g.started
	g.mu.RUnlock()
	if started {
		return map[string]any{"host": g.Host, "port": g.ActualPort, "listeners": g.getListeners()}, nil
	}
	if g.initErr != nil {
		return nil, g.initErr
	}
	if g.APIKeys != nil {
		if lerr := g.APIKeys.LoadErr(); lerr != "" {
			return nil, fmt.Errorf("加载 API Key 失败：%s", lerr)
		}
	}
	cfg, created, err := config.LoadOrCreateConfig(g.ConfigPath)
	if err != nil {
		return nil, err
	}
	g.applyConfig(cfg, true)
	if cfg.Observability.Audit.Enabled {
		g.Audit = NewAuditLogger(g.DataDir, int(cfg.Observability.Audit.MaxEntries), int64(cfg.Observability.Audit.MaxFileMb))
		g.Audit.SetDistributed(g.Distributed())
		g.Audit.ConfigureShipping(cfg.Observability.Audit.Ship, g.Metrics)
	} else {
		g.Audit = nil
	}
	if g.Tracer != nil {
		g.Tracer.Configure(cfg.Observability.Tracing)
	}
	if g.Cluster != nil {
		g.Cluster.Configure(cfg)
		g.Cluster.Start()
	}
	if g.Auth != nil {
		g.Auth.ApplyConfigAuth(cfg.Auth)
		if g.AutoBootstrapAuth && !g.Auth.disabled && g.Auth.UsingDefaultPasswords() {
			creds, bootstrapped, berr := g.Auth.BootstrapRandomPasswords(cfg.Auth)
			if berr != nil {
				g.Logger.Warn("[系统] 生成初始随机密码失败：" + berr.Error() + "（仍使用默认密码，请通过环境变量或修改密码设置）")
			} else if bootstrapped {
				var sb strings.Builder
				sb.WriteString("Airu initial credentials (generated once; change after first login)\n")
				sb.WriteString("admin username: " + g.Auth.adminUser + "\nadmin password: " + creds[RoleAdmin] + "\n")
				sb.WriteString("superuser username: " + g.Auth.superUser + "\nsuperuser password: " + creds[RoleSuperuser] + "\n")
				credPath := filepath.Join(g.DataDir, "INITIAL_CREDENTIALS.txt")
				if g.DataDir != "" {
					if err := os.MkdirAll(g.DataDir, 0o750); err == nil {
						_ = os.WriteFile(credPath, []byte(sb.String()), 0o600)
						_ = os.Chmod(credPath, 0o600)
					}
				}
				g.Logger.Warn("[系统] 未配置登录密码，已生成初始随机密码并写入 " + credPath + "（只显示一次）")
				g.Logger.Warn("[系统] 管理员 " + g.Auth.adminUser + " 初始密码：" + creds[RoleAdmin])
				g.Logger.Warn("[系统] 超级用户 " + g.Auth.superUser + " 初始密码：" + creds[RoleSuperuser])
			}
		}
	}
	g.configureLogger(cfg)
	if created {
		g.Logger.Info(fmt.Sprintf("[配置] 未找到配置文件，已生成默认配置：%s", g.ConfigPath))
	}
	addr := net.JoinHostPort(g.Host, strconv.Itoa(g.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "address already in use") || strings.Contains(low, "only one usage") {
			return nil, fmt.Errorf("端口 %d 已被占用", g.Port)
		}
		if strings.Contains(low, "permission") || strings.Contains(low, "access") {
			return nil, fmt.Errorf("无权限监听 %s:%d", g.Host, g.Port)
		}
		return nil, err
	}
	g.mainListener = ln
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		g.ActualPort = tcpAddr.Port
	} else {
		g.ActualPort = g.Port
	}
	g.mainServer = g.newHTTPServer(g.makeHandler(func() listenerCtx { return g.mainListenerCtx() }))
	go func() {
		if err := g.mainServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			g.Logger.Error(fmt.Sprintf("[系统] 主监听端口服务异常：%v", err))
		}
	}()
	if err := g.reconcileListeners(cfg); err != nil {
		_ = g.mainServer.Close()
		return nil, err
	}
	g.mu.Lock()
	g.started = true
	g.startedAt = time.Now().UnixMilli()
	g.mu.Unlock()
	g.Logger.Info(fmt.Sprintf("[系统] %s v%s 已启动，监听 http://%s:%d", util.ServiceName, util.Version, util.FormatHostForDisplay(g.Host), g.ActualPort))
	mainCtx := g.mainListenerCtx()
	if mainCtx.AdminOnly {
		g.Logger.Info("[系统] 已配置模型监听端口：主端口仅提供看板 / 健康检查 / 管理接口，模型请求请走下方模型监听端口")
	} else if len(cfg.Listeners) > 0 {
		desc := "开放模型：全部"
		if len(mainCtx.Models) > 0 {
			desc = "开放模型：" + strings.Join(mainCtx.Models, "、")
		}
		g.Logger.Info("[系统] 主端口同时作为模型监听端口（" + desc + "）")
	}
	g.Logger.Info(fmt.Sprintf("[系统] 数据目录：%s；配置文件：%s；PID：%d", g.DataDir, g.ConfigPath, os.Getpid()))
	if len(cfg.Models) == 0 {
		g.Logger.Info("[系统] 尚未配置模型路由。请打开运行看板 → 数据源 / 服务实例 / 模型路由完成配置。")
	} else {
		g.Logger.Info(fmt.Sprintf("[系统] 已加载模型 %d 个、服务实例 %d 个、数据源 %d 个", len(cfg.Models), len(cfg.Upstreams), len(cfg.Datasources)))
	}
	if g.Auth != nil && g.Auth.disabled {
		g.Logger.Info("[系统] 已通过测试选项禁用用户权限校验（仅用于测试）")
	} else if g.Auth != nil {
		g.Logger.Info(fmt.Sprintf("[系统] 用户权限已启用：管理员账号 %s、超级用户账号 %s（看板公开只读；旧 --admin-token 仍兼容为超级用户令牌）", g.Auth.adminUser, g.Auth.superUser))
		if g.Auth.UsingDefaultPasswords() {
			g.Logger.Info("[系统] 正在使用默认登录密码，生产环境请通过 AIRU_ADMIN_PASSWORD / AIRU_SUPER_PASSWORD 或登录后修改密码")
		}
	}
	if cfg.Auth != nil && (strings.TrimSpace(cfg.Auth.AdminPassword) != "" || strings.TrimSpace(cfg.Auth.SuperPassword) != "") {
		g.Logger.Warn("[安全] 配置文件 auth 段包含明文登录密码，建议改用 AIRU_ADMIN_PASSWORD / AIRU_SUPER_PASSWORD 环境变量，或登录修改密码后从配置文件中移除明文密码")
	}
	if g.RateLimiter != nil {
		g.RateLimiter.Load()
	}
	if g.Recorder != nil {
		g.Recorder.Start()
	}
	g.Watchdog.Start()
	g.Collector.Start()
	return map[string]any{"host": g.Host, "port": g.ActualPort, "listeners": g.getListeners()}, nil
}

func (g *Gateway) Stop(reason string, exitCode int, grace time.Duration) error {
	g.stopMu.Lock()
	if g.stopStarted {
		done := g.stopDone
		g.stopMu.Unlock()
		<-done
		return g.stopErr
	}
	g.stopStarted = true
	g.stopMu.Unlock()

	g.mu.Lock()
	g.shuttingDown = true
	g.shutdownReason = reason
	started := g.started
	g.mu.Unlock()
	if started {
		g.Logger.Info(fmt.Sprintf("[系统] 正在停止服务（%s），最多等待 %dms 让在途请求结束…", reason, int(grace/time.Millisecond)))
	}
	g.Collector.Stop()
	g.Watchdog.Stop()
	if g.Pool != nil {
		g.Pool.Close()
	}
	g.clientMu.Lock()
	for _, item := range g.promClients {
		item.client.CloseIdleConnections()
	}
	g.promClients = map[string]*promClientEntry{}
	for _, item := range g.upClients {
		if item.transport != nil {
			item.transport.CloseIdleConnections()
		}
	}
	g.upClients = map[string]*upClientEntry{}
	g.clientMu.Unlock()

	servers := make([]*http.Server, 0)
	g.mu.RLock()
	if g.mainServer != nil {
		servers = append(servers, g.mainServer)
	}
	g.mu.RUnlock()
	g.listenerMu.Lock()
	for _, e := range g.extraListeners {
		if e.server != nil {
			servers = append(servers, e.server)
		}
	}
	g.extraListeners = map[int]*extraListener{}
	g.listenerMu.Unlock()

	if len(servers) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		done := make(chan struct{})
		go func() {
			var wg sync.WaitGroup
			for _, srv := range servers {
				wg.Add(1)
				go func(s *http.Server) {
					defer wg.Done()
					_ = s.Shutdown(ctx)
				}(srv)
			}
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-ctx.Done():
		}
		for _, srv := range servers {
			_ = srv.Close()
		}
	}
	g.mu.Lock()
	g.started = false
	g.mu.Unlock()
	if g.APIKeys != nil {
		_ = g.APIKeys.Flush()
	}
	if g.Cache != nil {
		g.Cache.Close()
	}
	if g.Audit != nil {
		g.Audit.Close()
	}
	g.mu.RLock()
	ds := g.distributed
	g.mu.RUnlock()
	if ds != nil {
		ds.Close()
	}
	if g.ledger != nil {
		g.ledger.Close()
	}
	if g.modelDisc != nil {
		g.modelDisc.Stop()
	}
	g.mu.RLock()
	jwtRt := g.jwtRuntime
	g.mu.RUnlock()
	if jwtRt != nil {
		jwtRt.Close()
	}
	if g.RateLimiter != nil {
		g.RateLimiter.Flush()
	}
	if g.Recorder != nil {
		g.Recorder.Stop()
	}
	if g.Cluster != nil {
		g.Cluster.Stop()
	}
	if g.Tracer != nil {
		g.Tracer.Close()
	}
	g.Logger.Info(fmt.Sprintf("[系统] 服务已停止（%s）", reason))
	g.Logger.Stop()
	g.stopMu.Lock()
	g.stopErr = nil
	close(g.stopDone)
	g.stopMu.Unlock()
	if g.ExitOnShutdown {
		code := exitCode
		go func() {
			time.Sleep(20 * time.Millisecond)
			os.Exit(code)
		}()
	}
	return nil
}

// ---------------- 健康检查 ----------------

func (g *Gateway) readSupervisorInfo() map[string]any {
	if !g.Supervised {
		return nil
	}
	now := time.Now().UnixMilli()
	g.mu.RLock()
	at := g.supervisorCache.at
	info := g.supervisorCache.info
	g.mu.RUnlock()
	if now-at < 800 {
		return info
	}
	var parsed map[string]any
	if data, err := os.ReadFile(filepath.Join(g.DataDir, "supervisor.json")); err == nil {
		_ = json.Unmarshal(data, &parsed)
	}
	g.mu.Lock()
	g.supervisorCache.at = now
	g.supervisorCache.info = parsed
	g.mu.Unlock()
	return parsed
}

func (g *Gateway) GetHealth() map[string]any {
	worker := g.Watchdog.Health()
	g.mu.RLock()
	shutting := g.shuttingDown
	reason := g.shutdownReason
	startedAt := g.startedAt
	g.mu.RUnlock()
	wdOK, _ := worker["ok"].(bool)
	ok := !shutting && wdOK
	uptime := int64(0)
	if startedAt > 0 {
		uptime = time.Now().UnixMilli() - startedAt
	}
	watch := map[string]any{}
	for k, v := range worker {
		watch[k] = v
	}
	if g.Supervised {
		watch["mode"] = "supervised"
	} else if g.Role == "supervisor" {
		watch["mode"] = "supervisor"
	} else {
		watch["mode"] = "standalone"
	}
	watch["supervisor"] = g.readSupervisorInfo()
	return map[string]any{
		"ok": ok, "service": util.ServiceName, "version": util.Version, "role": g.Role,
		"pid": os.Getpid(), "uptimeMs": uptime,
		"shuttingDown": shutting, "shutdownReason": reason,
		"worker": worker, "watchdog": watch,
	}
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *statusCaptureWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusCaptureWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusCaptureWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func httpPathGroup(path string) string {
	switch path {
	case "/", "/healthz", "/metrics", "/v1/models":
		return path
	}
	if strings.HasPrefix(path, "/api/") {
		rest := strings.TrimPrefix(path, "/api/")
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			return "/api/" + rest[:i] + "/*"
		}
		return "/api/" + rest
	}
	if strings.HasPrefix(path, "/assets/") {
		return "/assets/*"
	}
	if strings.HasPrefix(path, "/internal/cluster/") {
		return "/internal/cluster/*"
	}
	return "/other"
}

func resolveModelRoute(cfg *config.Config, name string) *config.ModelRoute {
	if cfg == nil {
		return nil
	}
	for i := range cfg.Models {
		if cfg.Models[i].Name == name {
			return &cfg.Models[i]
		}
	}
	for i := range cfg.Models {
		for _, alias := range cfg.Models[i].Aliases {
			if alias == name {
				return &cfg.Models[i]
			}
		}
	}
	return nil
}

func (g *Gateway) serveSingleModel(w http.ResponseWriter, id string, allowed []string, head bool, org string, keyFilter keyModelFilter) {
	cfg := g.Config()
	route := resolveModelRoute(cfg, id)
	discovered := false
	if route != nil && route.Org != "" && route.Org != org {
		// Route belongs to another org: treat as invisible and allow discovery to resolve the name.
		route = nil
	}
	if route != nil {
		if !route.Enabled {
			sendOpenAIError(w, 404, fmt.Sprintf("模型「%s」不存在或未启用", id), "invalid_request_error", "model_not_found")
			return
		}
		if !keyFilter.allowsModel(route) {
			sendOpenAIError(w, 404, fmt.Sprintf("模型「%s」不存在或未启用", id), "invalid_request_error", "model_not_found")
			return
		}
	} else if cfg != nil && cfg.ModelDiscovery.Enabled && cfg.ModelDiscovery.ExposeUnconfigured && g.modelDisc != nil {
		if ids := g.modelDisc.UpstreamsForModel(id, org); len(ids) > 0 {
			if !keyFilter.allowsNames(id) {
				sendOpenAIError(w, 404, fmt.Sprintf("模型「%s」不存在或未启用", id), "invalid_request_error", "model_not_found")
				return
			}
			discovered = true
		}
	}
	if route == nil && !discovered {
		sendOpenAIError(w, 404, fmt.Sprintf("模型「%s」不存在或未启用", id), "invalid_request_error", "model_not_found")
		return
	}
	if len(allowed) > 0 {
		ok := contains(allowed, id)
		if !ok && route != nil {
			ok = contains(allowed, route.Name)
			if !ok {
				for _, a := range route.Aliases {
					if contains(allowed, a) {
						ok = true
						break
					}
				}
			}
		}
		if !ok {
			sendOpenAIError(w, 404, fmt.Sprintf("模型「%s」未在当前端口开放", id), "invalid_request_error", "model_port_mismatch")
			return
		}
	}
	created := g.startedAt / 1000
	if created == 0 {
		created = time.Now().Unix()
	}
	ownedBy := "airu"
	if discovered {
		ownedBy = "airu-discovered"
	}
	obj := map[string]any{"id": id, "object": "model", "created": created, "owned_by": ownedBy}
	if route != nil && route.Name != id {
		obj["root"] = route.Name
	}
	body, _ := json.Marshal(obj)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if !head {
		_, _ = w.Write(body)
	}
}

// applyCORS adds CORS headers for allowed origins and handles preflight requests.
// Returns true when an OPTIONS preflight was handled.
func (g *Gateway) applyCORS(w http.ResponseWriter, r *http.Request, pathname string) bool {
	cfg := g.Config()
	if cfg == nil || !cfg.CORS.Enabled || strings.HasPrefix(pathname, "/internal/cluster/") {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return false
	}
	c := cfg.CORS
	wildcard, allowed := false, false
	for _, o := range c.AllowOrigins {
		if o == "*" {
			wildcard, allowed = true, true
		} else if strings.EqualFold(strings.TrimRight(o, "/"), strings.TrimRight(origin, "/")) {
			allowed = true
		}
	}
	if !allowed {
		return false
	}
	h := w.Header()
	if wildcard && !c.AllowCredentials {
		h.Set("Access-Control-Allow-Origin", "*")
	} else {
		h.Set("Access-Control-Allow-Origin", origin)
		h.Add("Vary", "Origin")
	}
	if c.AllowCredentials {
		h.Set("Access-Control-Allow-Credentials", "true")
	}
	if len(c.ExposeHeaders) > 0 {
		h.Set("Access-Control-Expose-Headers", strings.Join(c.ExposeHeaders, ", "))
	}
	if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
		h.Set("Access-Control-Allow-Methods", strings.Join(c.AllowMethods, ", "))
		if len(c.AllowHeaders) > 0 {
			h.Set("Access-Control-Allow-Headers", strings.Join(c.AllowHeaders, ", "))
		} else if reqHeaders := strings.TrimSpace(r.Header.Get("Access-Control-Request-Headers")); reqHeaders != "" {
			h.Set("Access-Control-Allow-Headers", reqHeaders)
		}
		h.Set("Access-Control-Max-Age", strconv.Itoa(int(c.MaxAgeSec)))
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}

// tryAcquireModelConcurrency enforces an optional per-model in-flight request cap across all upstreams.
func (g *Gateway) tryAcquireModelConcurrency(model string, limit int) bool {
	if g == nil || limit <= 0 {
		return true
	}
	g.modelConcMu.Lock()
	defer g.modelConcMu.Unlock()
	if g.modelInflight == nil {
		g.modelInflight = map[string]int{}
	}
	if g.modelInflight[model] >= limit {
		return false
	}
	g.modelInflight[model]++
	return true
}

func (g *Gateway) releaseModelConcurrency(model string) {
	if g == nil {
		return
	}
	g.modelConcMu.Lock()
	if g.modelInflight != nil {
		if n := g.modelInflight[model]; n > 1 {
			g.modelInflight[model] = n - 1
		} else {
			delete(g.modelInflight, model)
		}
	}
	g.modelConcMu.Unlock()
}

func (g *Gateway) modelConcurrencyActive(model string) int {
	if g == nil {
		return 0
	}
	g.modelConcMu.Lock()
	defer g.modelConcMu.Unlock()
	return g.modelInflight[model]
}

// applySecurityHeaders sets conservative browser security headers on all gateway responses.
func (g *Gateway) applySecurityHeaders(w http.ResponseWriter) {
	cfg := g.Config()
	if cfg == nil || !cfg.SecurityHeaders.Enabled || w == nil {
		return
	}
	h := w.Header()
	sh := cfg.SecurityHeaders
	if h.Get("X-Content-Type-Options") == "" {
		h.Set("X-Content-Type-Options", "nosniff")
	}
	if sh.FrameOptions != "" {
		h.Set("X-Frame-Options", sh.FrameOptions)
	}
	if sh.ReferrerPolicy != "" {
		h.Set("Referrer-Policy", sh.ReferrerPolicy)
	}
	if sh.PermissionsPolicy != "" {
		h.Set("Permissions-Policy", sh.PermissionsPolicy)
	}
	if sh.ContentSecurityPolicy != "" {
		h.Set("Content-Security-Policy", sh.ContentSecurityPolicy)
	}
}
