package config

import (
	"crypto/x509"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
)

// TracingConfig configures optional OpenTelemetry OTLP/HTTP JSON span export.
type TracingConfig struct {
	Enabled         bool              `json:"enabled"`
	OTLPEndpoint    string            `json:"otlpEndpoint"`
	SampleRate      float64           `json:"sampleRate"`
	ServiceName     string            `json:"serviceName"`
	Headers         map[string]string `json:"headers,omitempty"`
	Insecure        bool              `json:"insecure"`
	TLSCAFile       string            `json:"tlsCaFile,omitempty"`
	TimeoutMs       float64           `json:"timeoutMs"`
	BatchSize       float64           `json:"batchSize"`
	FlushIntervalMs float64           `json:"flushIntervalMs"`
	MaxQueueSize    float64           `json:"maxQueueSize"`
	RetryMax        float64           `json:"retryMax"`
	RetryBackoffMs  float64           `json:"retryBackoffMs"`
}

// AuditShipConfig configures external audit log shipping via webhook or syslog (UDP/TCP RFC5424).
type AuditShipConfig struct {
	Enabled   bool              `json:"enabled"`
	Type      string            `json:"type"`     // webhook | syslog
	URL       string            `json:"url"`      // webhook URL or syslog host:port / udp:// / tcp://
	Protocol  string            `json:"protocol"` // syslog: udp | tcp
	TimeoutMs float64           `json:"timeoutMs"`
	Headers   map[string]string `json:"headers,omitempty"`
}

// AuditConfig configures the admin/security audit log.
type AuditConfig struct {
	Enabled    bool            `json:"enabled"`
	MaxEntries float64         `json:"maxEntries"`
	MaxFileMb  float64         `json:"maxFileMb"`
	Ship       AuditShipConfig `json:"ship"`
}

// ObservabilityConfig groups gateway self-observability options.
type ObservabilityConfig struct {
	MetricsEnabled     bool          `json:"metricsEnabled"`
	MetricsPath        string        `json:"metricsPath"`
	MetricsRequireAuth bool          `json:"metricsRequireAuth"`
	PprofEnabled       bool          `json:"pprofEnabled"`
	Tracing            TracingConfig `json:"tracing"`
	Audit              AuditConfig   `json:"audit"`
}

// APIKeysConfig controls gateway-issued API keys for inference endpoints.
type APIKeysConfig struct {
	RequireForInference bool `json:"requireForInference"`
	// ForwardClientKey forwards the gateway-issued API key to the upstream when requireForInference is enabled.
	// Default false strips gateway keys before forwarding (prevents leaking gateway keys to upstream logs).
	ForwardClientKey bool `json:"forwardClientKey"`
}

// HooksTarget configures one external HTTP policy hook endpoint.
type HooksTarget struct {
	Enabled     bool              `json:"enabled"`
	URL         string            `json:"url"`
	TimeoutMs   float64           `json:"timeoutMs"`
	FailureMode string            `json:"failureMode"` // open | closed
	Headers     map[string]string `json:"headers,omitempty"`
}

// HooksConfig configures external pre-request and post-response HTTP policy hooks.
type HooksConfig struct {
	Enabled      bool        `json:"enabled"`
	PreRequest   HooksTarget `json:"preRequest"`
	PostResponse HooksTarget `json:"postResponse"`
}

// PIIGuardConfig configures local regex-based PII redaction on request JSON strings.
type PIIGuardConfig struct {
	Enabled     bool     `json:"enabled"`
	Types       []string `json:"types"`
	Replacement string   `json:"replacement"`
}

// PromptInjectionConfig configures local prompt-injection pattern checks.
type PromptInjectionConfig struct {
	Enabled       bool     `json:"enabled"`
	Action        string   `json:"action"` // block | log
	ExtraPatterns []string `json:"extraPatterns,omitempty"`
}

// GuardrailsConfig configures built-in request guardrails (PII redaction, prompt-injection/block patterns).
type GuardrailsConfig struct {
	Enabled         bool                  `json:"enabled"`
	PII             PIIGuardConfig        `json:"pii"`
	PromptInjection PromptInjectionConfig `json:"promptInjection"`
	BlockPatterns   []string              `json:"blockPatterns,omitempty"`
	MaxPromptChars  float64               `json:"maxPromptChars"`
	Moderation      ModerationConfig      `json:"moderation"`
}

// SSOConfig configures trusted reverse-proxy header SSO (e.g. oauth2-proxy/Authentik/Authelia in front).
type SSOConfig struct {
	Enabled         bool     `json:"enabled"`
	HeaderUser      string   `json:"headerUser"`
	HeaderEmail     string   `json:"headerEmail"`
	HeaderGroups    string   `json:"headerGroups"`
	AdminGroups     []string `json:"adminGroups"`
	SuperuserGroups []string `json:"superuserGroups"`
	DefaultRole     string   `json:"defaultRole"` // viewer | admin
	TrustedProxies  []string `json:"trustedProxies"`
}

// SecurityHeadersConfig configures safe HTTP response headers (defaults enabled).
type SecurityHeadersConfig struct {
	Enabled               bool   `json:"enabled"`
	ContentSecurityPolicy string `json:"csp"`
	FrameOptions          string `json:"frameOptions"`
	ReferrerPolicy        string `json:"referrerPolicy"`
	PermissionsPolicy     string `json:"permissionsPolicy"`
}

// ClusterConfig enables optional multi-instance control-plane replication.
type ClusterConfig struct {
	Enabled        bool     `json:"enabled"`
	NodeID         string   `json:"nodeId"`
	Peers          []string `json:"peers"`
	SyncIntervalMs float64  `json:"syncIntervalMs"`
	LeaderElection bool     `json:"leaderElection"`
	LeaderTtlSec   float64  `json:"leaderTtlSec"`
}

func DefaultAuditShip() AuditShipConfig {
	return AuditShipConfig{Enabled: false, Type: "webhook", URL: "", Protocol: "udp", TimeoutMs: 2000, Headers: map[string]string{}}
}

func normalizeAuditShip(raw any) AuditShipConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultAuditShip()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	typ := strings.ToLower(strings.TrimSpace(toStr(src["type"])))
	if typ == "" {
		typ = d.Type
	}
	proto := strings.ToLower(strings.TrimSpace(toStr(src["protocol"])))
	if proto == "" {
		proto = d.Protocol
	}
	out := AuditShipConfig{
		Enabled: enabled, Type: typ, URL: strings.TrimSpace(toStr(src["url"])), Protocol: proto,
		TimeoutMs: numOr(src["timeoutMs"], d.TimeoutMs), Headers: map[string]string{},
	}
	if rawHeaders, ok := isMap(src["headers"]); ok {
		for k, v := range rawHeaders {
			name := strings.TrimSpace(k)
			if name != "" {
				out.Headers[name] = toStr(v)
			}
		}
	}
	return out
}

func DefaultObservability() ObservabilityConfig {
	return ObservabilityConfig{
		MetricsEnabled:     true,
		MetricsPath:        "/metrics",
		MetricsRequireAuth: false,
		PprofEnabled:       false,
		Tracing: TracingConfig{
			Enabled: false, OTLPEndpoint: "", SampleRate: 1.0, ServiceName: "airu",
			Headers: map[string]string{}, TimeoutMs: 5000, BatchSize: 128, FlushIntervalMs: 2000,
			MaxQueueSize: 512, RetryMax: 3, RetryBackoffMs: 200,
		},
		Audit: AuditConfig{
			Enabled: true, MaxEntries: 5000, MaxFileMb: 20,
			Ship: DefaultAuditShip(),
		},
	}
}

func DefaultAPIKeys() APIKeysConfig {
	return APIKeysConfig{RequireForInference: false}
}

func DefaultHooks() HooksConfig {
	return HooksConfig{
		Enabled:      false,
		PreRequest:   HooksTarget{Enabled: false, TimeoutMs: 2000, FailureMode: "open", Headers: map[string]string{}},
		PostResponse: HooksTarget{Enabled: false, TimeoutMs: 2000, FailureMode: "open", Headers: map[string]string{}},
	}
}

func DefaultGuardrails() GuardrailsConfig {
	return GuardrailsConfig{
		Enabled: false,
		PII:     PIIGuardConfig{Enabled: false, Types: []string{"email", "phone", "credit_card", "id_card"}, Replacement: "[REDACTED]"},
		PromptInjection: PromptInjectionConfig{
			Enabled: true, Action: "block",
		},
		BlockPatterns:  []string{},
		MaxPromptChars: 0,
		Moderation:     DefaultModeration(),
	}
}

const defaultCSP = "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self'; font-src 'self' data:; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"

func DefaultSecurityHeaders() SecurityHeadersConfig {
	return SecurityHeadersConfig{
		Enabled: true, ContentSecurityPolicy: defaultCSP, FrameOptions: "DENY",
		ReferrerPolicy: "no-referrer", PermissionsPolicy: "camera=(), microphone=(), geolocation=()",
	}
}

func normalizeSecurityHeaders(raw any) SecurityHeadersConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultSecurityHeaders()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	out := SecurityHeadersConfig{
		Enabled:               enabled,
		ContentSecurityPolicy: strings.TrimSpace(toStr(src["csp"])),
		FrameOptions:          strings.TrimSpace(toStr(src["frameOptions"])),
		ReferrerPolicy:        strings.TrimSpace(toStr(src["referrerPolicy"])),
		PermissionsPolicy:     strings.TrimSpace(toStr(src["permissionsPolicy"])),
	}
	if out.ContentSecurityPolicy == "" {
		out.ContentSecurityPolicy = d.ContentSecurityPolicy
	}
	if out.FrameOptions == "" {
		out.FrameOptions = d.FrameOptions
	}
	if out.ReferrerPolicy == "" {
		out.ReferrerPolicy = d.ReferrerPolicy
	}
	if out.PermissionsPolicy == "" {
		out.PermissionsPolicy = d.PermissionsPolicy
	}
	return out
}

func DefaultSSO() SSOConfig {
	return SSOConfig{
		Enabled: false, HeaderUser: "X-Auth-Request-User", HeaderEmail: "X-Auth-Request-Email",
		HeaderGroups: "X-Auth-Request-Groups", AdminGroups: []string{}, SuperuserGroups: []string{},
		DefaultRole: "viewer", TrustedProxies: []string{},
	}
}

func normalizeSSO(raw any) SSOConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultSSO()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	out := SSOConfig{
		Enabled:         enabled,
		HeaderUser:      strings.TrimSpace(toStr(src["headerUser"])),
		HeaderEmail:     strings.TrimSpace(toStr(src["headerEmail"])),
		HeaderGroups:    strings.TrimSpace(toStr(src["headerGroups"])),
		AdminGroups:     normalizeStringList(src["adminGroups"], d.AdminGroups),
		SuperuserGroups: normalizeStringList(src["superuserGroups"], d.SuperuserGroups),
		DefaultRole:     strings.ToLower(strings.TrimSpace(toStr(src["defaultRole"]))),
		TrustedProxies:  normalizeStringList(src["trustedProxies"], d.TrustedProxies),
	}
	if out.HeaderUser == "" {
		out.HeaderUser = d.HeaderUser
	}
	if out.HeaderEmail == "" {
		out.HeaderEmail = d.HeaderEmail
	}
	if out.HeaderGroups == "" {
		out.HeaderGroups = d.HeaderGroups
	}
	if out.DefaultRole == "" {
		out.DefaultRole = d.DefaultRole
	}
	return out
}

func DefaultCluster() ClusterConfig {
	return ClusterConfig{Enabled: false, NodeID: "", Peers: []string{}, SyncIntervalMs: 5000, LeaderElection: true, LeaderTtlSec: 15}
}

func normalizeObservability(raw any) ObservabilityConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultObservability()
	boolVal := func(m map[string]any, key string, def bool) bool {
		if v, ok := m[key].(bool); ok {
			return v
		}
		return def
	}
	metricsPath := strings.TrimSpace(toStr(src["metricsPath"]))
	if metricsPath == "" {
		metricsPath = d.MetricsPath
	}
	tSrc := mergeRaw(src, "tracing")
	tracing := TracingConfig{
		Enabled:         boolVal(tSrc, "enabled", d.Tracing.Enabled),
		OTLPEndpoint:    strings.TrimSpace(toStr(tSrc["otlpEndpoint"])),
		SampleRate:      numOr(tSrc["sampleRate"], d.Tracing.SampleRate),
		ServiceName:     strings.TrimSpace(toStr(tSrc["serviceName"])),
		Insecure:        boolVal(tSrc, "insecure", d.Tracing.Insecure),
		TLSCAFile:       strings.TrimSpace(toStr(tSrc["tlsCaFile"])),
		TimeoutMs:       numOr(tSrc["timeoutMs"], d.Tracing.TimeoutMs),
		BatchSize:       numOr(tSrc["batchSize"], d.Tracing.BatchSize),
		FlushIntervalMs: numOr(tSrc["flushIntervalMs"], d.Tracing.FlushIntervalMs),
		MaxQueueSize:    numOr(tSrc["maxQueueSize"], d.Tracing.MaxQueueSize),
		RetryMax:        numOr(tSrc["retryMax"], d.Tracing.RetryMax),
		RetryBackoffMs:  numOr(tSrc["retryBackoffMs"], d.Tracing.RetryBackoffMs),
		Headers:         normalizeTracingHeaders(tSrc["headers"]),
	}
	if tracing.ServiceName == "" {
		tracing.ServiceName = d.Tracing.ServiceName
	}
	auditSrc := mergeRaw(src, "audit")
	audit := AuditConfig{
		Enabled:    boolVal(auditSrc, "enabled", d.Audit.Enabled),
		MaxEntries: numOr(auditSrc["maxEntries"], d.Audit.MaxEntries),
		MaxFileMb:  numOr(auditSrc["maxFileMb"], d.Audit.MaxFileMb),
		Ship:       normalizeAuditShip(auditSrc["ship"]),
	}
	return ObservabilityConfig{
		MetricsEnabled:     boolVal(src, "metricsEnabled", d.MetricsEnabled),
		MetricsPath:        metricsPath,
		MetricsRequireAuth: boolVal(src, "metricsRequireAuth", d.MetricsRequireAuth),
		PprofEnabled:       boolVal(src, "pprofEnabled", d.PprofEnabled),
		Tracing:            tracing,
		Audit:              audit,
	}
}

func normalizeTracingHeaders(raw any) map[string]string {
	out := map[string]string{}
	m, ok := isMap(raw)
	if !ok || len(m) == 0 {
		return out
	}
	for k, v := range m {
		name := strings.TrimSpace(k)
		if name == "" {
			name = k
		}
		val := strings.TrimSpace(toStr(v))
		if val == "" {
			continue
		}
		out[name] = val
	}
	return out
}

func normalizeAPIKeys(raw any) APIKeysConfig {
	src, _ := isMap(raw)
	d := DefaultAPIKeys()
	if v, ok := src["requireForInference"].(bool); ok {
		d.RequireForInference = v
	}
	if v, ok := src["forwardClientKey"].(bool); ok {
		d.ForwardClientKey = v
	}
	return d
}

func normalizeHookTarget(raw any, defaults HooksTarget) HooksTarget {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	out := HooksTarget{
		Enabled:     defaults.Enabled,
		URL:         strings.TrimSpace(toStr(src["url"])),
		TimeoutMs:   numOr(src["timeoutMs"], defaults.TimeoutMs),
		FailureMode: strings.ToLower(strings.TrimSpace(toStr(src["failureMode"]))),
		Headers:     map[string]string{},
	}
	if v, ok := src["enabled"].(bool); ok {
		out.Enabled = v
	}
	if out.FailureMode == "" {
		out.FailureMode = defaults.FailureMode
	}
	if rawHeaders, ok := isMap(src["headers"]); ok {
		for k, v := range rawHeaders {
			name := strings.TrimSpace(k)
			if name == "" {
				continue
			}
			out.Headers[name] = toStr(v)
		}
	}
	return out
}

func normalizeHooks(raw any) HooksConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultHooks()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	return HooksConfig{
		Enabled:      enabled,
		PreRequest:   normalizeHookTarget(src["preRequest"], d.PreRequest),
		PostResponse: normalizeHookTarget(src["postResponse"], d.PostResponse),
	}
}

func normalizeGuardrails(raw any) GuardrailsConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultGuardrails()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	piiSrc := mergeRaw(src, "pii")
	pii := PIIGuardConfig{
		Enabled:     d.PII.Enabled,
		Types:       append([]string{}, d.PII.Types...),
		Replacement: strings.TrimSpace(toStr(piiSrc["replacement"])),
	}
	if pii.Replacement == "" {
		pii.Replacement = d.PII.Replacement
	}
	if v, ok := piiSrc["enabled"].(bool); ok {
		pii.Enabled = v
	}
	if rawTypes, ok := piiSrc["types"]; ok && rawTypes != nil {
		if arr, ok := rawTypes.([]any); ok {
			list := make([]string, 0, len(arr))
			for _, item := range arr {
				t := strings.ToLower(strings.TrimSpace(toStr(item)))
				if t != "" && !contains(list, t) {
					list = append(list, t)
				}
			}
			pii.Types = list
		}
	}
	piSrc := mergeRaw(src, "promptInjection")
	pi := PromptInjectionConfig{
		Enabled: d.PromptInjection.Enabled, Action: strings.ToLower(strings.TrimSpace(toStr(piSrc["action"]))),
	}
	if pi.Action == "" {
		pi.Action = d.PromptInjection.Action
	}
	if v, ok := piSrc["enabled"].(bool); ok {
		pi.Enabled = v
	}
	if arr, ok := piSrc["extraPatterns"].([]any); ok {
		for _, item := range arr {
			p := strings.TrimSpace(toStr(item))
			if p != "" {
				pi.ExtraPatterns = append(pi.ExtraPatterns, p)
			}
		}
	}
	gr := GuardrailsConfig{Enabled: enabled, PII: pii, PromptInjection: pi, BlockPatterns: []string{}, MaxPromptChars: numOr(src["maxPromptChars"], d.MaxPromptChars), Moderation: normalizeModeration(src["moderation"])}
	if arr, ok := src["blockPatterns"].([]any); ok {
		for _, item := range arr {
			p := strings.TrimSpace(toStr(item))
			if p != "" {
				gr.BlockPatterns = append(gr.BlockPatterns, p)
			}
		}
	}
	return gr
}

func normalizeCluster(raw any) ClusterConfig {
	src, _ := isMap(raw)
	d := DefaultCluster()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	peers := normalizeStringList(src["peers"], d.Peers)
	trimmedPeers := make([]string, 0, len(peers))
	for _, p := range peers {
		p = strings.TrimRight(strings.TrimSpace(p), "/")
		if p != "" {
			trimmedPeers = append(trimmedPeers, p)
		}
	}
	if trimmedPeers == nil {
		trimmedPeers = []string{}
	}
	leaderElection := d.LeaderElection
	if v, ok := src["leaderElection"].(bool); ok {
		leaderElection = v
	}
	leaderTtl := numOr(src["leaderTtlSec"], d.LeaderTtlSec)
	if leaderTtl < 5 {
		leaderTtl = 5
	}
	if leaderTtl > 300 {
		leaderTtl = 300
	}
	return ClusterConfig{
		Enabled:        enabled,
		NodeID:         strings.TrimSpace(toStr(src["nodeId"])),
		Peers:          trimmedPeers,
		SyncIntervalMs: numOr(src["syncIntervalMs"], d.SyncIntervalMs),
		LeaderElection: leaderElection,
		LeaderTtlSec:   leaderTtl,
	}
}

func validateExtensions(cfg *Config) []string {
	errors := []string{}
	obs := cfg.Observability
	if !strings.HasPrefix(obs.MetricsPath, "/") || len(obs.MetricsPath) > 128 || hasControlOrSpace(obs.MetricsPath) {
		errors = append(errors, "observability.metricsPath 无效（必须以 / 开头、不含空白或控制字符）")
	}
	tr := obs.Tracing
	if tr.SampleRate < 0 || tr.SampleRate > 1 || math.IsNaN(tr.SampleRate) {
		errors = append(errors, "observability.tracing.sampleRate 必须在 0~1 之间")
	}
	if tr.Enabled {
		if tr.OTLPEndpoint == "" {
			errors = append(errors, "observability.tracing.enabled=true 时必须填写 otlpEndpoint（OTLP/HTTP JSON，如 http://collector:4318）")
		} else if u, err := url.Parse(tr.OTLPEndpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errors = append(errors, "observability.tracing.otlpEndpoint 必须是有效的 http(s) URL")
		}
	}
	if len([]rune(tr.ServiceName)) > 128 || hasControl(tr.ServiceName) {
		errors = append(errors, "observability.tracing.serviceName 无效（最长 128 字符且不能含控制字符）")
	}
	if tr.TimeoutMs < 100 || tr.TimeoutMs > 60000 {
		errors = append(errors, "observability.tracing.timeoutMs 应在 100-60000 毫秒之间")
	}
	if tr.BatchSize < 1 || tr.BatchSize > 2048 || tr.BatchSize != math.Trunc(tr.BatchSize) {
		errors = append(errors, "observability.tracing.batchSize 应为 1-2048 的整数")
	}
	if tr.FlushIntervalMs < 100 || tr.FlushIntervalMs > 60000 {
		errors = append(errors, "observability.tracing.flushIntervalMs 应在 100-60000 毫秒之间")
	}
	if tr.MaxQueueSize < 1 || tr.MaxQueueSize > 100000 || tr.MaxQueueSize != math.Trunc(tr.MaxQueueSize) {
		errors = append(errors, "observability.tracing.maxQueueSize 应为 1-100000 的整数")
	}
	if tr.RetryMax < 0 || tr.RetryMax > 10 || tr.RetryMax != math.Trunc(tr.RetryMax) {
		errors = append(errors, "observability.tracing.retryMax 应为 0-10 的整数")
	}
	if tr.RetryBackoffMs < 10 || tr.RetryBackoffMs > 10000 {
		errors = append(errors, "observability.tracing.retryBackoffMs 应在 10-10000 毫秒之间")
	}
	if tr.TLSCAFile != "" {
		if len(tr.TLSCAFile) > 512 || hasControl(tr.TLSCAFile) {
			errors = append(errors, "observability.tracing.tlsCaFile 无效")
		} else if pem, err := os.ReadFile(tr.TLSCAFile); err != nil {
			errors = append(errors, fmt.Sprintf("observability.tracing.tlsCaFile 无法读取：%v", err))
		} else if pool := x509.NewCertPool(); !pool.AppendCertsFromPEM(pem) {
			errors = append(errors, "observability.tracing.tlsCaFile 不含有效 PEM 证书")
		}
	}
	for k, v := range tr.Headers {
		if strings.TrimSpace(k) == "" || len(k) > 128 || hasControlOrSpace(k) || len(v) > 4096 || hasControl(v) {
			errors = append(errors, fmt.Sprintf("observability.tracing.headers 中的请求头「%s」无效", k))
		}
	}
	if obs.Audit.Enabled {
		checkNumber(&errors, "observability.audit.maxEntries", obs.Audit.MaxEntries, fptr(100), fptr(100000), true)
		checkNumber(&errors, "observability.audit.maxFileMb", obs.Audit.MaxFileMb, fptr(1), fptr(1000), true)
		ship := obs.Audit.Ship
		if ship.Enabled {
			if ship.Type != "webhook" && ship.Type != "syslog" {
				errors = append(errors, "observability.audit.ship.type 只能是 webhook 或 syslog")
			}
			if ship.Type == "webhook" {
				if u, err := url.Parse(ship.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
					errors = append(errors, "observability.audit.ship.url 必须是有效的 http(s) URL（webhook）")
				}
			}
			if ship.Type == "syslog" {
				addr := ship.URL
				low := strings.ToLower(addr)
				if strings.HasPrefix(low, "udp://") || strings.HasPrefix(low, "tcp://") {
					if u, err := url.Parse(addr); err != nil || u.Host == "" {
						errors = append(errors, "observability.audit.ship.url 无效（syslog 应为 host:port 或 udp://host:port / tcp://host:port）")
					}
				} else if _, _, err := net.SplitHostPort(addr); err != nil {
					errors = append(errors, "observability.audit.ship.url 无效（syslog 应为 host:port 或 udp://host:port / tcp://host:port）")
				}
				if ship.Protocol != "udp" && ship.Protocol != "tcp" {
					errors = append(errors, "observability.audit.ship.protocol 只能是 udp 或 tcp")
				}
			}
			if ship.TimeoutMs < 100 || ship.TimeoutMs > 30000 {
				errors = append(errors, "observability.audit.ship.timeoutMs 应在 100-30000 毫秒之间")
			}
			if len(ship.Headers) > 64 {
				errors = append(errors, "observability.audit.ship.headers 最多 64 个")
			}
			for k, v := range ship.Headers {
				if strings.TrimSpace(k) == "" || len(k) > 128 || hasControlOrSpace(k) || len(v) > 4096 || hasControl(v) {
					errors = append(errors, fmt.Sprintf("observability.audit.ship.headers 中的请求头「%s」无效", k))
				}
			}
		}
	}
	hk := cfg.Hooks
	if hk.Enabled {
		checkHook := func(name string, t HooksTarget) {
			if !t.Enabled {
				return
			}
			if u, err := url.Parse(t.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errors = append(errors, fmt.Sprintf("hooks.%s.url 必须是有效的 http(s) URL", name))
			}
			if t.TimeoutMs < 100 || t.TimeoutMs > 30000 {
				errors = append(errors, fmt.Sprintf("hooks.%s.timeoutMs 应在 100-30000 毫秒之间", name))
			}
			if t.FailureMode != "open" && t.FailureMode != "closed" {
				errors = append(errors, fmt.Sprintf("hooks.%s.failureMode 只能是 open 或 closed", name))
			}
			if len(t.Headers) > 64 {
				errors = append(errors, fmt.Sprintf("hooks.%s.headers 最多 64 个", name))
			}
			for k, v := range t.Headers {
				if strings.TrimSpace(k) == "" || len(k) > 128 || hasControlOrSpace(k) || len(v) > 4096 || hasControl(v) {
					errors = append(errors, fmt.Sprintf("hooks.%s.headers 中的请求头「%s」无效", name, k))
				}
			}
		}
		checkHook("preRequest", hk.PreRequest)
		checkHook("postResponse", hk.PostResponse)
	}
	gr := cfg.Guardrails
	if gr.Enabled {
		validTypes := map[string]bool{"email": true, "phone": true, "credit_card": true, "id_card": true}
		for _, t := range gr.PII.Types {
			if !validTypes[t] {
				errors = append(errors, fmt.Sprintf("guardrails.pii.types 包含不支持的类型：%s（可选 email/phone/credit_card/id_card）", t))
			}
		}
		if len([]rune(gr.PII.Replacement)) > 64 || hasControl(gr.PII.Replacement) {
			errors = append(errors, "guardrails.pii.replacement 无效（最长 64 字符且不能含控制字符）")
		}
		if gr.PromptInjection.Action != "block" && gr.PromptInjection.Action != "log" {
			errors = append(errors, "guardrails.promptInjection.action 只能是 block 或 log")
		}
		if gr.MaxPromptChars != 0 && (gr.MaxPromptChars < 256 || gr.MaxPromptChars > 10000000 || gr.MaxPromptChars != math.Trunc(gr.MaxPromptChars)) {
			errors = append(errors, "guardrails.maxPromptChars 应为 0（不限）或 256-10000000 的整数")
		}
		if len(gr.BlockPatterns) > 100 || len(gr.PromptInjection.ExtraPatterns) > 100 {
			errors = append(errors, "guardrails 规则模式最多 100 条")
		}
		for _, p := range append(append([]string{}, gr.BlockPatterns...), gr.PromptInjection.ExtraPatterns...) {
			if len(p) > 512 {
				errors = append(errors, "guardrails 正则表达式过长（最多 512 字符）")
				continue
			}
			if _, err := regexp.Compile(p); err != nil {
				errors = append(errors, fmt.Sprintf("guardrails 正则表达式无效：%v", err))
			}
		}
	}
	en := cfg.Encryption
	if en.Enabled {
		switch en.KeySource {
		case "local", "vault", "vault-transit", "vault_transit", "aws-kms", "awskms", "kms":
		default:
			errors = append(errors, fmt.Sprintf("encryption.keySource 无效：%s（可选 local / vault / vault-transit / aws-kms）", en.KeySource))
		}
		for _, item := range []struct {
			name string
			val  string
		}{{"keyFile", en.KeyFile}, {"vaultAddr", en.VaultAddr}, {"vaultSecretPath", en.VaultSecretPath}, {"vaultKeyField", en.VaultKeyField}, {"vaultTransitKey", en.VaultTransitKey}, {"awsRegion", en.AWSRegion}, {"awsKmsKeyId", en.AWSKMSKeyID}, {"awsKmsEndpoint", en.AWSEndpoint}} {
			if len(item.val) > 512 || hasControl(item.val) {
				errors = append(errors, fmt.Sprintf("encryption.%s 无效（过长或包含控制字符）", item.name))
			}
		}
		if len(en.PreviousKeyFiles) > 32 {
			errors = append(errors, "encryption.previousKeyFiles 最多 32 个")
		}
		for _, pf := range en.PreviousKeyFiles {
			if len(pf) > 512 || hasControl(pf) {
				errors = append(errors, "encryption.previousKeyFiles 中存在无效路径")
			}
		}
		for _, u := range []string{en.VaultAddr, en.AWSEndpoint} {
			if u != "" {
				if parsed, err := url.Parse(u); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
					errors = append(errors, fmt.Sprintf("encryption 地址无效：%s", u))
				}
			}
		}
	}
	errors = append(errors, validateIdentityConfigs(cfg)...)
	errors = append(errors, validateDistributedConfig(cfg)...)
	errors = append(errors, validateSmartRoutingConfig(cfg)...)
	errors = append(errors, validateCacheConfig(cfg)...)
	errors = append(errors, validateSemanticCacheConfig(cfg)...)
	errors = append(errors, validateModerationConfig(cfg)...)
	errors = append(errors, validateBillingConfig(cfg)...)
	errors = append(errors, validateAdvancedV2(cfg)...)
	ss := cfg.SSO
	if ss.Enabled {
		if len(ss.TrustedProxies) == 0 {
			errors = append(errors, "sso.enabled=true 时必须配置 sso.trustedProxies（如 [\"127.0.0.1/32\", \"10.0.0.5\"]），仅信任这些反向代理来源的 SSO 请求头")
		}
		if ss.DefaultRole != "viewer" && ss.DefaultRole != "admin" {
			errors = append(errors, "sso.defaultRole 只能是 viewer 或 admin")
		}
		for _, item := range []struct {
			name string
			val  string
		}{{"headerUser", ss.HeaderUser}, {"headerEmail", ss.HeaderEmail}, {"headerGroups", ss.HeaderGroups}} {
			if item.val == "" || len(item.val) > 128 || hasControlOrSpace(item.val) {
				errors = append(errors, fmt.Sprintf("sso.%s 无效", item.name))
			}
		}
		for _, cidr := range ss.TrustedProxies {
			if _, _, err := net.ParseCIDR(cidr); err != nil {
				if net.ParseIP(cidr) == nil {
					errors = append(errors, fmt.Sprintf("sso.trustedProxies 中存在无效 IP/CIDR：%s", cidr))
				}
			}
		}
	}
	sh := cfg.SecurityHeaders
	if sh.Enabled {
		for _, item := range []struct {
			name string
			val  string
			max  int
		}{
			{"csp", sh.ContentSecurityPolicy, 2048},
			{"frameOptions", sh.FrameOptions, 128},
			{"referrerPolicy", sh.ReferrerPolicy, 128},
			{"permissionsPolicy", sh.PermissionsPolicy, 512},
		} {
			if len(item.val) > item.max || strings.ContainsAny(item.val, "\r\n") {
				errors = append(errors, fmt.Sprintf("securityHeaders.%s 无效（过长或包含换行）", item.name))
			}
		}
	}
	cl := cfg.Cluster
	if cl.Enabled {
		if cl.SyncIntervalMs < 1000 || cl.SyncIntervalMs > 600000 || cl.SyncIntervalMs != math.Trunc(cl.SyncIntervalMs) {
			errors = append(errors, "cluster.syncIntervalMs 应为 1000-600000 的整数")
		}
		for _, p := range cl.Peers {
			u, err := url.Parse(p)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				errors = append(errors, fmt.Sprintf("cluster.peers 中存在无效地址：%s", p))
			}
		}
		if cl.LeaderTtlSec < 5 || cl.LeaderTtlSec > 300 || cl.LeaderTtlSec != math.Trunc(cl.LeaderTtlSec) {
			errors = append(errors, "cluster.leaderTtlSec 应为 5-300 的整数")
		}
	}
	return errors
}
