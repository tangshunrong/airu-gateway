package config

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/prom"
	"github.com/tangshunrong/airu-gateway/internal/secretbox"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

const ConfigVersion = 1

var (
	IDRe          = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	VLLMModes     = []string{"auto", "direct", "prom", "off"}
	VLLMMatchMode = []string{"instance", "model"}
	AuthModes     = []string{"none", "bearer", "basic"}
)

type ConfigError struct {
	Errors []string
}

func (e *ConfigError) Error() string {
	return strings.Join(e.Errors, "；")
}

type Weights struct {
	KvCache     float64 `json:"kvCache"`
	Waiting     float64 `json:"waiting"`
	Running     float64 `json:"running"`
	NpuUtil     float64 `json:"npuUtil"`
	NpuHbm      float64 `json:"npuHbm"`
	NpuTemp     float64 `json:"npuTemp"`
	Inflight    float64 `json:"inflight"`
	Queue       float64 `json:"queue"`
	PrefixCache float64 `json:"prefixCache"`
}

// PrefixCacheConfig controls soft prefix-cache-aware routing (scheduler.prefixCache).
type PrefixCacheConfig struct {
	Enabled     bool    `json:"enabled"`
	TtlMs       float64 `json:"ttlMs"`
	MaxEntries  float64 `json:"maxEntries"`
	PrefixChars float64 `json:"prefixChars"`
	MinChars    float64 `json:"minChars"`
	Weight      float64 `json:"weight"`
}

type FullScale struct {
	Waiting float64 `json:"waiting"`
	Running float64 `json:"running"`
}

type Thresholds struct {
	KvCache float64 `json:"kvCache"`
	Waiting float64 `json:"waiting"`
	NpuUtil float64 `json:"npuUtil"`
	NpuHbm  float64 `json:"npuHbm"`
	NpuTemp float64 `json:"npuTemp"`
}

type SchedulerConfig struct {
	Weights               Weights            `json:"weights"`
	FullScale             FullScale          `json:"fullScale"`
	Thresholds            Thresholds         `json:"thresholds"`
	TempWarn              float64            `json:"tempWarn"`
	InflightTokenCapacity float64            `json:"inflightTokenCapacity"`
	LongContextThreshold  float64            `json:"longContextThreshold"`
	MaxAttempts           float64            `json:"maxAttempts"`
	RetryOnStatuses       []float64          `json:"retryOnStatuses"`
	FailureCooldownMs     float64            `json:"failureCooldownMs"`
	PrefixCache           PrefixCacheConfig  `json:"prefixCache"`
	SmartRouting          SmartRoutingConfig `json:"smartRouting"`
	Hedging               HedgingConfig      `json:"hedging"`
}

// SmartRoutingConfig configures latency/cost-aware scoring and error-rate outlier ejection.
type SmartRoutingConfig struct {
	LatencyWeight      float64 `json:"latencyWeight"`
	CostWeight         float64 `json:"costWeight"`
	SloWeight          float64 `json:"sloWeight"`
	SloAutoWeight      bool    `json:"sloAutoWeight"`
	SloMinSamples      float64 `json:"sloMinSamples"`
	OutlierEnabled     bool    `json:"outlierEnabled"`
	OutlierWindow      float64 `json:"outlierWindow"`
	OutlierErrorRate   float64 `json:"outlierErrorRate"`
	OutlierMinRequests float64 `json:"outlierMinRequests"`
	OutlierCooldownMs  float64 `json:"outlierCooldownMs"`
}

// CanaryConfig configures percentage traffic splitting to a canary subset of a model's upstreams.
type CanaryConfig struct {
	Enabled   bool     `json:"enabled"`
	Percent   float64  `json:"percent"`
	Upstreams []string `json:"upstreams"`
	StickyBy  string   `json:"stickyBy"`
	Header    string   `json:"header,omitempty"`
}

// WeightedRoutingConfig configures strict proportional traffic distribution across a model's upstreams.
// When enabled, every upstream in the model's upstreams must have a positive integer weight and requests
// are selected by smooth weighted round-robin instead of load-score scheduling.
type WeightedRoutingConfig struct {
	Enabled bool               `json:"enabled"`
	Weights map[string]float64 `json:"weights"`
}

// ModelTokenScheduleConfig restricts which gateway API keys (tokens) may call a model at all,
// and which may only call it during off-peak hours. Entries match API key IDs or names.
// Both lists empty means unrestricted (backward compatible).
type ModelTokenScheduleConfig struct {
	AllDayTokens  []string `json:"allDayTokens,omitempty"`
	OffPeakTokens []string `json:"offPeakTokens,omitempty"`
}

type CollectorConfig struct {
	DirectIntervalMs   float64 `json:"directIntervalMs"`
	DirectTimeoutMs    float64 `json:"directTimeoutMs"`
	PromIntervalMs     float64 `json:"promIntervalMs"`
	PromQueryTimeoutMs float64 `json:"promQueryTimeoutMs"`
	StaleAfterMs       float64 `json:"staleAfterMs"`
}

type ProxyConfig struct {
	MaxBodyBytes          float64 `json:"maxBodyBytes"`
	ConnectTimeoutMs      float64 `json:"connectTimeoutMs"`
	UpstreamIdleTimeoutMs float64 `json:"upstreamIdleTimeoutMs"`
	MaxSocketsPerHost     float64 `json:"maxSocketsPerHost"`
}

type LoggingConfig struct {
	RingSize         float64 `json:"ringSize"`
	Stdout           bool    `json:"stdout"`
	FlushIntervalMs  float64 `json:"flushIntervalMs"`
	MaxStreamClients float64 `json:"maxStreamClients"`
	Format           string  `json:"format"`
	Level            string  `json:"level"`
	AccessLog        bool    `json:"accessLog"`
	AccessFile       string  `json:"accessFile,omitempty"`
}

type WatchdogConfig struct {
	IntervalMs         float64 `json:"intervalMs"`
	MaxRssMb           float64 `json:"maxRssMb"`
	EventLoopLagWarnMs float64 `json:"eventLoopLagWarnMs"`
	UnhealthyThreshold float64 `json:"unhealthyThreshold"`
}

type AffinityConfig struct {
	Enabled     bool     `json:"enabled"`
	TtlMs       float64  `json:"ttlMs"`
	MaxEntries  float64  `json:"maxEntries"`
	Headers     []string `json:"headers"`
	BodyFields  []string `json:"bodyFields"`
	ContentHash bool     `json:"contentHash"`
	StreamOnly  bool     `json:"streamOnly"`
}

type DynamicPoolConfig struct {
	Enabled             bool    `json:"enabled"`
	PerMachine          bool    `json:"perMachine"`
	MinConcurrency      float64 `json:"minConcurrency"`
	MaxConcurrency      float64 `json:"maxConcurrency"`
	InitialConcurrency  float64 `json:"initialConcurrency"`
	OverloadConcurrency float64 `json:"overloadConcurrency"`
	DecreaseFactor      float64 `json:"decreaseFactor"`
	RecoveryIntervalMs  float64 `json:"recoveryIntervalMs"`
	RecoveryStep        float64 `json:"recoveryStep"`
	QueueTimeoutMs      float64 `json:"queueTimeoutMs"`
	MaxQueue            float64 `json:"maxQueue"`
	MetricPressure      bool    `json:"metricPressure"`
	PressureStart       float64 `json:"pressureStart"`
}

type RateLimitConfig struct {
	Enabled               bool     `json:"enabled"`
	KeyHeaders            []string `json:"keyHeaders"`
	KeyFallbackToIP       bool     `json:"keyFallbackToIp"`
	WindowMs              float64  `json:"windowMs"`
	RpmPerKey             float64  `json:"rpmPerKey"`
	RpmGlobal             float64  `json:"rpmGlobal"`
	TpmPerKey             float64  `json:"tpmPerKey"`
	TpmGlobal             float64  `json:"tpmGlobal"`
	ConcurrencyPerKey     float64  `json:"concurrencyPerKey"`
	ConcurrencyGlobal     float64  `json:"concurrencyGlobal"`
	MaxPromptTokens       float64  `json:"maxPromptTokens"`
	MaxOutputTokens       float64  `json:"maxOutputTokens"`
	DailyRequestsPerKey   float64  `json:"dailyRequestsPerKey"`
	DailyRequestsGlobal   float64  `json:"dailyRequestsGlobal"`
	DailyTokensPerKey     float64  `json:"dailyTokensPerKey"`
	DailyTokensGlobal     float64  `json:"dailyTokensGlobal"`
	MonthlyRequestsPerKey float64  `json:"monthlyRequestsPerKey"`
	MonthlyRequestsGlobal float64  `json:"monthlyRequestsGlobal"`
	MonthlyTokensPerKey   float64  `json:"monthlyTokensPerKey"`
	MonthlyTokensGlobal   float64  `json:"monthlyTokensGlobal"`
}

type IPBlockConfig struct {
	Enabled bool     `json:"enabled"`
	Rules   []string `json:"rules"`
}

type LowPriorityIpsConfig struct {
	Enabled bool     `json:"enabled"`
	Rules   []string `json:"rules"`
}

type VipConfig struct {
	Enabled         bool     `json:"enabled"`
	Tokens          []string `json:"tokens"`
	BypassRateLimit bool     `json:"bypassRateLimit"`
	BypassTokenCaps bool     `json:"bypassTokenCaps"`
	PoolPriority    bool     `json:"poolPriority"`
	PoolReserve     float64  `json:"poolReserve"`
}

// TeamConfig groups API keys by team/project for cost reporting and optional daily/monthly budgets.
type TeamConfig struct {
	Name             string  `json:"name"`
	Org              string  `json:"org,omitempty"`
	DailyBudgetUsd   float64 `json:"dailyBudgetUsd"`
	MonthlyBudgetUsd float64 `json:"monthlyBudgetUsd"`
}

// OrganizationConfig groups teams for organization-level budgets and tenant administration.
type OrganizationConfig struct {
	Name             string             `json:"name"`
	DailyBudgetUsd   float64            `json:"dailyBudgetUsd"`
	MonthlyBudgetUsd float64            `json:"monthlyBudgetUsd"`
	RateLimit        OrgRateLimitConfig `json:"rateLimit"`
}

// EncryptionConfig configures optional field-level encryption at rest for secrets in config.json / api-keys.json.
// Tokens/credentials for Vault/AWS KMS are read from environment variables, never from config.json.
type EncryptionConfig struct {
	Enabled          bool     `json:"enabled"`
	KeySource        string   `json:"keySource"` // local | vault | vault-transit | aws-kms
	KeyFile          string   `json:"keyFile,omitempty"`
	PreviousKeyFiles []string `json:"previousKeyFiles,omitempty"` // local keys kept for decrypting old ciphertext during key rotation
	VaultAddr        string   `json:"vaultAddr,omitempty"`
	VaultSecretPath  string   `json:"vaultSecretPath,omitempty"`
	VaultKeyField    string   `json:"vaultKeyField,omitempty"`
	VaultTransitKey  string   `json:"vaultTransitKey,omitempty"`
	AWSRegion        string   `json:"awsRegion,omitempty"`
	AWSKMSKeyID      string   `json:"awsKmsKeyId,omitempty"`
	AWSEndpoint      string   `json:"awsKmsEndpoint,omitempty"`
}

type CORSConfig struct {
	Enabled          bool     `json:"enabled"`
	AllowOrigins     []string `json:"allowOrigins"`
	AllowMethods     []string `json:"allowMethods"`
	AllowHeaders     []string `json:"allowHeaders"`
	ExposeHeaders    []string `json:"exposeHeaders"`
	AllowCredentials bool     `json:"allowCredentials"`
	MaxAgeSec        float64  `json:"maxAgeSec"`
}

type CacheConfig struct {
	Enabled                  bool                `json:"enabled"`
	TtlMs                    float64             `json:"ttlMs"`
	MaxEntries               float64             `json:"maxEntries"`
	MaxBodyBytes             float64             `json:"maxBodyBytes"`
	Stream                   bool                `json:"stream"`
	Normalize                bool                `json:"normalize"`
	IgnoreFields             []string            `json:"ignoreFields,omitempty"`
	Persist                  bool                `json:"persist"`
	DiskMaxMb                float64             `json:"diskMaxMb"`
	RedisAddr                string              `json:"redisAddr,omitempty"`
	RedisAddrs               []string            `json:"redisAddrs,omitempty"`
	RedisCluster             bool                `json:"redisCluster,omitempty"`
	RedisSentinelAddrs       []string            `json:"redisSentinelAddrs,omitempty"`
	RedisMasterName          string              `json:"redisMasterName,omitempty"`
	RedisPassword            string              `json:"redisPassword,omitempty"`
	RedisDB                  float64             `json:"redisDb"`
	RedisTLS                 bool                `json:"redisTls,omitempty"`
	RedisTLSCAFile           string              `json:"redisTlsCaFile,omitempty"`
	RedisTLSSkipVerify       bool                `json:"redisTlsSkipVerify,omitempty"`
	RedisTLSServerName       string              `json:"redisTlsServerName,omitempty"`
	RedisKeyPrefix           string              `json:"redisKeyPrefix,omitempty"`
	AllowHeterogeneousModels bool                `json:"allowHeterogeneousModels"`
	Encrypt                  bool                `json:"encrypt,omitempty"`
	Semantic                 SemanticCacheConfig `json:"semantic"`
}

type ReportConfig struct {
	Enabled          bool     `json:"enabled"`
	SampleIntervalMs float64  `json:"sampleIntervalMs"`
	HistoryHours     float64  `json:"historyHours"`
	MaxSessions      float64  `json:"maxSessions"`
	MaxSessionHours  float64  `json:"maxSessionHours"`
	AutoPeakEnabled  bool     `json:"autoPeakEnabled"`
	AutoPeakWindows  []string `json:"autoPeakWindows"`
}

type ListenerConfig struct {
	Port   float64  `json:"port"`
	Host   string   `json:"host"`
	Models []string `json:"models"`
}

type Datasource struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	URL        string            `json:"url"`
	TimeoutMs  float64           `json:"timeoutMs"`
	Auth       string            `json:"auth"`
	Token      string            `json:"token"`
	Username   string            `json:"username"`
	Password   string            `json:"password"`
	Insecure   bool              `json:"insecure"`
	HostHeader string            `json:"hostHeader"`
	Hosts      map[string]string `json:"hosts"`
	ChipLabel  string            `json:"chipLabel"`
	Queries    prom.Queries      `json:"queries"`
}

type Monitor struct {
	NpuEnabled    bool   `json:"npuEnabled"`
	NpuSourceID   string `json:"npuSourceId"`
	NpuTarget     string `json:"npuTarget"`
	NpuChips      string `json:"npuChips"`
	VllmMode      string `json:"vllmMode"`
	VllmMatchMode string `json:"vllmMatchMode"`
	VllmSourceID  string `json:"vllmSourceId"`
	VllmTarget    string `json:"vllmTarget"`
	MetricsURL    string `json:"metricsUrl"`
}

// OAuthConfig configures OAuth2 client_credentials token acquisition for an upstream.
type OAuthConfig struct {
	Enabled       bool              `json:"enabled"`
	TokenURL      string            `json:"tokenUrl"`
	ClientID      string            `json:"clientId"`
	ClientSecret  string            `json:"clientSecret"`
	Scope         string            `json:"scope,omitempty"`
	Audience      string            `json:"audience,omitempty"`
	ExtraParams   map[string]string `json:"extraParams,omitempty"`
	ExpirySkewSec float64           `json:"expirySkewSec"`
}

// AWSSigV4Config configures AWS Signature Version 4 request signing for an upstream.
type AWSSigV4Config struct {
	Enabled      bool   `json:"enabled"`
	Region       string `json:"region"`
	Service      string `json:"service"`
	AccessKey    string `json:"accessKey"`
	SecretKey    string `json:"secretKey"`
	SessionToken string `json:"sessionToken,omitempty"`
}

type Upstream struct {
	ID                    string            `json:"id"`
	Name                  string            `json:"name"`
	BaseURL               string            `json:"baseUrl"`
	APIKey                string            `json:"apiKey"`
	APIKeyHeader          string            `json:"apiKeyHeader"`
	APIKeyPrefix          string            `json:"apiKeyPrefix"`
	Headers               map[string]string `json:"headers"`
	Query                 map[string]string `json:"query,omitempty"`
	HostHeader            string            `json:"hostHeader"`
	SNI                   string            `json:"sni"`
	TLSInsecureSkipVerify bool              `json:"tlsInsecureSkipVerify"`
	TLSMaxVersion         string            `json:"tlsMaxVersion"`
	TLSClientCertFile     string            `json:"tlsClientCertFile,omitempty"`
	TLSClientKeyFile      string            `json:"tlsClientKeyFile,omitempty"`
	TLSCAFile             string            `json:"tlsCaFile,omitempty"`
	OAuth                 *OAuthConfig      `json:"oauth,omitempty"`
	AWSSigV4              *AWSSigV4Config   `json:"awsSigV4,omitempty"`
	Enabled               bool              `json:"enabled"`
	Weight                float64           `json:"weight"`
	MachineCount          float64           `json:"machineCount,omitempty"`
	// Routing intelligence: upstream cost for cost-aware scoring, per-upstream limits/timeouts.
	InputCostPer1M   float64  `json:"inputCostPer1M,omitempty"`
	OutputCostPer1M  float64  `json:"outputCostPer1M,omitempty"`
	Org              string   `json:"org,omitempty"`
	Region           string   `json:"region,omitempty"`
	LatencySloMs     float64  `json:"latencySloMs,omitempty"`
	MaxRPM           float64  `json:"maxRpm,omitempty"`
	MaxTPM           float64  `json:"maxTpm,omitempty"`
	MaxConcurrency   float64  `json:"maxConcurrency,omitempty"`
	RequestTimeoutMs *float64 `json:"requestTimeoutMs,omitempty"`
	IdleTimeoutMs    *float64 `json:"idleTimeoutMs,omitempty"`
	Monitor          Monitor  `json:"monitor"`
}

// RouteRule routes matching requests (by header and/or gateway API key attributes) to a subset of the model's upstreams.
type RouteRule struct {
	Header     string   `json:"header,omitempty"`
	Value      string   `json:"value,omitempty"`
	APIKeyName string   `json:"apiKeyName,omitempty"`
	APIKeyID   string   `json:"apiKeyId,omitempty"`
	Team       string   `json:"team,omitempty"`
	Upstreams  []string `json:"upstreams"`
}

type ModelRoute struct {
	Name          string   `json:"name"`
	Enabled       bool     `json:"enabled"`
	Upstreams     []string `json:"upstreams"`
	UpstreamModel string   `json:"upstreamModel"`
	// UpstreamModels optionally overrides the upstream model name per upstream ID (takes precedence over UpstreamModel).
	UpstreamModels map[string]string `json:"upstreamModels,omitempty"`
	Aliases        []string          `json:"aliases,omitempty"`
	// FallbackModels: model names tried in order when all upstreams of this model fail before a response is written.
	FallbackModels []string `json:"fallbackModels,omitempty"`
	// Request policy: default/override/removed JSON fields applied to the request body before forwarding.
	DefaultParams  map[string]any `json:"defaultParams,omitempty"`
	OverrideParams map[string]any `json:"overrideParams,omitempty"`
	RemoveParams   []string       `json:"removeParams,omitempty"`
	// RouteRules: first matching rule limits candidate upstreams to rule.Upstreams.
	RouteRules []RouteRule `json:"routeRules,omitempty"`
	// 可选：每 1M 输入/输出 Token 单价（USD），用于 API Key 花费统计与预算控制（0=未配置）
	InputPricePer1M  float64 `json:"inputPricePer1M,omitempty"`
	OutputPricePer1M float64 `json:"outputPricePer1M,omitempty"`
	// Itemized pricing (optional): cached input tokens, audio tokens, image units.
	CachedInputPricePer1M *float64 `json:"cachedInputPricePer1M,omitempty"`
	AudioInputPricePer1M  float64  `json:"audioInputPricePer1M,omitempty"`
	AudioOutputPricePer1M float64  `json:"audioOutputPricePer1M,omitempty"`
	ImagePrice            float64  `json:"imagePrice,omitempty"`
	// 可选：按模型的策略（nil=不限制/沿用全局）
	MaxConcurrency   *float64 `json:"maxConcurrency,omitempty"`
	RequestTimeoutMs *float64 `json:"requestTimeoutMs,omitempty"`
	IdleTimeoutMs    *float64 `json:"idleTimeoutMs,omitempty"`
	Note             string   `json:"note"`
	// 可选：该模型在单个实例动态连接池中的排队上限（覆盖 dynamicPool.maxQueue；nil=沿用全局，0=不排队）
	MaxQueue *float64     `json:"maxQueue,omitempty"`
	Canary   CanaryConfig `json:"canary"`
	// CacheTtlMs optionally overrides cache.ttlMs for this model (0 = inherit global TTL).
	CacheTtlMs float64 `json:"cacheTtlMs,omitempty"`
	// CostRouting routes simple/complex prompts to different upstream subsets.
	CostRouting CostRoutingConfig `json:"costRouting"`
	// WeightedRouting strictly distributes requests across upstreams by configured integer weights.
	WeightedRouting WeightedRoutingConfig `json:"weightedRouting"`
	// TokenSchedule optionally restricts which API keys (tokens) may use this model all-day vs off-peak only.
	TokenSchedule ModelTokenScheduleConfig `json:"tokenSchedule"`
	// Org optionally scopes this model route to an organization (tenant isolation).
	Org string `json:"org,omitempty"`
	// Regions orders cross-region failover tiers for this route's upstreams.
	Regions []string `json:"regions,omitempty"`
}

// AuthConfig 可选：config.json 中的默认登录账号密码（仅作为初始默认值；
// 命令行/环境变量优先于它，登录后在页面改过的密码保存在 auth-state.json 中优先级最高）。
// 密码字段仅在 config.json 文件里保存，HTTP 配置接口下发时会脱敏为空字符串。
type AuthConfig struct {
	AdminUser     string            `json:"adminUser"`
	AdminPassword string            `json:"adminPassword"`
	SuperUser     string            `json:"superUser"`
	SuperPassword string            `json:"superPassword"`
	Users         []LocalUserConfig `json:"users,omitempty"`
}

type Config struct {
	Version         int                   `json:"version"`
	Auth            *AuthConfig           `json:"auth,omitempty"`
	Scheduler       SchedulerConfig       `json:"scheduler"`
	Collector       CollectorConfig       `json:"collector"`
	Proxy           ProxyConfig           `json:"proxy"`
	Logging         LoggingConfig         `json:"logging"`
	Watchdog        WatchdogConfig        `json:"watchdog"`
	Affinity        AffinityConfig        `json:"affinity"`
	DynamicPool     DynamicPoolConfig     `json:"dynamicPool"`
	RateLimit       RateLimitConfig       `json:"rateLimit"`
	Report          ReportConfig          `json:"report"`
	IPBlock         IPBlockConfig         `json:"ipBlock"`
	LowPriorityIps  LowPriorityIpsConfig  `json:"lowPriorityIps"`
	VIP             VipConfig             `json:"vip"`
	Observability   ObservabilityConfig   `json:"observability"`
	APIKeys         APIKeysConfig         `json:"apiKeys"`
	TimeSchedule    TimeScheduleConfig    `json:"timeSchedule"`
	Cluster         ClusterConfig         `json:"cluster"`
	CORS            CORSConfig            `json:"cors"`
	Cache           CacheConfig           `json:"cache"`
	Hooks           HooksConfig           `json:"hooks"`
	Guardrails      GuardrailsConfig      `json:"guardrails"`
	Teams           []TeamConfig          `json:"teams"`
	Organizations   []OrganizationConfig  `json:"organizations"`
	SecurityHeaders SecurityHeadersConfig `json:"securityHeaders"`
	SSO             SSOConfig             `json:"sso"`
	OIDC            OIDCConfig            `json:"oidc"`
	LDAP            LDAPConfig            `json:"ldap"`
	JWTAuth         JWTAuthConfig         `json:"jwtAuth"`
	Encryption      EncryptionConfig      `json:"encryption"`
	Distributed     DistributedConfig     `json:"distributed"`
	Billing         BillingConfig         `json:"billing"`
	ModelDiscovery  ModelDiscoveryConfig  `json:"modelDiscovery"`
	MFAPolicy       MFAPolicyConfig       `json:"mfaPolicy"`
	Listeners       []ListenerConfig      `json:"listeners"`
	Datasources     []Datasource          `json:"datasources"`
	Upstreams       []Upstream            `json:"upstreams"`
	Models          []ModelRoute          `json:"models"`
}

func DefaultScheduler() SchedulerConfig {
	return SchedulerConfig{
		Weights: Weights{
			KvCache: 1.0, Waiting: 1.0, Running: 0.4,
			NpuUtil: 0.5, NpuHbm: 0.4, NpuTemp: 0.3, Inflight: 1.0,
			Queue: 0.8, PrefixCache: 0.15,
		},
		FullScale: FullScale{Waiting: 4, Running: 32},
		Thresholds: Thresholds{
			KvCache: 90, Waiting: 2, NpuUtil: 95, NpuHbm: 95, NpuTemp: 90,
		},
		TempWarn:              80,
		InflightTokenCapacity: 131072,
		LongContextThreshold:  16000,
		MaxAttempts:           2,
		RetryOnStatuses:       []float64{502, 503, 504},
		FailureCooldownMs:     3000,
		PrefixCache: PrefixCacheConfig{
			Enabled: false, TtlMs: 600000, MaxEntries: 20000, PrefixChars: 1024, MinChars: 128, Weight: 0.5,
		},
		SmartRouting: SmartRoutingConfig{
			LatencyWeight: 0, CostWeight: 0, SloWeight: 0, SloAutoWeight: false, SloMinSamples: 3, OutlierEnabled: false,
			OutlierWindow: 20, OutlierErrorRate: 50, OutlierMinRequests: 5, OutlierCooldownMs: 30000,
		},
		Hedging: HedgingConfig{Enabled: false, DelayMs: 500, MaxParallel: 2},
	}
}

func DefaultCollector() CollectorConfig {
	return CollectorConfig{
		DirectIntervalMs: 1000, DirectTimeoutMs: 2000,
		PromIntervalMs: 2500, PromQueryTimeoutMs: 3000, StaleAfterMs: 10000,
	}
}

func DefaultProxy() ProxyConfig {
	return ProxyConfig{
		MaxBodyBytes: 16 * 1024 * 1024, ConnectTimeoutMs: 3000,
		UpstreamIdleTimeoutMs: 600000, MaxSocketsPerHost: 500,
	}
}

func DefaultLogging() LoggingConfig {
	return LoggingConfig{
		RingSize: 3000, Stdout: true, FlushIntervalMs: 200, MaxStreamClients: 20,
		Format: "text", Level: "info", AccessLog: true,
	}
}

func DefaultWatchdog() WatchdogConfig {
	return WatchdogConfig{IntervalMs: 2000, MaxRssMb: 2048, EventLoopLagWarnMs: 1500, UnhealthyThreshold: 3}
}

func DefaultAffinity() AffinityConfig {
	return AffinityConfig{
		Enabled: true, TtlMs: 1800000, MaxEntries: 20000,
		Headers:     []string{"x-session-id", "x-conversation-id", "x-chat-id", "x-session-affinity"},
		BodyFields:  []string{"session_id", "conversation_id", "chat_id", "sessionId", "conversationId", "chatId", "thread_id", "threadId", "metadata.session_id", "metadata.conversation_id"},
		ContentHash: true, StreamOnly: false,
	}
}

func DefaultDynamicPool() DynamicPoolConfig {
	return DynamicPoolConfig{
		Enabled: true, PerMachine: true, MinConcurrency: 4, MaxConcurrency: 0, InitialConcurrency: 0,
		OverloadConcurrency: 1, DecreaseFactor: 0.5, RecoveryIntervalMs: 2000, RecoveryStep: 0,
		QueueTimeoutMs: 30000, MaxQueue: 2000, MetricPressure: true, PressureStart: 0.6,
	}
}

func DefaultRateLimit() RateLimitConfig {
	return RateLimitConfig{
		Enabled: true, KeyHeaders: []string{"authorization", "x-api-key", "x-user-id"}, KeyFallbackToIP: true,
		WindowMs: 60000, RpmPerKey: 0, RpmGlobal: 0, TpmPerKey: 0, TpmGlobal: 0,
		ConcurrencyPerKey: 0, ConcurrencyGlobal: 0, MaxPromptTokens: 0, MaxOutputTokens: 0,
		DailyRequestsPerKey: 0, DailyRequestsGlobal: 0, DailyTokensPerKey: 0, DailyTokensGlobal: 0,
		MonthlyRequestsPerKey: 0, MonthlyRequestsGlobal: 0, MonthlyTokensPerKey: 0, MonthlyTokensGlobal: 0,
	}
}

func DefaultIPBlock() IPBlockConfig {
	return IPBlockConfig{Enabled: true, Rules: []string{}}
}

func DefaultLowPriorityIps() LowPriorityIpsConfig {
	return LowPriorityIpsConfig{Enabled: true, Rules: []string{}}
}

func DefaultVip() VipConfig {
	return VipConfig{
		Enabled: true, Tokens: []string{}, BypassRateLimit: true, BypassTokenCaps: true,
		PoolPriority: true, PoolReserve: 2,
	}
}

func DefaultCORS() CORSConfig {
	return CORSConfig{
		Enabled: false, AllowOrigins: []string{"*"},
		AllowMethods: []string{"GET", "POST", "PUT", "DELETE", "HEAD", "OPTIONS"},
		AllowHeaders: []string{"Authorization", "Content-Type", "X-Request-Id", "x-api-key", "api-key", "x-session-id", "x-conversation-id", "x-chat-id", "x-session-affinity"},
		ExposeHeaders: []string{
			"X-Gateway-Upstream-Id", "X-Gateway-Upstream-Name", "X-Gateway-Model", "X-Gateway-Trace-Id", "X-Gateway-Attempt",
			"X-Gateway-Cache", "X-Gateway-Hedge", "X-Request-Id", "Retry-After", "X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset", "X-RateLimit-Scope",
		},
		AllowCredentials: false, MaxAgeSec: 600,
	}
}

func DefaultCache() CacheConfig {
	return CacheConfig{
		Enabled: false, TtlMs: 60000, MaxEntries: 1000, MaxBodyBytes: 1024 * 1024,
		Stream: false, Normalize: true, IgnoreFields: []string{}, Persist: false, DiskMaxMb: 32,
		RedisAddr: "", RedisPassword: "", RedisDB: 0, RedisKeyPrefix: "airu:cache:",
	}
}

func DefaultReport() ReportConfig {
	return ReportConfig{
		Enabled: true, SampleIntervalMs: 5000, HistoryHours: 24, MaxSessions: 20, MaxSessionHours: 12,
		AutoPeakEnabled: false, AutoPeakWindows: []string{},
	}
}

func normalizeStringList(raw any, fallback []string) []string {
	arr, ok := raw.([]any)
	if !ok {
		return append([]string{}, fallback...)
	}
	out := []string{}
	seen := map[string]bool{}
	for _, item := range arr {
		s := trimmed(item)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func normalizeAffinity(raw any) AffinityConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultAffinity()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	contentHash := d.ContentHash
	if v, ok := src["contentHash"].(bool); ok {
		contentHash = v
	}
	streamOnly := d.StreamOnly
	if v, ok := src["streamOnly"].(bool); ok {
		streamOnly = v
	}
	return AffinityConfig{
		Enabled:     enabled,
		TtlMs:       numOr(src["ttlMs"], d.TtlMs),
		MaxEntries:  numOr(src["maxEntries"], d.MaxEntries),
		Headers:     normalizeStringList(src["headers"], d.Headers),
		BodyFields:  normalizeStringList(src["bodyFields"], d.BodyFields),
		ContentHash: contentHash,
		StreamOnly:  streamOnly,
	}
}

func normalizeDynamicPool(raw any) DynamicPoolConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultDynamicPool()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	metricPressure := d.MetricPressure
	if v, ok := src["metricPressure"].(bool); ok {
		metricPressure = v
	}
	perMachine := d.PerMachine
	if v, ok := src["perMachine"].(bool); ok {
		perMachine = v
	}
	return DynamicPoolConfig{
		Enabled:             enabled,
		PerMachine:          perMachine,
		MinConcurrency:      numOr(src["minConcurrency"], d.MinConcurrency),
		MaxConcurrency:      numOr(src["maxConcurrency"], d.MaxConcurrency),
		InitialConcurrency:  numOr(src["initialConcurrency"], d.InitialConcurrency),
		OverloadConcurrency: numOr(src["overloadConcurrency"], d.OverloadConcurrency),
		DecreaseFactor:      numOr(src["decreaseFactor"], d.DecreaseFactor),
		RecoveryIntervalMs:  numOr(src["recoveryIntervalMs"], d.RecoveryIntervalMs),
		RecoveryStep:        numOr(src["recoveryStep"], d.RecoveryStep),
		QueueTimeoutMs:      numOr(src["queueTimeoutMs"], d.QueueTimeoutMs),
		MaxQueue:            numOr(src["maxQueue"], d.MaxQueue),
		MetricPressure:      metricPressure,
		PressureStart:       numOr(src["pressureStart"], d.PressureStart),
	}
}

func normalizeRateLimit(raw any) RateLimitConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultRateLimit()
	boolVal := func(key string, def bool) bool {
		if v, ok := src[key].(bool); ok {
			return v
		}
		return def
	}
	headersRaw := normalizeStringList(src["keyHeaders"], d.KeyHeaders)
	headers := []string{}
	seen := map[string]bool{}
	for _, h := range headersRaw {
		lh := strings.ToLower(h)
		if lh == "" || seen[lh] {
			continue
		}
		seen[lh] = true
		headers = append(headers, lh)
	}
	return RateLimitConfig{
		Enabled:               boolVal("enabled", d.Enabled),
		KeyHeaders:            headers,
		KeyFallbackToIP:       boolVal("keyFallbackToIp", d.KeyFallbackToIP),
		WindowMs:              numOr(src["windowMs"], d.WindowMs),
		RpmPerKey:             numOr(src["rpmPerKey"], d.RpmPerKey),
		RpmGlobal:             numOr(src["rpmGlobal"], d.RpmGlobal),
		TpmPerKey:             numOr(src["tpmPerKey"], d.TpmPerKey),
		TpmGlobal:             numOr(src["tpmGlobal"], d.TpmGlobal),
		ConcurrencyPerKey:     numOr(src["concurrencyPerKey"], d.ConcurrencyPerKey),
		ConcurrencyGlobal:     numOr(src["concurrencyGlobal"], d.ConcurrencyGlobal),
		MaxPromptTokens:       numOr(src["maxPromptTokens"], d.MaxPromptTokens),
		MaxOutputTokens:       numOr(src["maxOutputTokens"], d.MaxOutputTokens),
		DailyRequestsPerKey:   numOr(src["dailyRequestsPerKey"], d.DailyRequestsPerKey),
		DailyRequestsGlobal:   numOr(src["dailyRequestsGlobal"], d.DailyRequestsGlobal),
		DailyTokensPerKey:     numOr(src["dailyTokensPerKey"], d.DailyTokensPerKey),
		DailyTokensGlobal:     numOr(src["dailyTokensGlobal"], d.DailyTokensGlobal),
		MonthlyRequestsPerKey: numOr(src["monthlyRequestsPerKey"], d.MonthlyRequestsPerKey),
		MonthlyRequestsGlobal: numOr(src["monthlyRequestsGlobal"], d.MonthlyRequestsGlobal),
		MonthlyTokensPerKey:   numOr(src["monthlyTokensPerKey"], d.MonthlyTokensPerKey),
		MonthlyTokensGlobal:   numOr(src["monthlyTokensGlobal"], d.MonthlyTokensGlobal),
	}
}

func normalizeIPBlock(raw any) IPBlockConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultIPBlock()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	return IPBlockConfig{Enabled: enabled, Rules: normalizeStringList(src["rules"], d.Rules)}
}

func normalizeLowPriorityIps(raw any) LowPriorityIpsConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultLowPriorityIps()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	return LowPriorityIpsConfig{Enabled: enabled, Rules: normalizeStringList(src["rules"], d.Rules)}
}

func normalizeVip(raw any) VipConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultVip()
	boolVal := func(key string, def bool) bool {
		if v, ok := src[key].(bool); ok {
			return v
		}
		return def
	}
	return VipConfig{
		Enabled:         boolVal("enabled", d.Enabled),
		Tokens:          normalizeStringList(src["tokens"], d.Tokens),
		BypassRateLimit: boolVal("bypassRateLimit", d.BypassRateLimit),
		BypassTokenCaps: boolVal("bypassTokenCaps", d.BypassTokenCaps),
		PoolPriority:    boolVal("poolPriority", d.PoolPriority),
		PoolReserve:     numOr(src["poolReserve"], d.PoolReserve),
	}
}

func normalizeTeams(raw any) []TeamConfig {
	out := []TeamConfig{}
	if raw == nil {
		return out
	}
	arr, ok := raw.([]any)
	if !ok {
		return out
	}
	for _, item := range arr {
		m, ok := isMap(item)
		if !ok {
			continue
		}
		name := trimmed(m["name"])
		if name == "" {
			continue
		}
		out = append(out, TeamConfig{
			Name: name, Org: trimmed(m["org"]), DailyBudgetUsd: numOr(m["dailyBudgetUsd"], 0), MonthlyBudgetUsd: numOr(m["monthlyBudgetUsd"], 0),
		})
	}
	return out
}

func DefaultEncryption() EncryptionConfig {
	return EncryptionConfig{
		Enabled: false, KeySource: "local", VaultSecretPath: "secret/data/airu", VaultKeyField: "masterKey", VaultTransitKey: "airu",
	}
}

func normalizeEncryption(raw any) EncryptionConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultEncryption()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	out := EncryptionConfig{
		Enabled: enabled, KeySource: strings.ToLower(strings.TrimSpace(toStr(src["keySource"]))),
		KeyFile: strings.TrimSpace(toStr(src["keyFile"])), VaultAddr: strings.TrimSpace(toStr(src["vaultAddr"])),
		VaultSecretPath: strings.TrimSpace(toStr(src["vaultSecretPath"])), VaultKeyField: strings.TrimSpace(toStr(src["vaultKeyField"])),
		VaultTransitKey: strings.TrimSpace(toStr(src["vaultTransitKey"])),
		AWSRegion:       strings.TrimSpace(toStr(src["awsRegion"])), AWSKMSKeyID: strings.TrimSpace(toStr(src["awsKmsKeyId"])),
		AWSEndpoint: strings.TrimSpace(toStr(src["awsKmsEndpoint"])),
	}
	if arr, ok := src["previousKeyFiles"].([]any); ok {
		for _, item := range arr {
			p := strings.TrimSpace(toStr(item))
			if p != "" && !contains(out.PreviousKeyFiles, p) {
				out.PreviousKeyFiles = append(out.PreviousKeyFiles, p)
			}
		}
	}
	if out.KeySource == "" {
		out.KeySource = "local"
	}
	if out.VaultSecretPath == "" {
		out.VaultSecretPath = d.VaultSecretPath
	}
	if out.VaultKeyField == "" {
		out.VaultKeyField = d.VaultKeyField
	}
	if out.VaultTransitKey == "" {
		out.VaultTransitKey = d.VaultTransitKey
	}
	return out
}

func normalizeCORS(raw any) CORSConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultCORS()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	allowCreds := d.AllowCredentials
	if v, ok := src["allowCredentials"].(bool); ok {
		allowCreds = v
	}
	methods := make([]string, 0, len(d.AllowMethods))
	if arr, ok := src["allowMethods"].([]any); ok && len(arr) > 0 {
		for _, item := range arr {
			m := strings.ToUpper(strings.TrimSpace(toStr(item)))
			if m != "" && !contains(methods, m) {
				methods = append(methods, m)
			}
		}
	} else {
		methods = append(methods, d.AllowMethods...)
	}
	origins := normalizeStringList(src["allowOrigins"], d.AllowOrigins)
	if len(origins) == 0 {
		origins = append([]string{}, d.AllowOrigins...)
	}
	headers := normalizeStringList(src["allowHeaders"], d.AllowHeaders)
	expose := normalizeStringList(src["exposeHeaders"], d.ExposeHeaders)
	return CORSConfig{
		Enabled: enabled, AllowOrigins: origins, AllowMethods: methods,
		AllowHeaders: headers, ExposeHeaders: expose,
		AllowCredentials: allowCreds, MaxAgeSec: numOr(src["maxAgeSec"], d.MaxAgeSec),
	}
}

func normalizeCache(raw any) CacheConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultCache()
	enabled := d.Enabled
	if v, ok := src["enabled"].(bool); ok {
		enabled = v
	}
	stream := d.Stream
	if v, ok := src["stream"].(bool); ok {
		stream = v
	}
	normalize := d.Normalize
	if v, ok := src["normalize"].(bool); ok {
		normalize = v
	}
	persist := d.Persist
	if v, ok := src["persist"].(bool); ok {
		persist = v
	}
	prefix := strings.TrimSpace(toStr(src["redisKeyPrefix"]))
	if prefix == "" {
		prefix = d.RedisKeyPrefix
	}
	return CacheConfig{
		Enabled: enabled, TtlMs: numOr(src["ttlMs"], d.TtlMs),
		MaxEntries: numOr(src["maxEntries"], d.MaxEntries), MaxBodyBytes: numOr(src["maxBodyBytes"], d.MaxBodyBytes),
		Stream: stream, Normalize: normalize,
		IgnoreFields: normalizeStringList(src["ignoreFields"], d.IgnoreFields),
		Persist:      persist, DiskMaxMb: numOr(src["diskMaxMb"], d.DiskMaxMb),
		RedisAddr: strings.TrimSpace(toStr(src["redisAddr"])), RedisAddrs: normalizeStringSliceRaw(src["redisAddrs"]),
		RedisSentinelAddrs: normalizeStringSliceRaw(src["redisSentinelAddrs"]),
		RedisMasterName:    strings.TrimSpace(toStr(src["redisMasterName"])),
		RedisCluster:       src["redisCluster"] == true, RedisTLS: src["redisTls"] == true,
		RedisTLSCAFile: strings.TrimSpace(toStr(src["redisTlsCaFile"])), RedisTLSSkipVerify: src["redisTlsSkipVerify"] == true,
		RedisTLSServerName: strings.TrimSpace(toStr(src["redisTlsServerName"])),
		RedisPassword:      toStr(src["redisPassword"]),
		RedisDB:            numOr(src["redisDb"], d.RedisDB), RedisKeyPrefix: prefix,
		AllowHeterogeneousModels: src["allowHeterogeneousModels"] == true,
		Encrypt:                  src["encrypt"] == true,
		Semantic:                 normalizeSemanticCache(src["semantic"]),
	}
}

func normalizeReport(raw any) ReportConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultReport()
	boolVal := func(key string, def bool) bool {
		if v, ok := src[key].(bool); ok {
			return v
		}
		return def
	}
	return ReportConfig{
		Enabled:          boolVal("enabled", d.Enabled),
		SampleIntervalMs: numOr(src["sampleIntervalMs"], d.SampleIntervalMs),
		HistoryHours:     numOr(src["historyHours"], d.HistoryHours),
		MaxSessions:      numOr(src["maxSessions"], d.MaxSessions),
		MaxSessionHours:  numOr(src["maxSessionHours"], d.MaxSessionHours),
		AutoPeakEnabled:  boolVal("autoPeakEnabled", d.AutoPeakEnabled),
		AutoPeakWindows:  normalizeStringList(src["autoPeakWindows"], d.AutoPeakWindows),
	}
}

func DefaultConfig() *Config {
	return &Config{
		Version:         ConfigVersion,
		Scheduler:       DefaultScheduler(),
		Collector:       DefaultCollector(),
		Proxy:           DefaultProxy(),
		Logging:         DefaultLogging(),
		Watchdog:        DefaultWatchdog(),
		Affinity:        DefaultAffinity(),
		DynamicPool:     DefaultDynamicPool(),
		RateLimit:       DefaultRateLimit(),
		Report:          DefaultReport(),
		IPBlock:         DefaultIPBlock(),
		LowPriorityIps:  DefaultLowPriorityIps(),
		VIP:             DefaultVip(),
		Observability:   DefaultObservability(),
		APIKeys:         DefaultAPIKeys(),
		Cluster:         DefaultCluster(),
		CORS:            DefaultCORS(),
		Cache:           DefaultCache(),
		Hooks:           DefaultHooks(),
		Guardrails:      DefaultGuardrails(),
		Teams:           []TeamConfig{},
		Organizations:   []OrganizationConfig{},
		SecurityHeaders: DefaultSecurityHeaders(),
		SSO:             DefaultSSO(),
		OIDC:            DefaultOIDC(),
		LDAP:            DefaultLDAP(),
		JWTAuth:         DefaultJWTAuth(),
		Encryption:      DefaultEncryption(),
		Distributed:     DefaultDistributed(),
		Billing:         DefaultBilling(),
		ModelDiscovery:  DefaultModelDiscovery(),
		MFAPolicy:       DefaultMFAPolicy(),
		Listeners:       []ListenerConfig{},
		Datasources:     []Datasource{},
		Upstreams:       []Upstream{},
		Models:          []ModelRoute{},
	}
}

func isMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func toStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(x)
	}
}

func trimmed(v any) string {
	return strings.TrimSpace(toStr(v))
}

func numOr(v any, def float64) float64 {
	if v == nil {
		return def
	}
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return def
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return math.NaN()
		}
		return f
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return math.NaN()
		}
		return f
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case bool:
		if x {
			return 1
		}
		return 0
	default:
		return math.NaN()
	}
}

func pickEnum(v any, allowed []string, fallback string) string {
	s := trimmed(v)
	if s == "" {
		return fallback
	}
	return s
}

func inList(s string, list []string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func normalizeHosts(raw any) (map[string]string, error) {
	out := map[string]string{}
	if raw == nil {
		return out, nil
	}
	m, ok := isMap(raw)
	if !ok {
		return nil, fmt.Errorf("hosts 映射必须是对象，如 {\"域名\":\"IP\"}")
	}
	for k, v := range m {
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		out[key] = strings.TrimSpace(toStr(v))
	}
	return out, nil
}

func normalizeDatasource(raw any, index int, errs *[]string) (Datasource, bool) {
	m, ok := isMap(raw)
	if !ok {
		*errs = append(*errs, fmt.Sprintf("第 %d 个数据源必须是对象", index+1))
		return Datasource{}, false
	}
	label := trimmed(m["name"])
	if label == "" {
		label = fmt.Sprintf("第 %d 个数据源", index+1)
	}
	urlStr, err := util.NormalizeBaseURL(toStr(m["url"]), fmt.Sprintf("数据源「%s」地址", label))
	if err != nil {
		*errs = append(*errs, err.Error())
		return Datasource{}, false
	}
	queries := prom.DefaultQueries
	if qRaw, ok := m["queries"]; ok && qRaw != nil {
		qm, ok := isMap(qRaw)
		if !ok {
			*errs = append(*errs, fmt.Sprintf("数据源「%s」queries 必须是对象", label))
			return Datasource{}, false
		}
		queries = prom.Queries{}
		if v, ok := qm["npuUtil"]; ok && v != nil {
			queries.NpuUtil = toStr(v)
		}
		if v, ok := qm["npuHbm"]; ok && v != nil {
			queries.NpuHbm = toStr(v)
		}
		if v, ok := qm["npuTemp"]; ok && v != nil {
			queries.NpuTemp = toStr(v)
		}
		if v, ok := qm["vllmRunning"]; ok && v != nil {
			queries.VllmRunning = toStr(v)
		}
		if v, ok := qm["vllmWaiting"]; ok && v != nil {
			queries.VllmWaiting = toStr(v)
		}
		if v, ok := qm["vllmKvCache"]; ok && v != nil {
			queries.VllmKvCache = toStr(v)
		}
		if v, ok := qm["vllmPrefixCache"]; ok && v != nil {
			queries.VllmPrefixCache = toStr(v)
		}
	}
	hosts, err := normalizeHosts(m["hosts"])
	if err != nil {
		*errs = append(*errs, err.Error())
		return Datasource{}, false
	}
	chipLabel := "id"
	if rawChip, exists := m["chipLabel"]; exists && rawChip != nil {
		chipLabel = trimmed(rawChip)
	}
	auth := pickEnum(m["auth"], AuthModes, "none")
	return Datasource{
		ID:         trimmed(m["id"]),
		Name:       trimmed(m["name"]),
		URL:        urlStr,
		TimeoutMs:  numOr(m["timeoutMs"], 3000),
		Auth:       auth,
		Token:      toStr(m["token"]),
		Username:   toStr(m["username"]),
		Password:   toStr(m["password"]),
		Insecure:   m["insecure"] == true,
		HostHeader: trimmed(m["hostHeader"]),
		Hosts:      hosts,
		ChipLabel:  chipLabel,
		Queries:    queries,
	}, true
}

func normalizeMonitor(raw any, errs *[]string, prefix string) (Monitor, bool) {
	m, _ := isMap(raw)
	if m == nil {
		m = map[string]any{}
	}
	mode := trimmed(m["vllmMode"])
	if mode == "" {
		mode = "off"
	}
	metricsURL := ""
	if s := trimmed(m["metricsUrl"]); s != "" {
		u, err := util.NormalizeBaseURL(s, "metrics 地址")
		if err != nil {
			*errs = append(*errs, prefix+err.Error())
			return Monitor{}, false
		}
		metricsURL = u
	}
	npuTargets, err := prom.ParseTargetListAny(m["npuTarget"])
	if err != nil {
		*errs = append(*errs, fmt.Sprintf("%sNPU 实例标识（target）无效：%v", prefix, err))
		return Monitor{}, false
	}
	vllmTargets, err := prom.ParseTargetListAny(m["vllmTarget"])
	if err != nil {
		*errs = append(*errs, fmt.Sprintf("%svLLM Prometheus 标识（target）无效：%v", prefix, err))
		return Monitor{}, false
	}
	npuChips := ""
	if arr, ok := m["npuChips"].([]any); ok {
		vals := make([]string, 0, len(arr))
		for _, x := range arr {
			if s := strings.TrimSpace(toStr(x)); s != "" {
				vals = append(vals, s)
			}
		}
		npuChips = strings.Join(vals, ",")
	} else {
		npuChips = trimmed(m["npuChips"])
	}
	matchMode := trimmed(m["vllmMatchMode"])
	if matchMode == "" {
		matchMode = "instance"
	}
	return Monitor{
		NpuEnabled:    m["npuEnabled"] == true,
		NpuSourceID:   trimmed(m["npuSourceId"]),
		NpuTarget:     strings.Join(npuTargets, ","),
		NpuChips:      npuChips,
		VllmMode:      mode,
		VllmMatchMode: matchMode,
		VllmSourceID:  trimmed(m["vllmSourceId"]),
		VllmTarget:    strings.Join(vllmTargets, ","),
		MetricsURL:    metricsURL,
	}, true
}

var (
	upstreamHeaderNameRe = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,128}$")
	upstreamHostLikeRe   = regexp.MustCompile(`^[A-Za-z0-9._:\[\]-]{1,255}$`)
)

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 32 || r == 127 {
			return true
		}
	}
	return false
}

func normalizeUpstreamHeaders(raw any, label string, errs *[]string) map[string]string {
	out := map[string]string{}
	if raw == nil {
		return out
	}
	m, ok := isMap(raw)
	if !ok {
		*errs = append(*errs, fmt.Sprintf("服务实例「%s」自定义请求头 headers 必须是对象（键值对）", label))
		return out
	}
	if len(m) > 64 {
		*errs = append(*errs, fmt.Sprintf("服务实例「%s」自定义请求头最多 64 个", label))
	}
	for k, v := range m {
		name := strings.TrimSpace(k)
		if !upstreamHeaderNameRe.MatchString(name) {
			r := []rune(name)
			if len(r) > 48 {
				r = r[:48]
			}
			*errs = append(*errs, fmt.Sprintf("服务实例「%s」自定义请求头名称无效：%s", label, string(r)))
			continue
		}
		val := toStr(v)
		if len(val) > 4096 || hasControlChars(val) {
			*errs = append(*errs, fmt.Sprintf("服务实例「%s」自定义请求头「%s」的值无效（超过 4096 字符或包含控制字符）", label, name))
			continue
		}
		out[name] = val
	}
	return out
}

func normalizeUpstreamHostLike(raw any, label, fieldLabel string, errs *[]string) string {
	s := trimmed(raw)
	if s == "" {
		return ""
	}
	if !upstreamHostLikeRe.MatchString(s) {
		r := []rune(s)
		if len(r) > 64 {
			r = r[:64]
		}
		*errs = append(*errs, fmt.Sprintf("服务实例「%s」%s无效：%s", label, fieldLabel, string(r)))
		return ""
	}
	return s
}

func normalizeTLSMaxVersion(raw any, label string, errs *[]string) string {
	s := trimmed(raw)
	if s == "" {
		return ""
	}
	norm := strings.ToUpper(s)
	norm = strings.TrimPrefix(norm, "TLSV")
	norm = strings.TrimPrefix(norm, "TLS")
	if norm != "1.2" && norm != "1.3" {
		*errs = append(*errs, fmt.Sprintf("服务实例「%s」tlsMaxVersion 无效（可选 1.2 或 1.3，留空使用默认）", label))
		return ""
	}
	return norm
}

func normalizeUpstream(raw any, index int, errs *[]string) (Upstream, bool) {
	m, ok := isMap(raw)
	if !ok {
		*errs = append(*errs, fmt.Sprintf("第 %d 个服务实例必须是对象", index+1))
		return Upstream{}, false
	}
	label := trimmed(m["name"])
	if label == "" {
		label = fmt.Sprintf("第 %d 个服务实例", index+1)
	}
	baseURL, err := util.NormalizeBaseURL(toStr(m["baseUrl"]), fmt.Sprintf("服务实例「%s」URL", label))
	if err != nil {
		*errs = append(*errs, err.Error())
		return Upstream{}, false
	}
	monitor, ok := normalizeMonitor(m["monitor"], errs, fmt.Sprintf("服务实例「%s」：", label))
	if !ok {
		return Upstream{}, false
	}
	enabled := true
	if v, ok := m["enabled"]; ok && v == false {
		enabled = false
	}
	weight := numOr(m["weight"], 1)
	optNum := func(key string) *float64 {
		v, exists := m[key]
		if !exists || v == nil {
			return nil
		}
		if sv, isStr := v.(string); isStr && strings.TrimSpace(sv) == "" {
			return nil
		}
		n := numOr(v, math.NaN())
		return &n
	}
	insecureSkipVerify := false
	if v, ok := m["tlsInsecureSkipVerify"].(bool); ok && v {
		insecureSkipVerify = true
	}
	return Upstream{
		ID:                    trimmed(m["id"]),
		Name:                  trimmed(m["name"]),
		BaseURL:               baseURL,
		APIKey:                toStr(m["apiKey"]),
		APIKeyHeader:          normalizeAPIKeyHeader(m["apiKeyHeader"], label, errs),
		APIKeyPrefix:          normalizeAPIKeyPrefix(m["apiKeyPrefix"], label, errs),
		Headers:               normalizeUpstreamHeaders(m["headers"], label, errs),
		Query:                 normalizeUpstreamQuery(m["query"], label, errs),
		HostHeader:            normalizeUpstreamHostLike(m["hostHeader"], label, "上游 Host/VHost 头", errs),
		SNI:                   normalizeUpstreamHostLike(m["sni"], label, "TLS SNI", errs),
		TLSInsecureSkipVerify: insecureSkipVerify,
		TLSMaxVersion:         normalizeTLSMaxVersion(m["tlsMaxVersion"], label, errs),
		TLSClientCertFile:     normalizeUpstreamTLSFile(m["tlsClientCertFile"], label, "tlsClientCertFile", errs),
		TLSClientKeyFile:      normalizeUpstreamTLSFile(m["tlsClientKeyFile"], label, "tlsClientKeyFile", errs),
		TLSCAFile:             normalizeUpstreamTLSFile(m["tlsCaFile"], label, "tlsCaFile", errs),
		OAuth:                 normalizeOAuthConfig(m["oauth"], label, errs),
		AWSSigV4:              normalizeAWSSigV4Config(m["awsSigV4"], label, errs),
		Enabled:               enabled,
		Weight:                weight,
		MachineCount:          numOr(m["machineCount"], 0),
		InputCostPer1M:        numOr(m["inputCostPer1M"], 0),
		OutputCostPer1M:       numOr(m["outputCostPer1M"], 0),
		MaxRPM:                numOr(m["maxRpm"], 0),
		MaxTPM:                numOr(m["maxTpm"], 0),
		MaxConcurrency:        numOr(m["maxConcurrency"], 0),
		RequestTimeoutMs:      optNum("requestTimeoutMs"),
		IdleTimeoutMs:         optNum("idleTimeoutMs"),
		Org:                   trimmed(m["org"]),
		Region:                trimmed(m["region"]),
		LatencySloMs:          numOr(m["latencySloMs"], 0),
		Monitor:               monitor,
	}, true
}

func normalizeListeners(raw any) ([]ListenerConfig, error) {
	if raw == nil {
		return []ListenerConfig{}, nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("listeners 必须是数组（每项形如 {\"port\":8081,\"host\":\"\",\"models\":[\"chat-model\"]}）")
	}
	if len(arr) > 64 {
		return nil, fmt.Errorf("监听端口最多配置 64 个")
	}
	out := make([]ListenerConfig, 0, len(arr))
	for i, item := range arr {
		label := fmt.Sprintf("第 %d 个监听端口", i+1)
		m, ok := isMap(item)
		if !ok {
			return nil, fmt.Errorf("%s必须是对象，如 {\"port\":8081,\"host\":\"\",\"models\":[\"chat-model\"]}", label)
		}
		port := numOr(m["port"], math.NaN())
		if math.IsNaN(port) || port != math.Trunc(port) || port < 0 || port > 65535 {
			rawPort := "(空)"
			if v, ok := m["port"]; ok && v != nil {
				rawPort = toStr(v)
			}
			return nil, fmt.Errorf("%s的端口无效：%s（应为 0-65535 的整数）", label, rawPort)
		}
		host := trimmed(m["host"])
		if len([]rune(host)) > 255 || hasControlOrSpace(host) {
			return nil, fmt.Errorf("%s的监听地址无效：%s", label, host)
		}
		models := []string{}
		if rawModels, ok := m["models"]; ok && rawModels != nil {
			ma, ok := rawModels.([]any)
			if !ok {
				return nil, fmt.Errorf("%s的 models 必须是模型名称数组（留空 = 开放全部模型）", label)
			}
			for _, name := range ma {
				s := trimmed(name)
				if s == "" || contains(models, s) {
					continue
				}
				models = append(models, s)
			}
		}
		out = append(out, ListenerConfig{Port: port, Host: host, Models: models})
	}
	return out, nil
}

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func normalizeModelParamMap(raw any, label string, errs *[]string) map[string]any {
	if raw == nil {
		return nil
	}
	m, ok := isMap(raw)
	if !ok {
		*errs = append(*errs, fmt.Sprintf("模型路由「%s」的参数覆盖必须是 JSON 对象", label))
		return nil
	}
	if len(m) > 64 {
		*errs = append(*errs, fmt.Sprintf("模型路由「%s」的参数覆盖最多 64 个字段", label))
	}
	out := map[string]any{}
	for k, v := range m {
		key := strings.TrimSpace(k)
		if key == "" || len(key) > 128 || hasControl(key) {
			*errs = append(*errs, fmt.Sprintf("模型路由「%s」的参数名无效", label))
			continue
		}
		if key == "model" || key == "stream" {
			*errs = append(*errs, fmt.Sprintf("模型路由「%s」的参数覆盖不能包含保留字段 %s", label, key))
			continue
		}
		if _, err := json.Marshal(v); err != nil {
			*errs = append(*errs, fmt.Sprintf("模型路由「%s」的参数 %s 不是有效 JSON 值", label, key))
			continue
		}
		out[key] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeRouteRules(raw any, label string, errs *[]string) []RouteRule {
	if raw == nil {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok {
		*errs = append(*errs, fmt.Sprintf("模型路由「%s」的 routeRules 必须是数组", label))
		return nil
	}
	if len(arr) > 50 {
		*errs = append(*errs, fmt.Sprintf("模型路由「%s」的 routeRules 最多 50 条", label))
	}
	out := make([]RouteRule, 0, len(arr))
	for i, item := range arr {
		m, ok := isMap(item)
		if !ok {
			*errs = append(*errs, fmt.Sprintf("模型路由「%s」routeRules[%d] 必须是对象", label, i))
			continue
		}
		rule := RouteRule{
			Header: trimmed(m["header"]), Value: trimmed(m["value"]),
			APIKeyName: trimmed(m["apiKeyName"]), APIKeyID: trimmed(m["apiKeyId"]), Team: trimmed(m["team"]),
		}
		if rule.Header == "" && rule.APIKeyName == "" && rule.APIKeyID == "" && rule.Team == "" {
			*errs = append(*errs, fmt.Sprintf("模型路由「%s」routeRules[%d] 至少需要 header/apiKeyName/apiKeyId/team 之一作为匹配条件", label, i))
			continue
		}
		if rule.Header != "" && (len(rule.Header) > 128 || hasControlOrSpace(rule.Header)) {
			*errs = append(*errs, fmt.Sprintf("模型路由「%s」routeRules[%d] header 无效", label, i))
			continue
		}
		if len(rule.Value) > 512 || hasControl(rule.Value) || len(rule.APIKeyName) > 100 || len(rule.APIKeyID) > 64 || len(rule.Team) > 100 {
			*errs = append(*errs, fmt.Sprintf("模型路由「%s」routeRules[%d] 匹配值无效", label, i))
			continue
		}
		if rawUps, ok := m["upstreams"].([]any); ok {
			seen := map[string]bool{}
			for _, u := range rawUps {
				id := trimmed(u)
				if id != "" && !seen[id] {
					seen[id] = true
					rule.Upstreams = append(rule.Upstreams, id)
				}
			}
		}
		if len(rule.Upstreams) == 0 {
			*errs = append(*errs, fmt.Sprintf("模型路由「%s」routeRules[%d] 必须指定至少一个 upstreams", label, i))
			continue
		}
		out = append(out, rule)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeWeightedRouting(raw any, label string, errs *[]string) WeightedRoutingConfig {
	out := WeightedRoutingConfig{Weights: map[string]float64{}}
	if raw == nil {
		return out
	}
	m, ok := isMap(raw)
	if !ok {
		*errs = append(*errs, fmt.Sprintf("模型「%s」weightedRouting 必须是对象", label))
		return out
	}
	if v, ok := m["enabled"].(bool); ok {
		out.Enabled = v
	}
	rawW, exists := m["weights"]
	if !exists || rawW == nil {
		return out
	}
	wm, ok := isMap(rawW)
	if !ok {
		*errs = append(*errs, fmt.Sprintf("模型「%s」weightedRouting.weights 必须是对象（实例 ID → 权重）", label))
		return out
	}
	for k, v := range wm {
		id := strings.TrimSpace(k)
		if id == "" {
			continue
		}
		out.Weights[id] = numOr(v, math.NaN())
	}
	return out
}

func normalizeTokenSchedule(raw any, label string, errs *[]string) ModelTokenScheduleConfig {
	out := ModelTokenScheduleConfig{}
	if raw == nil {
		return out
	}
	m, ok := isMap(raw)
	if !ok {
		*errs = append(*errs, fmt.Sprintf("模型「%s」tokenSchedule 必须是对象", label))
		return out
	}
	readList := func(key string) []string {
		rawV, exists := m[key]
		if !exists || rawV == nil {
			return nil
		}
		arr, ok := rawV.([]any)
		if !ok {
			*errs = append(*errs, fmt.Sprintf("模型「%s」tokenSchedule.%s 必须是字符串数组（API Key ID 或名称）", label, key))
			return nil
		}
		if len(arr) > 1000 {
			*errs = append(*errs, fmt.Sprintf("模型「%s」tokenSchedule.%s 最多支持 1000 项", label, key))
		}
		outList := make([]string, 0, len(arr))
		seen := map[string]bool{}
		for _, item := range arr {
			tok, ok := item.(string)
			if !ok {
				*errs = append(*errs, fmt.Sprintf("模型「%s」tokenSchedule.%s 必须是字符串数组（API Key ID 或名称）", label, key))
				continue
			}
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			if len([]rune(tok)) > 128 || hasControl(tok) {
				*errs = append(*errs, fmt.Sprintf("模型「%s」tokenSchedule.%s 中的 Token 无效（最长 128 字符且不能包含控制字符）", label, key))
				continue
			}
			if seen[tok] {
				continue
			}
			seen[tok] = true
			outList = append(outList, tok)
		}
		return outList
	}
	out.AllDayTokens = readList("allDayTokens")
	out.OffPeakTokens = readList("offPeakTokens")
	for _, tok := range out.AllDayTokens {
		if contains(out.OffPeakTokens, tok) {
			*errs = append(*errs, fmt.Sprintf("模型「%s」tokenSchedule 中 Token「%s」不能同时出现在全时段与闲时列表中", label, tok))
		}
	}
	return out
}

func normalizeModel(raw any, index int, errs *[]string) (ModelRoute, bool) {
	m, ok := isMap(raw)
	if !ok {
		*errs = append(*errs, fmt.Sprintf("第 %d 个模型路由必须是对象", index+1))
		return ModelRoute{}, false
	}
	upstreams := []string{}
	if rawUps, ok := m["upstreams"]; ok && rawUps != nil {
		arr, ok := rawUps.([]any)
		if !ok {
			*errs = append(*errs, fmt.Sprintf("第 %d 个模型路由的 upstreams 必须是数组", index+1))
			return ModelRoute{}, false
		}
		for _, id := range arr {
			s := trimmed(id)
			if s != "" && !contains(upstreams, s) {
				upstreams = append(upstreams, s)
			}
		}
	}
	enabled := true
	if v, ok := m["enabled"]; ok && v == false {
		enabled = false
	}
	note := trimmed(m["note"])
	note = util.TrimToRunes(note, 500)
	optNum := func(key string) *float64 {
		v, exists := m[key]
		if !exists || v == nil {
			return nil
		}
		if sv, isStr := v.(string); isStr && strings.TrimSpace(sv) == "" {
			return nil
		}
		n := numOr(v, math.NaN())
		return &n
	}
	maxQueue := optNum("maxQueue")
	maxConcurrency := optNum("maxConcurrency")
	requestTimeoutMs := optNum("requestTimeoutMs")
	idleTimeoutMs := optNum("idleTimeoutMs")
	aliases := []string{}
	name := trimmed(m["name"])
	if rawAliases, ok := m["aliases"]; ok && rawAliases != nil {
		if arr, ok := rawAliases.([]any); ok {
			for _, item := range arr {
				a := trimmed(item)
				if a != "" && a != name && !contains(aliases, a) {
					aliases = append(aliases, a)
				}
			}
		} else {
			*errs = append(*errs, fmt.Sprintf("第 %d 个模型路由的 aliases 必须是字符串数组", index+1))
		}
	}
	fallbackModels := []string{}
	if rawFB, ok := m["fallbackModels"]; ok && rawFB != nil {
		if arr, ok := rawFB.([]any); ok {
			for _, item := range arr {
				fb := trimmed(item)
				if fb != "" && fb != name && !contains(fallbackModels, fb) {
					fallbackModels = append(fallbackModels, fb)
				}
			}
		} else {
			*errs = append(*errs, fmt.Sprintf("第 %d 个模型路由的 fallbackModels 必须是字符串数组", index+1))
		}
	}
	removeParams := []string{}
	if rawRem, ok := m["removeParams"]; ok && rawRem != nil {
		if arr, ok := rawRem.([]any); ok {
			for _, item := range arr {
				k := trimmed(item)
				if k == "" || contains(removeParams, k) {
					continue
				}
				if k == "model" || k == "stream" {
					*errs = append(*errs, fmt.Sprintf("第 %d 个模型路由的 removeParams 不能包含保留字段 %s", index+1, k))
					continue
				}
				if len(k) > 128 || hasControl(k) {
					*errs = append(*errs, fmt.Sprintf("第 %d 个模型路由的 removeParams 中存在无效字段名", index+1))
					continue
				}
				removeParams = append(removeParams, k)
			}
		} else {
			*errs = append(*errs, fmt.Sprintf("第 %d 个模型路由的 removeParams 必须是字符串数组", index+1))
		}
	}
	weightedLabel := name
	if weightedLabel == "" {
		weightedLabel = fmt.Sprintf("第 %d 个模型路由", index+1)
	}
	weightedRouting := normalizeWeightedRouting(m["weightedRouting"], weightedLabel, errs)
	tokenSchedule := normalizeTokenSchedule(m["tokenSchedule"], weightedLabel, errs)
	canary := CanaryConfig{}
	if cm, ok := isMap(m["canary"]); ok {
		if v, ok := cm["enabled"].(bool); ok {
			canary.Enabled = v
		}
		canary.Percent = numOr(cm["percent"], 0)
		canary.StickyBy = strings.ToLower(strings.TrimSpace(toStr(cm["stickyBy"])))
		canary.Header = trimmed(cm["header"])
		if canary.StickyBy == "" {
			canary.StickyBy = "user"
		}
		if arr, ok := cm["upstreams"].([]any); ok {
			for _, item := range arr {
				id := trimmed(item)
				if id != "" && !contains(canary.Upstreams, id) {
					canary.Upstreams = append(canary.Upstreams, id)
				}
			}
		}
	}
	upstreamModels := map[string]string{}
	if rawUM, ok := m["upstreamModels"]; ok && rawUM != nil {
		mm, ok := isMap(rawUM)
		if !ok {
			*errs = append(*errs, fmt.Sprintf("第 %d 个模型路由的 upstreamModels 必须是对象（实例 ID → 上游模型名）", index+1))
		} else {
			for k, v := range mm {
				id := strings.TrimSpace(k)
				val := trimmed(v)
				if id == "" || val == "" {
					continue
				}
				if !contains(upstreams, id) {
					*errs = append(*errs, fmt.Sprintf("模型路由「%s」upstreamModels 引用的实例 %s 不在该模型的 upstreams 中", name, id))
					continue
				}
				if len([]rune(val)) > 256 || hasControl(val) {
					*errs = append(*errs, fmt.Sprintf("模型路由「%s」upstreamModels[%s] 缺少有效模型名或包含控制字符", name, id))
					continue
				}
				upstreamModels[id] = val
			}
		}
	}
	return ModelRoute{
		Name:                  name,
		Enabled:               enabled,
		Upstreams:             upstreams,
		UpstreamModel:         trimmed(m["upstreamModel"]),
		UpstreamModels:        upstreamModels,
		Aliases:               aliases,
		FallbackModels:        fallbackModels,
		DefaultParams:         normalizeModelParamMap(m["defaultParams"], name, errs),
		OverrideParams:        normalizeModelParamMap(m["overrideParams"], name, errs),
		RemoveParams:          removeParams,
		RouteRules:            normalizeRouteRules(m["routeRules"], name, errs),
		InputPricePer1M:       numOr(m["inputPricePer1M"], 0),
		OutputPricePer1M:      numOr(m["outputPricePer1M"], 0),
		CachedInputPricePer1M: optNum("cachedInputPricePer1M"),
		AudioInputPricePer1M:  numOr(m["audioInputPricePer1M"], 0),
		AudioOutputPricePer1M: numOr(m["audioOutputPricePer1M"], 0),
		ImagePrice:            numOr(m["imagePrice"], 0),
		MaxConcurrency:        maxConcurrency,
		RequestTimeoutMs:      requestTimeoutMs,
		IdleTimeoutMs:         idleTimeoutMs,
		Note:                  note,
		MaxQueue:              maxQueue,
		Canary:                canary,
		WeightedRouting:       weightedRouting,
		TokenSchedule:         tokenSchedule,
		CacheTtlMs:            numOr(m["cacheTtlMs"], 0),
		CostRouting:           normalizeCostRouting(m["costRouting"]),
		Org:                   trimmed(m["org"]),
		Regions:               normalizeStringSliceRaw(m["regions"]),
	}, true
}

func mergeRaw(src map[string]any, key string) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	m, _ := isMap(src[key])
	if m == nil {
		return map[string]any{}
	}
	return m
}

func normalizeScheduler(raw any) SchedulerConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultScheduler()
	w := mergeRaw(src, "weights")
	weights := Weights{
		KvCache:     numOr(w["kvCache"], d.Weights.KvCache),
		Waiting:     numOr(w["waiting"], d.Weights.Waiting),
		Running:     numOr(w["running"], d.Weights.Running),
		NpuUtil:     numOr(w["npuUtil"], d.Weights.NpuUtil),
		NpuHbm:      numOr(w["npuHbm"], d.Weights.NpuHbm),
		NpuTemp:     numOr(w["npuTemp"], d.Weights.NpuTemp),
		Inflight:    numOr(w["inflight"], d.Weights.Inflight),
		Queue:       numOr(w["queue"], d.Weights.Queue),
		PrefixCache: numOr(w["prefixCache"], d.Weights.PrefixCache),
	}
	fs := mergeRaw(src, "fullScale")
	fullScale := FullScale{
		Waiting: numOr(fs["waiting"], d.FullScale.Waiting),
		Running: numOr(fs["running"], d.FullScale.Running),
	}
	th := mergeRaw(src, "thresholds")
	thresholds := Thresholds{
		KvCache: numOr(th["kvCache"], d.Thresholds.KvCache),
		Waiting: numOr(th["waiting"], d.Thresholds.Waiting),
		NpuUtil: numOr(th["npuUtil"], d.Thresholds.NpuUtil),
		NpuHbm:  numOr(th["npuHbm"], d.Thresholds.NpuHbm),
		NpuTemp: numOr(th["npuTemp"], d.Thresholds.NpuTemp),
	}
	retry := d.RetryOnStatuses
	if rawRetry, ok := src["retryOnStatuses"]; ok {
		if arr, ok := rawRetry.([]any); ok {
			tmp := make([]float64, 0, len(arr))
			seen := map[float64]bool{}
			for _, x := range arr {
				n := numOr(x, math.NaN())
				if math.IsNaN(n) || math.IsInf(n, 0) || seen[n] {
					continue
				}
				seen[n] = true
				tmp = append(tmp, n)
			}
			sort.Float64s(tmp)
			retry = tmp
		} else {
			retry = d.RetryOnStatuses
		}
	}
	pc := mergeRaw(src, "prefixCache")
	prefixCache := PrefixCacheConfig{
		Enabled:     d.PrefixCache.Enabled,
		TtlMs:       numOr(pc["ttlMs"], d.PrefixCache.TtlMs),
		MaxEntries:  numOr(pc["maxEntries"], d.PrefixCache.MaxEntries),
		PrefixChars: numOr(pc["prefixChars"], d.PrefixCache.PrefixChars),
		MinChars:    numOr(pc["minChars"], d.PrefixCache.MinChars),
		Weight:      numOr(pc["weight"], d.PrefixCache.Weight),
	}
	if v, ok := pc["enabled"].(bool); ok {
		prefixCache.Enabled = v
	}
	sr := mergeRaw(src, "smartRouting")
	smart := SmartRoutingConfig{
		LatencyWeight:      numOr(sr["latencyWeight"], d.SmartRouting.LatencyWeight),
		CostWeight:         numOr(sr["costWeight"], d.SmartRouting.CostWeight),
		SloWeight:          numOr(sr["sloWeight"], d.SmartRouting.SloWeight),
		SloAutoWeight:      d.SmartRouting.SloAutoWeight,
		SloMinSamples:      numOr(sr["sloMinSamples"], d.SmartRouting.SloMinSamples),
		OutlierEnabled:     d.SmartRouting.OutlierEnabled,
		OutlierWindow:      numOr(sr["outlierWindow"], d.SmartRouting.OutlierWindow),
		OutlierErrorRate:   numOr(sr["outlierErrorRate"], d.SmartRouting.OutlierErrorRate),
		OutlierMinRequests: numOr(sr["outlierMinRequests"], d.SmartRouting.OutlierMinRequests),
		OutlierCooldownMs:  numOr(sr["outlierCooldownMs"], d.SmartRouting.OutlierCooldownMs),
	}
	if v, ok := sr["outlierEnabled"].(bool); ok {
		smart.OutlierEnabled = v
	}
	if v, ok := sr["sloAutoWeight"].(bool); ok {
		smart.SloAutoWeight = v
	}
	return SchedulerConfig{
		Weights:               weights,
		FullScale:             fullScale,
		Thresholds:            thresholds,
		TempWarn:              numOr(src["tempWarn"], d.TempWarn),
		InflightTokenCapacity: numOr(src["inflightTokenCapacity"], d.InflightTokenCapacity),
		LongContextThreshold:  numOr(src["longContextThreshold"], d.LongContextThreshold),
		MaxAttempts:           numOr(src["maxAttempts"], d.MaxAttempts),
		RetryOnStatuses:       retry,
		FailureCooldownMs:     numOr(src["failureCooldownMs"], d.FailureCooldownMs),
		PrefixCache:           prefixCache,
		SmartRouting:          smart,
		Hedging:               normalizeHedging(src["hedging"]),
	}
}

func normalizeCollector(raw any) CollectorConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultCollector()
	return CollectorConfig{
		DirectIntervalMs:   numOr(src["directIntervalMs"], d.DirectIntervalMs),
		DirectTimeoutMs:    numOr(src["directTimeoutMs"], d.DirectTimeoutMs),
		PromIntervalMs:     numOr(src["promIntervalMs"], d.PromIntervalMs),
		PromQueryTimeoutMs: numOr(src["promQueryTimeoutMs"], d.PromQueryTimeoutMs),
		StaleAfterMs:       numOr(src["staleAfterMs"], d.StaleAfterMs),
	}
}

func normalizeProxy(raw any) ProxyConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultProxy()
	return ProxyConfig{
		MaxBodyBytes:          numOr(src["maxBodyBytes"], d.MaxBodyBytes),
		ConnectTimeoutMs:      numOr(src["connectTimeoutMs"], d.ConnectTimeoutMs),
		UpstreamIdleTimeoutMs: numOr(src["upstreamIdleTimeoutMs"], d.UpstreamIdleTimeoutMs),
		MaxSocketsPerHost:     numOr(src["maxSocketsPerHost"], d.MaxSocketsPerHost),
	}
}

func normalizeLogging(raw any) LoggingConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultLogging()
	stdout := d.Stdout
	if v, ok := src["stdout"]; ok {
		if b, ok := v.(bool); ok {
			stdout = b
		}
	}
	format := strings.ToLower(strings.TrimSpace(toStr(src["format"])))
	if format == "" {
		format = d.Format
	}
	level := strings.ToLower(strings.TrimSpace(toStr(src["level"])))
	if level == "" {
		level = d.Level
	}
	accessLog := d.AccessLog
	if v, ok := src["accessLog"].(bool); ok {
		accessLog = v
	}
	return LoggingConfig{
		RingSize:         numOr(src["ringSize"], d.RingSize),
		Stdout:           stdout,
		FlushIntervalMs:  numOr(src["flushIntervalMs"], d.FlushIntervalMs),
		MaxStreamClients: numOr(src["maxStreamClients"], d.MaxStreamClients),
		Format:           format,
		Level:            level,
		AccessLog:        accessLog,
		AccessFile:       strings.TrimSpace(toStr(src["accessFile"])),
	}
}

func normalizeUpstreamQuery(raw any, label string, errs *[]string) map[string]string {
	out := map[string]string{}
	m, ok := isMap(raw)
	if !ok {
		if raw != nil {
			*errs = append(*errs, fmt.Sprintf("服务实例「%s」query 必须是对象（键值对，如 {\"api-version\":\"2024-10-21\"}）", label))
		}
		return out
	}
	if len(m) > 32 {
		*errs = append(*errs, fmt.Sprintf("服务实例「%s」query 参数最多 32 个", label))
	}
	for k, v := range m {
		key := strings.TrimSpace(k)
		if key == "" || len(key) > 128 || hasControlOrSpace(key) {
			*errs = append(*errs, fmt.Sprintf("服务实例「%s」query 参数名无效", label))
			continue
		}
		val := toStr(v)
		if len(val) > 2048 || hasControlChars(val) {
			*errs = append(*errs, fmt.Sprintf("服务实例「%s」query 参数「%s」的值无效（超过 2048 字符或包含控制字符）", label, key))
			continue
		}
		out[key] = val
	}
	return out
}

func normalizeOAuthConfig(raw any, label string, errs *[]string) *OAuthConfig {
	if raw == nil {
		return nil
	}
	m, ok := isMap(raw)
	if !ok {
		*errs = append(*errs, fmt.Sprintf("服务实例「%s」oauth 必须是对象", label))
		return nil
	}
	enabled := false
	if v, ok := m["enabled"].(bool); ok {
		enabled = v
	}
	oc := &OAuthConfig{
		Enabled:       enabled,
		TokenURL:      strings.TrimSpace(toStr(m["tokenUrl"])),
		ClientID:      strings.TrimSpace(toStr(m["clientId"])),
		ClientSecret:  toStr(m["clientSecret"]),
		Scope:         strings.TrimSpace(toStr(m["scope"])),
		Audience:      strings.TrimSpace(toStr(m["audience"])),
		ExtraParams:   normalizeUpstreamQuery(m["extraParams"], label+" oauth", errs),
		ExpirySkewSec: numOr(m["expirySkewSec"], 60),
	}
	if !enabled && oc.TokenURL == "" && oc.ClientID == "" {
		return nil
	}
	if oc.ExpirySkewSec < 0 || oc.ExpirySkewSec > 3600 {
		*errs = append(*errs, fmt.Sprintf("服务实例「%s」oauth.expirySkewSec 应在 0-3600 之间", label))
	}
	if enabled {
		if u, err := url.Parse(oc.TokenURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			*errs = append(*errs, fmt.Sprintf("服务实例「%s」oauth.tokenUrl 必须是有效的 http(s) URL", label))
		}
		if oc.ClientID == "" {
			*errs = append(*errs, fmt.Sprintf("服务实例「%s」oauth.clientId 不能为空", label))
		}
	}
	return oc
}

func normalizeAWSSigV4Config(raw any, label string, errs *[]string) *AWSSigV4Config {
	if raw == nil {
		return nil
	}
	m, ok := isMap(raw)
	if !ok {
		*errs = append(*errs, fmt.Sprintf("服务实例「%s」awsSigV4 必须是对象", label))
		return nil
	}
	enabled := false
	if v, ok := m["enabled"].(bool); ok {
		enabled = v
	}
	cfg := &AWSSigV4Config{
		Enabled:      enabled,
		Region:       strings.TrimSpace(toStr(m["region"])),
		Service:      strings.TrimSpace(toStr(m["service"])),
		AccessKey:    strings.TrimSpace(toStr(m["accessKey"])),
		SecretKey:    toStr(m["secretKey"]),
		SessionToken: toStr(m["sessionToken"]),
	}
	if !enabled && cfg.Region == "" && cfg.Service == "" && cfg.AccessKey == "" {
		return nil
	}
	if enabled {
		if cfg.Region == "" || cfg.Service == "" || cfg.AccessKey == "" || cfg.SecretKey == "" {
			*errs = append(*errs, fmt.Sprintf("服务实例「%s」awsSigV4 启用时必须填写 region、service、accessKey、secretKey", label))
		}
		if len(cfg.Region) > 64 || hasControlOrSpace(cfg.Region) || len(cfg.Service) > 64 || hasControlOrSpace(cfg.Service) {
			*errs = append(*errs, fmt.Sprintf("服务实例「%s」awsSigV4 region/service 无效", label))
		}
	}
	return cfg
}

func normalizeUpstreamTLSFile(raw any, label, field string, errs *[]string) string {
	p := strings.TrimSpace(toStr(raw))
	if p == "" {
		return ""
	}
	if len(p) > 512 || hasControlChars(p) {
		*errs = append(*errs, fmt.Sprintf("服务实例「%s」%s 路径无效", label, field))
		return ""
	}
	return p
}

func normalizeAPIKeyHeader(raw any, label string, errs *[]string) string {
	if raw == nil {
		return "Authorization"
	}
	h := strings.TrimSpace(toStr(raw))
	if h == "" {
		return "Authorization"
	}
	if !upstreamHeaderNameRe.MatchString(h) {
		*errs = append(*errs, fmt.Sprintf("服务实例「%s」apiKeyHeader 无效：%s", label, h))
		return "Authorization"
	}
	return h
}

func normalizeAPIKeyPrefix(raw any, label string, errs *[]string) string {
	if raw == nil {
		return "Bearer "
	}
	pre := toStr(raw)
	if len(pre) > 64 || hasControlChars(pre) {
		*errs = append(*errs, fmt.Sprintf("服务实例「%s」apiKeyPrefix 无效（超过 64 字符或包含控制字符）", label))
		return "Bearer "
	}
	return pre
}

func normalizeWatchdog(raw any) WatchdogConfig {
	src, _ := isMap(raw)
	if src == nil {
		src = map[string]any{}
	}
	d := DefaultWatchdog()
	return WatchdogConfig{
		IntervalMs:         numOr(src["intervalMs"], d.IntervalMs),
		MaxRssMb:           numOr(src["maxRssMb"], d.MaxRssMb),
		EventLoopLagWarnMs: numOr(src["eventLoopLagWarnMs"], d.EventLoopLagWarnMs),
		UnhealthyThreshold: numOr(src["unhealthyThreshold"], d.UnhealthyThreshold),
	}
}

func normalizeAuth(raw any) (*AuthConfig, []string) {
	if raw == nil {
		return nil, nil
	}
	m, ok := isMap(raw)
	if !ok {
		return nil, []string{"auth 必须是 JSON 对象"}
	}
	a := &AuthConfig{}
	errs := []string{}
	normUser := func(key, label string, dst *string) {
		v, exists := m[key]
		if !exists || v == nil {
			return
		}
		s, ok := v.(string)
		if !ok {
			errs = append(errs, fmt.Sprintf("auth.%s（%s）必须是字符串", key, label))
			return
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if len([]rune(s)) > 64 {
			errs = append(errs, fmt.Sprintf("auth.%s（%s）不能超过 64 个字符", key, label))
			return
		}
		if strings.ContainsAny(s, "\r\n\t") {
			errs = append(errs, fmt.Sprintf("auth.%s（%s）不能包含控制字符", key, label))
			return
		}
		*dst = s
	}
	normPw := func(key, label string, dst *string) {
		v, exists := m[key]
		if !exists || v == nil {
			return
		}
		s, ok := v.(string)
		if !ok {
			errs = append(errs, fmt.Sprintf("auth.%s（%s）必须是字符串", key, label))
			return
		}
		if s == "" {
			return
		}
		if okPw, _, msg := CheckPasswordStrength(s); !okPw {
			errs = append(errs, fmt.Sprintf("auth.%s（%s）%s", key, label, msg))
			return
		}
		*dst = s
	}
	if rawUsers, exists := m["users"]; exists && rawUsers != nil {
		arr, ok := rawUsers.([]any)
		if !ok {
			errs = append(errs, "auth.users 必须是数组")
		} else {
			for i, item := range arr {
				um, ok := isMap(item)
				if !ok {
					errs = append(errs, fmt.Sprintf("auth.users[%d] 必须是对象", i))
					continue
				}
				u := LocalUserConfig{
					Username: strings.TrimSpace(toStr(um["username"])), Password: toStr(um["password"]),
					Role: strings.ToLower(strings.TrimSpace(toStr(um["role"]))), Permissions: normalizeStringSliceRaw(um["permissions"]),
					Org: strings.TrimSpace(toStr(um["org"])),
				}
				if v, ok := um["disabled"].(bool); ok {
					u.Disabled = v
				}
				if u.Role == "" {
					u.Role = "viewer"
				}
				if u.Username == "" {
					errs = append(errs, fmt.Sprintf("auth.users[%d] 缺少 username", i))
					continue
				}
				if u.Password == "" {
					errs = append(errs, fmt.Sprintf("auth.users[%s] 缺少 password", u.Username))
					continue
				}
				a.Users = append(a.Users, u)
			}
		}
	}
	normUser("adminUser", "管理员用户名", &a.AdminUser)
	normUser("superUser", "超级用户用户名", &a.SuperUser)
	normPw("adminPassword", "管理员密码", &a.AdminPassword)
	normPw("superPassword", "超级用户密码", &a.SuperPassword)
	if len(errs) > 0 {
		return nil, errs
	}
	if a.AdminUser == "" && a.AdminPassword == "" && a.SuperUser == "" && a.SuperPassword == "" && len(a.Users) == 0 {
		return nil, nil
	}
	return a, nil
}

// NormalizeConfig 规范化配置对象（map/list/JSON 解码结果），校验失败返回 *ConfigError。
func NormalizeConfig(raw any) (*Config, error) {
	root, ok := isMap(raw)
	if !ok {
		return nil, &ConfigError{Errors: []string{"配置根节点必须是 JSON 对象"}}
	}
	errors := []string{}
	cfg := &Config{
		Version:         ConfigVersion,
		Scheduler:       normalizeScheduler(root["scheduler"]),
		Collector:       normalizeCollector(root["collector"]),
		Proxy:           normalizeProxy(root["proxy"]),
		Logging:         normalizeLogging(root["logging"]),
		Watchdog:        normalizeWatchdog(root["watchdog"]),
		Affinity:        normalizeAffinity(root["affinity"]),
		DynamicPool:     normalizeDynamicPool(root["dynamicPool"]),
		RateLimit:       normalizeRateLimit(root["rateLimit"]),
		Report:          normalizeReport(root["report"]),
		IPBlock:         normalizeIPBlock(root["ipBlock"]),
		LowPriorityIps:  normalizeLowPriorityIps(root["lowPriorityIps"]),
		VIP:             normalizeVip(root["vip"]),
		Observability:   normalizeObservability(root["observability"]),
		APIKeys:         normalizeAPIKeys(root["apiKeys"]),
		Cluster:         normalizeCluster(root["cluster"]),
		CORS:            normalizeCORS(root["cors"]),
		Cache:           normalizeCache(root["cache"]),
		Hooks:           normalizeHooks(root["hooks"]),
		Guardrails:      normalizeGuardrails(root["guardrails"]),
		Teams:           normalizeTeams(root["teams"]),
		Organizations:   normalizeOrganizations(root["organizations"]),
		SecurityHeaders: normalizeSecurityHeaders(root["securityHeaders"]),
		SSO:             normalizeSSO(root["sso"]),
		OIDC:            normalizeOIDC(root["oidc"]),
		LDAP:            normalizeLDAP(root["ldap"]),
		JWTAuth:         normalizeJWTAuth(root["jwtAuth"]),
		Encryption:      normalizeEncryption(root["encryption"]),
		Distributed:     normalizeDistributed(root["distributed"]),
		Billing:         normalizeBilling(root["billing"]),
		ModelDiscovery:  normalizeModelDiscovery(root["modelDiscovery"]),
		MFAPolicy:       normalizeMFAPolicy(root["mfaPolicy"]),
	}
	timeSchedule, timeScheduleErrs := normalizeTimeSchedule(root["timeSchedule"])
	cfg.TimeSchedule = timeSchedule
	errors = append(errors, timeScheduleErrs...)
	if authCfg, authErrs := normalizeAuth(root["auth"]); len(authErrs) > 0 {
		errors = append(errors, authErrs...)
	} else {
		cfg.Auth = authCfg
	}
	for _, key := range []string{"datasources", "upstreams", "models", "listeners"} {
		if v, exists := root[key]; exists && v != nil {
			if _, ok := v.([]any); !ok {
				errors = append(errors, fmt.Sprintf("%s 必须是数组", key))
			}
		}
	}
	getArr := func(key string) []any {
		if arr, ok := root[key].([]any); ok {
			return arr
		}
		return []any{}
	}
	listeners, err := normalizeListeners(root["listeners"])
	if err != nil {
		errors = append(errors, err.Error())
		cfg.Listeners = []ListenerConfig{}
	} else {
		cfg.Listeners = listeners
	}
	for i, item := range getArr("datasources") {
		if ds, ok := normalizeDatasource(item, i, &errors); ok {
			cfg.Datasources = append(cfg.Datasources, ds)
		}
	}
	if cfg.Datasources == nil {
		cfg.Datasources = []Datasource{}
	}
	for i, item := range getArr("upstreams") {
		if up, ok := normalizeUpstream(item, i, &errors); ok {
			cfg.Upstreams = append(cfg.Upstreams, up)
		}
	}
	if cfg.Upstreams == nil {
		cfg.Upstreams = []Upstream{}
	}
	for i, item := range getArr("models") {
		if m, ok := normalizeModel(item, i, &errors); ok {
			cfg.Models = append(cfg.Models, m)
		}
	}
	if cfg.Models == nil {
		cfg.Models = []ModelRoute{}
	}
	errors = append(errors, ValidateConfig(cfg)...)
	if len(errors) > 0 {
		// 去重并保留顺序
		seen := map[string]bool{}
		uniq := make([]string, 0, len(errors))
		for _, e := range errors {
			if e == "" || seen[e] {
				continue
			}
			seen[e] = true
			uniq = append(uniq, e)
		}
		return nil, &ConfigError{Errors: uniq}
	}
	return cfg, nil
}

// ParseConfigJSON 从 JSON 字节解析并规范化配置。
func ParseConfigJSON(data []byte) (*Config, error) {
	return ParseConfigJSONWithBase(data, "")
}

// ParseConfigJSONWithBase is ParseConfigJSON with a base directory for relative ${FILE:...} secret references.
func ParseConfigJSONWithBase(data []byte, baseDir string) (*Config, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}
	if err := resolveSecretRefs(raw, baseDir); err != nil {
		return nil, fmt.Errorf("配置密钥引用解析失败：%v", err)
	}
	if err := decryptConfigSecrets(raw); err != nil {
		return nil, err
	}
	return NormalizeConfig(raw)
}

func checkNumber(errs *[]string, label string, value float64, min, max *float64, integer bool) bool {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		*errs = append(*errs, label+" 必须是数字")
		return false
	}
	if integer && value != math.Trunc(value) {
		*errs = append(*errs, label+" 必须是整数")
		return false
	}
	if min != nil && value < *min {
		*errs = append(*errs, fmt.Sprintf("%s 不能小于 %s", label, util.FormatNumber(*min)))
		return false
	}
	if max != nil && value > *max {
		*errs = append(*errs, fmt.Sprintf("%s 不能大于 %s", label, util.FormatNumber(*max)))
		return false
	}
	return true
}

func fptr(v float64) *float64 { return &v }

// ValidateConfig 校验配置并返回错误列表（中文）。
func ValidateConfig(cfg *Config) []string {
	errors := []string{}
	errors = append(errors, validateTimeSchedule(cfg.TimeSchedule)...)
	s := cfg.Scheduler
	w := s.Weights
	th := s.Thresholds
	for _, item := range []struct {
		key   string
		label string
		val   float64
	}{
		{"kvCache", "权重·KV Cache", w.KvCache},
		{"waiting", "权重·排队", w.Waiting},
		{"running", "权重·运行中请求", w.Running},
		{"npuUtil", "权重·NPU 利用率", w.NpuUtil},
		{"npuHbm", "权重·HBM 显存", w.NpuHbm},
		{"npuTemp", "权重·温度", w.NpuTemp},
		{"inflight", "权重·飞行中 Token", w.Inflight},
		{"queue", "权重·连接池排队", w.Queue},
		{"prefixCache", "权重·前缀缓存命中率", w.PrefixCache},
	} {
		checkNumber(&errors, item.label, item.val, fptr(0), fptr(100), false)
	}
	checkNumber(&errors, "排队满值（归一化）", s.FullScale.Waiting, fptr(1), fptr(1000000), false)
	checkNumber(&errors, "运行中请求满值（归一化）", s.FullScale.Running, fptr(1), fptr(1000000), false)
	checkNumber(&errors, "阈值·KV Cache 过载（%）", th.KvCache, fptr(1), fptr(100), false)
	checkNumber(&errors, "阈值·排队数过载", th.Waiting, fptr(0), fptr(10000), true)
	checkNumber(&errors, "阈值·NPU 利用率过载（%）", th.NpuUtil, fptr(1), fptr(100), false)
	checkNumber(&errors, "阈值·HBM 显存过载（%）", th.NpuHbm, fptr(1), fptr(100), false)
	checkNumber(&errors, "阈值·NPU 温度过载（℃）", th.NpuTemp, fptr(1), fptr(200), false)
	checkNumber(&errors, "温度预警线（℃）", s.TempWarn, fptr(0), fptr(200), false)
	if s.TempWarn > th.NpuTemp {
		errors = append(errors, "温度预警线不能高于 NPU 温度过载阈值")
	}
	checkNumber(&errors, "飞行中 Token 容量（每实例）", s.InflightTokenCapacity, fptr(1000), fptr(100000000), true)
	checkNumber(&errors, "长上下文阈值（Token）", s.LongContextThreshold, fptr(0), fptr(100000000), true)
	checkNumber(&errors, "最大尝试次数", s.MaxAttempts, fptr(1), fptr(8), true)
	for _, code := range s.RetryOnStatuses {
		if code != math.Trunc(code) || code < 400 || code > 599 {
			errors = append(errors, "重试状态码必须是 400-599 的整数数组")
			break
		}
	}
	checkNumber(&errors, "失败冷却时间（ms）", s.FailureCooldownMs, fptr(0), fptr(600000), true)
	pc := s.PrefixCache
	checkNumber(&errors, "前缀缓存亲和 TTL（ms）", pc.TtlMs, fptr(1000), fptr(86400000), true)
	checkNumber(&errors, "前缀缓存亲和最大条目数", pc.MaxEntries, fptr(100), fptr(1000000), true)
	checkNumber(&errors, "前缀缓存指纹长度（字符）", pc.PrefixChars, fptr(32), fptr(32768), true)
	checkNumber(&errors, "前缀缓存最小前缀长度（字符）", pc.MinChars, fptr(16), fptr(32768), true)
	checkNumber(&errors, "前缀缓存亲和加分权重", pc.Weight, fptr(0), fptr(10), false)
	if !math.IsNaN(pc.MinChars) && !math.IsNaN(pc.PrefixChars) && pc.MinChars > pc.PrefixChars {
		errors = append(errors, "前缀缓存最小前缀长度不能大于前缀指纹长度（prefixChars）")
	}

	c := cfg.Collector
	checkNumber(&errors, "直连 /metrics 采集间隔（ms）", c.DirectIntervalMs, fptr(250), fptr(60000), true)
	checkNumber(&errors, "直连 /metrics 超时（ms）", c.DirectTimeoutMs, fptr(200), fptr(60000), true)
	checkNumber(&errors, "普罗采集间隔（ms）", c.PromIntervalMs, fptr(500), fptr(120000), true)
	checkNumber(&errors, "普罗查询超时（ms）", c.PromQueryTimeoutMs, fptr(200), fptr(60000), true)
	checkNumber(&errors, "监控数据过期时间（ms）", c.StaleAfterMs, fptr(1000), fptr(600000), true)
	minInterval := math.Inf(1)
	if !math.IsNaN(c.DirectIntervalMs) {
		minInterval = c.DirectIntervalMs
	}
	if !math.IsNaN(c.PromIntervalMs) && c.PromIntervalMs < minInterval {
		minInterval = c.PromIntervalMs
	}
	if !math.IsNaN(c.StaleAfterMs) && !math.IsInf(minInterval, 1) && c.StaleAfterMs < math.Max(2000, minInterval*1.5) {
		errors = append(errors, "监控数据过期时间应不小于采集间隔的 1.5 倍（且至少 2000ms）")
	}

	p := cfg.Proxy
	checkNumber(&errors, "请求体上限（字节）", p.MaxBodyBytes, fptr(1024), fptr(256*1024*1024), true)
	checkNumber(&errors, "上游连接超时（ms）", p.ConnectTimeoutMs, fptr(200), fptr(60000), true)
	checkNumber(&errors, "上游空闲超时（ms）", p.UpstreamIdleTimeoutMs, fptr(1000), fptr(3600000), true)
	checkNumber(&errors, "每实例最大连接数", p.MaxSocketsPerHost, fptr(1), fptr(2000), true)

	// 限流与限额
	rl := cfg.RateLimit
	checkNumber(&errors, "限流窗口时长（ms）", rl.WindowMs, fptr(1000), fptr(3600000), true)
	checkNumber(&errors, "每 key 请求频率上限（RPM，0=不限）", rl.RpmPerKey, fptr(0), fptr(100000000), true)
	checkNumber(&errors, "全局请求频率上限（RPM，0=不限）", rl.RpmGlobal, fptr(0), fptr(100000000), true)
	checkNumber(&errors, "每 key Token 频率上限（TPM，0=不限）", rl.TpmPerKey, fptr(0), fptr(1000000000000), true)
	checkNumber(&errors, "全局 Token 频率上限（TPM，0=不限）", rl.TpmGlobal, fptr(0), fptr(1000000000000), true)
	checkNumber(&errors, "每 key 并发上限（0=不限）", rl.ConcurrencyPerKey, fptr(0), fptr(100000), true)
	checkNumber(&errors, "全局并发上限（0=不限）", rl.ConcurrencyGlobal, fptr(0), fptr(1000000), true)
	checkNumber(&errors, "单请求输入 Token 上限（0=不限）", rl.MaxPromptTokens, fptr(0), fptr(100000000), true)
	checkNumber(&errors, "单请求输出 Token 上限（0=不限）", rl.MaxOutputTokens, fptr(0), fptr(100000000), true)
	checkNumber(&errors, "每 key 每日请求限额（0=不限）", rl.DailyRequestsPerKey, fptr(0), fptr(1000000000), true)
	checkNumber(&errors, "全局每日请求限额（0=不限）", rl.DailyRequestsGlobal, fptr(0), fptr(10000000000), true)
	checkNumber(&errors, "每 key 每日 Token 限额（0=不限）", rl.DailyTokensPerKey, fptr(0), fptr(1000000000000), true)
	checkNumber(&errors, "全局每日 Token 限额（0=不限）", rl.DailyTokensGlobal, fptr(0), fptr(10000000000000), true)
	checkNumber(&errors, "每 key 每月请求限额（0=不限）", rl.MonthlyRequestsPerKey, fptr(0), fptr(30000000000), true)
	checkNumber(&errors, "全局每月请求限额（0=不限）", rl.MonthlyRequestsGlobal, fptr(0), fptr(300000000000), true)
	checkNumber(&errors, "每 key 每月 Token 限额（0=不限）", rl.MonthlyTokensPerKey, fptr(0), fptr(100000000000000), true)
	checkNumber(&errors, "全局每月 Token 限额（0=不限）", rl.MonthlyTokensGlobal, fptr(0), fptr(1000000000000000), true)
	headerNameRe := regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	for _, name := range rl.KeyHeaders {
		if !headerNameRe.MatchString(name) {
			r := []rune(name)
			if len(r) > 40 {
				r = r[:40]
			}
			errors = append(errors, fmt.Sprintf("限流 key 请求头中存在无效名称：%s", string(r)))
		}
	}

	// IP 段屏蔽
	ib := cfg.IPBlock
	if len(ib.Rules) > 1000 {
		errors = append(errors, "IP 屏蔽规则最多 1000 条")
	}
	for _, rule := range ib.Rules {
		if _, err := util.ParseIPRule(rule); err != nil {
			r := []rune(rule)
			if len(r) > 48 {
				r = r[:48]
			}
			errors = append(errors, fmt.Sprintf("IP 屏蔽规则无效：%s（%v）", string(r), err))
		}
	}

	// 低优先级 IP 段
	lp := cfg.LowPriorityIps
	if len(lp.Rules) > 1000 {
		errors = append(errors, "IP 低优先级规则最多 1000 条")
	}
	for _, rule := range lp.Rules {
		if _, err := util.ParseIPRule(rule); err != nil {
			r := []rune(rule)
			if len(r) > 48 {
				r = r[:48]
			}
			errors = append(errors, fmt.Sprintf("IP 低优先级规则无效：%s（%v）", string(r), err))
		}
	}

	// VIP 优先放行
	vp := cfg.VIP
	checkNumber(&errors, "VIP 每实例预留并发槽位", vp.PoolReserve, fptr(0), fptr(1000), true)
	if len(vp.Tokens) > 10000 {
		errors = append(errors, "VIP Token 列表最多 10000 个")
	}
	for _, token := range vp.Tokens {
		bad := token == "" || len(token) > 4096
		if !bad {
			for _, r := range token {
				if r <= 31 || r == 127 {
					bad = true
					break
				}
			}
		}
		if bad {
			errors = append(errors, "VIP Token 中存在无效值（为空、超过 4096 字符或包含控制字符）")
			break
		}
	}

	// 高峰报表记录
	rp := cfg.Report
	checkNumber(&errors, "报表采样间隔（ms）", rp.SampleIntervalMs, fptr(1000), fptr(60000), true)
	checkNumber(&errors, "报表历史保留时长（小时）", rp.HistoryHours, fptr(1), fptr(168), true)
	checkNumber(&errors, "报表最多保留记录数", rp.MaxSessions, fptr(5), fptr(200), true)
	checkNumber(&errors, "单次报表最长记录时长（小时）", rp.MaxSessionHours, fptr(1), fptr(72), true)
	peakWinRe := regexp.MustCompile(`^(\d{1,2}):(\d{2})\s*-\s*(\d{1,2}):(\d{2})$`)
	for _, item := range rp.AutoPeakWindows {
		m := peakWinRe.FindStringSubmatch(item)
		okWin := false
		if m != nil {
			sh, _ := strconv.Atoi(m[1])
			sm, _ := strconv.Atoi(m[2])
			eh, _ := strconv.Atoi(m[3])
			em, _ := strconv.Atoi(m[4])
			okWin = sh <= 23 && sm <= 59 && eh <= 23 && em <= 59 && !(sh == eh && sm == em)
		}
		if !okWin {
			r := []rune(item)
			if len(r) > 40 {
				r = r[:40]
			}
			errors = append(errors, fmt.Sprintf("高峰自动记录时段格式无效（应为 HH:MM-HH:MM）：%s", string(r)))
		}
	}

	co := cfg.CORS
	if co.Enabled {
		if len(co.AllowOrigins) == 0 || len(co.AllowOrigins) > 100 {
			errors = append(errors, "cors.allowOrigins 需要 1-100 项")
		}
		wildcard := false
		for _, o := range co.AllowOrigins {
			if o == "*" {
				wildcard = true
				continue
			}
			if u, err := url.Parse(o); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" {
				errors = append(errors, fmt.Sprintf("cors.allowOrigins 中存在无效 Origin：%s（应为 * 或 http(s)://host[:port]）", o))
			}
		}
		if wildcard && co.AllowCredentials {
			errors = append(errors, "cors.allowCredentials=true 时 allowOrigins 不能使用 *")
		}
		if len(co.AllowMethods) == 0 || len(co.AllowMethods) > 20 {
			errors = append(errors, "cors.allowMethods 需要 1-20 项")
		}
		for _, m := range co.AllowMethods {
			if m == "" || len(m) > 20 || !upstreamHeaderNameRe.MatchString(m) {
				errors = append(errors, fmt.Sprintf("cors.allowMethods 中存在无效方法：%s", m))
			}
		}
		if len(co.AllowHeaders) > 100 {
			errors = append(errors, "cors.allowHeaders 最多 100 项")
		}
		for _, h := range co.AllowHeaders {
			if h != "*" && (h == "" || len(h) > 128 || hasControlOrSpace(h)) {
				errors = append(errors, fmt.Sprintf("cors.allowHeaders 中存在无效请求头：%s", h))
			}
		}
		if len(co.ExposeHeaders) > 100 {
			errors = append(errors, "cors.exposeHeaders 最多 100 项")
		}
		for _, h := range co.ExposeHeaders {
			if h == "" || len(h) > 128 || hasControlOrSpace(h) {
				errors = append(errors, fmt.Sprintf("cors.exposeHeaders 中存在无效响应头：%s", h))
			}
		}
		checkNumber(&errors, "cors.maxAgeSec", co.MaxAgeSec, fptr(0), fptr(86400), true)
	}
	ca := cfg.Cache
	if ca.Enabled {
		checkNumber(&errors, "cache.ttlMs", ca.TtlMs, fptr(100), fptr(86400000), true)
		checkNumber(&errors, "cache.maxEntries", ca.MaxEntries, fptr(1), fptr(100000), true)
		checkNumber(&errors, "cache.maxBodyBytes", ca.MaxBodyBytes, fptr(1024), fptr(33554432), true)
		checkNumber(&errors, "cache.diskMaxMb", ca.DiskMaxMb, fptr(1), fptr(4096), true)
		checkNumber(&errors, "cache.redisDb", ca.RedisDB, fptr(0), fptr(15), true)
		if len(ca.IgnoreFields) > 64 {
			errors = append(errors, "cache.ignoreFields 最多 64 项")
		}
		for _, f := range ca.IgnoreFields {
			if f == "" || len(f) > 128 || hasControl(f) {
				errors = append(errors, fmt.Sprintf("cache.ignoreFields 中存在无效字段名：%s", f))
			}
		}
		if len(ca.RedisAddr) > 256 || hasControlOrSpace(ca.RedisAddr) {
			errors = append(errors, "cache.redisAddr 无效（应为 host:port）")
		} else if ca.RedisAddr != "" {
			if _, _, err := net.SplitHostPort(ca.RedisAddr); err != nil {
				errors = append(errors, fmt.Sprintf("cache.redisAddr 无效：%v", err))
			}
		}
		if len(ca.RedisKeyPrefix) > 64 || hasControlOrSpace(ca.RedisKeyPrefix) {
			errors = append(errors, "cache.redisKeyPrefix 无效（最长 64 字符且不能含空白/控制字符）")
		}
	}

	lg := cfg.Logging
	checkNumber(&errors, "日志环形缓冲区大小", lg.RingSize, fptr(100), fptr(100000), true)
	checkNumber(&errors, "日志推送间隔（ms）", lg.FlushIntervalMs, fptr(50), fptr(5000), true)
	checkNumber(&errors, "日志 SSE 最大客户端数", lg.MaxStreamClients, fptr(1), fptr(200), true)
	if lg.Format != "text" && lg.Format != "json" {
		errors = append(errors, fmt.Sprintf("日志格式无效：%s（可选 text / json）", lg.Format))
	}
	if lg.Level != "debug" && lg.Level != "info" && lg.Level != "warn" && lg.Level != "error" {
		errors = append(errors, fmt.Sprintf("日志级别无效：%s（可选 debug / info / warn / error）", lg.Level))
	}
	if lg.AccessFile != "" {
		bad := len(lg.AccessFile) > 128 || hasControlChars(lg.AccessFile) || strings.Contains(lg.AccessFile, "..") ||
			strings.HasPrefix(lg.AccessFile, "/") || strings.HasPrefix(lg.AccessFile, "\\") || strings.Contains(lg.AccessFile, ":")
		if bad {
			errors = append(errors, "logging.accessFile 无效（应为数据目录下的相对文件名，不允许绝对路径或 ..）")
		}
	}

	wd := cfg.Watchdog
	checkNumber(&errors, "看门狗检查间隔（ms）", wd.IntervalMs, fptr(500), fptr(60000), true)
	checkNumber(&errors, "看门狗内存上限（MB，0=关闭）", wd.MaxRssMb, fptr(0), fptr(65536), true)
	checkNumber(&errors, "看门狗事件循环延迟告警（ms）", wd.EventLoopLagWarnMs, fptr(200), fptr(60000), true)
	checkNumber(&errors, "看门狗连续异常次数", wd.UnhealthyThreshold, fptr(1), fptr(20), true)

	// 动态连接池（自适应并发上限 + 排队）
	dp := cfg.DynamicPool
	proxyMaxSockets := p.MaxSocketsPerHost
	checkNumber(&errors, "动态连接池最小并发上限", dp.MinConcurrency, fptr(1), fptr(2000), true)
	checkNumber(&errors, "动态连接池最大并发上限（0=跟随每实例最大连接数）", dp.MaxConcurrency, fptr(0), fptr(2000), true)
	checkNumber(&errors, "动态连接池初始并发上限（0=从最大值开始）", dp.InitialConcurrency, fptr(0), fptr(2000), true)
	checkNumber(&errors, "动态连接池重载并发上限", dp.OverloadConcurrency, fptr(0), fptr(2000), true)
	checkNumber(&errors, "动态连接池失败下调系数", dp.DecreaseFactor, fptr(0.1), fptr(0.99), false)
	checkNumber(&errors, "动态连接池恢复间隔（ms）", dp.RecoveryIntervalMs, fptr(100), fptr(600000), true)
	checkNumber(&errors, "动态连接池恢复步长", dp.RecoveryStep, fptr(0), fptr(2000), true)
	checkNumber(&errors, "动态连接池排队超时（ms，0=不超时）", dp.QueueTimeoutMs, fptr(0), fptr(3600000), true)
	checkNumber(&errors, "动态连接池最大排队数（0=不排队）", dp.MaxQueue, fptr(0), fptr(100000), true)
	checkNumber(&errors, "动态连接池压力起始比例", dp.PressureStart, fptr(0), fptr(0.95), false)
	if !math.IsNaN(dp.MinConcurrency) && !math.IsNaN(dp.OverloadConcurrency) && dp.OverloadConcurrency > dp.MinConcurrency {
		errors = append(errors, "动态连接池重载并发上限不能大于最小并发上限")
	}
	if !math.IsNaN(dp.MaxConcurrency) && dp.MaxConcurrency > 0 {
		if !math.IsNaN(proxyMaxSockets) && dp.MaxConcurrency > proxyMaxSockets {
			errors = append(errors, "动态连接池最大并发上限不能大于每实例最大连接数（proxy.maxSocketsPerHost）")
		}
		if !math.IsNaN(dp.MinConcurrency) && dp.MaxConcurrency < dp.MinConcurrency {
			errors = append(errors, "动态连接池最大并发上限不能小于最小并发上限")
		}
	}
	if !math.IsNaN(dp.InitialConcurrency) && dp.InitialConcurrency > 0 {
		if !math.IsNaN(dp.MinConcurrency) && dp.InitialConcurrency < dp.MinConcurrency {
			errors = append(errors, "动态连接池初始并发上限不能小于最小并发上限")
		}
	}

	// 会话亲和
	af := cfg.Affinity
	checkNumber(&errors, "会话亲和 TTL（ms）", af.TtlMs, fptr(1000), fptr(86400000), true)
	checkNumber(&errors, "会话亲和最大条目数", af.MaxEntries, fptr(100), fptr(1000000), true)
	for _, item := range []struct {
		list  []string
		label string
	}{
		{af.Headers, "会话 ID 请求头"},
		{af.BodyFields, "会话 ID 请求体字段"},
	} {
		for _, name := range item.list {
			if name == "" || len([]rune(name)) > 128 || hasControlOrSpace(name) {
				r := []rune(name)
				if len(r) > 40 {
					r = r[:40]
				}
				errors = append(errors, fmt.Sprintf("%s中存在无效名称：%s", item.label, string(r)))
			}
		}
	}

	// 数据源
	dsIDs := map[string]bool{}
	dsNames := map[string]bool{}
	for _, ds := range cfg.Datasources {
		label := ds.Name
		if label == "" {
			label = ds.ID
		}
		if label == "" {
			label = "未命名数据源"
		}
		if !IDRe.MatchString(ds.ID) {
			errors = append(errors, fmt.Sprintf("数据源「%s」的 ID 只能包含字母、数字、下划线、连字符（1-64 位）", label))
		}
		if ds.Name == "" {
			errors = append(errors, fmt.Sprintf("数据源 %s 缺少名称", idOrEmpty(ds.ID)))
		}
		if dsIDs[ds.ID] {
			errors = append(errors, fmt.Sprintf("数据源 ID 重复：%s", ds.ID))
		}
		dsIDs[ds.ID] = true
		if dsNames[ds.Name] {
			errors = append(errors, fmt.Sprintf("数据源名称重复：%s", ds.Name))
		}
		dsNames[ds.Name] = true
		checkNumber(&errors, fmt.Sprintf("数据源「%s」超时（ms）", label), ds.TimeoutMs, fptr(200), fptr(60000), true)
		if !inList(ds.Auth, AuthModes) {
			errors = append(errors, fmt.Sprintf("数据源「%s」认证方式无效：%s（可选 none / bearer / basic）", label, ds.Auth))
		}
		if ds.Auth == "bearer" && ds.Token == "" {
			errors = append(errors, fmt.Sprintf("数据源「%s」使用 bearer 认证时必须填写 Token", label))
		}
		if ds.Auth == "basic" && ds.Username == "" {
			errors = append(errors, fmt.Sprintf("数据源「%s」使用 basic 认证时必须填写用户名", label))
		}
		for host, ip := range ds.Hosts {
			if host == "" {
				errors = append(errors, fmt.Sprintf("数据源「%s」hosts 映射存在空域名", label))
			}
			if net.ParseIP(ip) == nil {
				errors = append(errors, fmt.Sprintf("数据源「%s」hosts 映射中 %s 对应的值不是有效 IP：%s", label, host, ipOrEmpty(ip)))
			}
		}
		if ds.ChipLabel != "" && !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(ds.ChipLabel) {
			errors = append(errors, fmt.Sprintf("数据源「%s」芯片标签名无效：%s", label, ds.ChipLabel))
		}
		hasQuery := false
		for _, key := range prom.QueryKeys {
			q := ds.Queries.Get(key)
			if len([]rune(q)) > 8000 {
				errors = append(errors, fmt.Sprintf("数据源「%s」%s 查询语句过长", label, key))
			}
			if strings.TrimSpace(q) != "" {
				hasQuery = true
			}
		}
		if !hasQuery {
			errors = append(errors, fmt.Sprintf("数据源「%s」至少需要填写一条 PromQL 查询模板", label))
		}
	}

	// 上游实例
	upIDs := map[string]bool{}
	upNames := map[string]bool{}
	for _, u := range cfg.Upstreams {
		label := u.Name
		if label == "" {
			label = u.ID
		}
		if label == "" {
			label = "未命名实例"
		}
		if !IDRe.MatchString(u.ID) {
			errors = append(errors, fmt.Sprintf("服务实例「%s」的 ID 只能包含字母、数字、下划线、连字符（1-64 位）", label))
		}
		if u.Name == "" {
			errors = append(errors, fmt.Sprintf("服务实例 %s 缺少名称", idOrEmpty(u.ID)))
		}
		if upIDs[u.ID] {
			errors = append(errors, fmt.Sprintf("服务实例 ID 重复：%s", u.ID))
		}
		upIDs[u.ID] = true
		if upNames[u.Name] {
			errors = append(errors, fmt.Sprintf("服务实例名称重复：%s", u.Name))
		}
		upNames[u.Name] = true
		checkNumber(&errors, fmt.Sprintf("服务实例「%s」调度权重", label), u.Weight, fptr(0.1), fptr(10), false)
		checkNumber(&errors, fmt.Sprintf("服务实例「%s」机器数", label), u.MachineCount, fptr(0), fptr(1000), true)
		m := u.Monitor
		if !inList(m.VllmMode, VLLMModes) {
			errors = append(errors, fmt.Sprintf("服务实例「%s」vLLM 指标模式无效：%s（可选 auto / direct / prom / off）", label, m.VllmMode))
		}
		npuTargets, err := prom.ParseTargetList(m.NpuTarget)
		if err != nil {
			errors = append(errors, fmt.Sprintf("服务实例「%s」：%v", label, err))
		}
		if m.NpuEnabled {
			if m.NpuSourceID == "" {
				errors = append(errors, fmt.Sprintf("服务实例「%s」启用 NPU 关联时必须选择 NPU 数据源", label))
			} else if !dsIDs[m.NpuSourceID] {
				errors = append(errors, fmt.Sprintf("服务实例「%s」引用了不存在的数据源：%s", label, m.NpuSourceID))
			}
			if len(npuTargets) == 0 {
				errors = append(errors, fmt.Sprintf("服务实例「%s」启用 NPU 关联时必须填写至少一个 NPU 实例标识（target）", label))
			}
		} else if m.NpuSourceID != "" && !dsIDs[m.NpuSourceID] {
			errors = append(errors, fmt.Sprintf("服务实例「%s」引用了不存在的数据源：%s", label, m.NpuSourceID))
		}
		if m.NpuSourceID != "" {
			if ds := findDatasource(cfg, m.NpuSourceID); ds != nil && m.NpuChips != "" {
				if chips, err := prom.ParseChipList(m.NpuChips); err != nil {
					errors = append(errors, fmt.Sprintf("服务实例「%s」：%v", label, err))
				} else if len(chips) > 0 && ds.ChipLabel == "" {
					errors = append(errors, fmt.Sprintf("服务实例「%s」填写了 NPU 卡号，但数据源「%s」未设置芯片标签名（节点级指标请留空卡号）", label, ds.Name))
				}
			}
		}
		if m.VllmSourceID != "" && !dsIDs[m.VllmSourceID] {
			errors = append(errors, fmt.Sprintf("服务实例「%s」引用了不存在的 vLLM 数据源：%s", label, m.VllmSourceID))
		}
		if m.VllmMode == "prom" && m.VllmSourceID == "" {
			errors = append(errors, fmt.Sprintf("服务实例「%s」vLLM 指标模式为 prom 时必须选择 vLLM 数据源", label))
		}
		if !inList(m.VllmMatchMode, VLLMMatchMode) {
			errors = append(errors, fmt.Sprintf("服务实例「%s」vLLM 普罗匹配方式无效：%s（可选 instance / model）", label, m.VllmMatchMode))
		}
		vllmTargets, err := prom.ParseTargetList(m.VllmTarget)
		if err != nil {
			errors = append(errors, fmt.Sprintf("服务实例「%s」：%v", label, err))
		}
		if m.VllmMatchMode == "model" && m.VllmMode != "off" && m.VllmMode != "direct" && len(vllmTargets) == 0 {
			errors = append(errors, fmt.Sprintf("服务实例「%s」vLLM 普罗匹配方式为 model（按模型名）时必须填写模型名", label))
		}
		// mTLS / 自定义 CA 文件
		if (u.TLSClientCertFile == "") != (u.TLSClientKeyFile == "") {
			errors = append(errors, fmt.Sprintf("服务实例「%s」tlsClientCertFile 与 tlsClientKeyFile 必须同时配置", label))
		} else if u.TLSClientCertFile != "" {
			if _, err := tls.LoadX509KeyPair(u.TLSClientCertFile, u.TLSClientKeyFile); err != nil {
				errors = append(errors, fmt.Sprintf("服务实例「%s」客户端证书/私钥无法加载：%v", label, err))
			}
		}
		if u.TLSCAFile != "" {
			if _, err := os.ReadFile(u.TLSCAFile); err != nil {
				errors = append(errors, fmt.Sprintf("服务实例「%s」tlsCaFile 无法读取：%v", label, err))
			}
		}
	}

	// 团队/项目
	if len(cfg.Teams) > 100 {
		errors = append(errors, "teams 最多配置 100 个")
	}
	teamNames := map[string]bool{}
	for i, tm := range cfg.Teams {
		label := tm.Name
		if label == "" {
			errors = append(errors, fmt.Sprintf("第 %d 个团队缺少 name", i+1))
			continue
		}
		if len([]rune(label)) > 100 || hasControl(label) {
			errors = append(errors, fmt.Sprintf("团队名称无效：%s", label))
		}
		if teamNames[label] {
			errors = append(errors, fmt.Sprintf("团队名称重复：%s", label))
		}
		teamNames[label] = true
		checkNumber(&errors, fmt.Sprintf("团队「%s」每日预算（USD，0=不限）", label), tm.DailyBudgetUsd, fptr(0), fptr(1e9), false)
		checkNumber(&errors, fmt.Sprintf("团队「%s」每月预算（USD，0=不限）", label), tm.MonthlyBudgetUsd, fptr(0), fptr(1e9), false)
	}

	// 模型路由
	modelNames := map[string]bool{}
	canonicalModels := map[string]bool{}
	for _, model := range cfg.Models {
		canonicalModels[model.Name] = true
		label := model.Name
		if label == "" {
			label = "(未命名模型)"
		}
		if model.Name == "" {
			errors = append(errors, "模型路由缺少模型名称（name）")
		}
		if len([]rune(model.Name)) > 128 {
			r := []rune(model.Name)
			errors = append(errors, fmt.Sprintf("模型名称过长：%s…", string(r[:40])))
		}
		if hasControl(model.Name) {
			errors = append(errors, fmt.Sprintf("模型名称「%s」包含控制字符", label))
		}
		if modelNames[model.Name] {
			errors = append(errors, fmt.Sprintf("模型名称重复：%s", model.Name))
		}
		modelNames[model.Name] = true
		for _, alias := range model.Aliases {
			if alias == model.Name {
				continue
			}
			if len([]rune(alias)) > 128 || hasControl(alias) {
				errors = append(errors, fmt.Sprintf("模型「%s」的别名无效：%s", label, alias))
				continue
			}
			if modelNames[alias] {
				errors = append(errors, fmt.Sprintf("模型别名与已有模型名/别名重复：%s", alias))
				continue
			}
			modelNames[alias] = true
		}
		if math.IsNaN(model.InputPricePer1M) || math.IsInf(model.InputPricePer1M, 0) || model.InputPricePer1M < 0 || model.InputPricePer1M > 1e6 {
			errors = append(errors, fmt.Sprintf("模型「%s」inputPricePer1M 应为 0-1000000 的数字", label))
		}
		if math.IsNaN(model.OutputPricePer1M) || math.IsInf(model.OutputPricePer1M, 0) || model.OutputPricePer1M < 0 || model.OutputPricePer1M > 1e6 {
			errors = append(errors, fmt.Sprintf("模型「%s」outputPricePer1M 应为 0-1000000 的数字", label))
		}
		if len(model.Upstreams) == 0 {
			errors = append(errors, fmt.Sprintf("模型「%s」至少需要关联一个服务实例", label))
		} else {
			for _, id := range model.Upstreams {
				if !upIDs[id] {
					errors = append(errors, fmt.Sprintf("模型「%s」引用了不存在的服务实例：%s", label, id))
				}
			}
		}
		if model.UpstreamModel != "" && hasControl(model.UpstreamModel) {
			errors = append(errors, fmt.Sprintf("模型「%s」的上游模型名包含控制字符", label))
		}
		umKeys := make([]string, 0, len(model.UpstreamModels))
		for uid := range model.UpstreamModels {
			umKeys = append(umKeys, uid)
		}
		sort.Strings(umKeys)
		for _, uid := range umKeys {
			val := model.UpstreamModels[uid]
			if !upIDs[uid] {
				errors = append(errors, fmt.Sprintf("模型「%s」upstreamModels 引用了不存在的服务实例：%s", label, uid))
			} else if !contains(model.Upstreams, uid) {
				errors = append(errors, fmt.Sprintf("模型「%s」upstreamModels 引用的实例 %s 不在该模型的 upstreams 中", label, uid))
			}
			if len([]rune(val)) > 256 || hasControl(val) {
				errors = append(errors, fmt.Sprintf("模型「%s」upstreamModels[%s] 模型名无效（最长 256 字符且不能包含控制字符）", label, uid))
			}
		}
		if model.MaxQueue != nil {
			mq := *model.MaxQueue
			if math.IsNaN(mq) || math.IsInf(mq, 0) || mq != math.Trunc(mq) || mq < 0 || mq > 100000 {
				errors = append(errors, fmt.Sprintf("模型「%s」排队上限无效（应为 0-100000 的整数）", label))
			}
		}
		if model.MaxConcurrency != nil {
			mc := *model.MaxConcurrency
			if math.IsNaN(mc) || math.IsInf(mc, 0) || mc != math.Trunc(mc) || mc < 0 || mc > 100000 {
				errors = append(errors, fmt.Sprintf("模型「%s」最大并发 maxConcurrency 无效（应为 0-100000 的整数，0=不限）", label))
			}
		}
		if model.RequestTimeoutMs != nil {
			rt := *model.RequestTimeoutMs
			if math.IsNaN(rt) || math.IsInf(rt, 0) || rt != math.Trunc(rt) || rt < 0 || rt > 3600000 {
				errors = append(errors, fmt.Sprintf("模型「%s」请求超时 requestTimeoutMs 无效（应为 0-3600000 的整数，0=不限）", label))
			}
		}
		if model.IdleTimeoutMs != nil {
			it := *model.IdleTimeoutMs
			if math.IsNaN(it) || math.IsInf(it, 0) || it != math.Trunc(it) || it < 0 || it > 3600000 || (it > 0 && it < 1000) {
				errors = append(errors, fmt.Sprintf("模型「%s」上游空闲超时 idleTimeoutMs 无效（0=沿用全局，否则为 1000-3600000 的整数）", label))
			}
		}
		for _, rule := range model.RouteRules {
			for _, uid := range rule.Upstreams {
				if !upIDs[uid] {
					errors = append(errors, fmt.Sprintf("模型「%s」routeRules 引用了不存在的服务实例：%s", label, uid))
				} else if !contains(model.Upstreams, uid) {
					errors = append(errors, fmt.Sprintf("模型「%s」routeRules 引用的实例 %s 不在该模型的 upstreams 中", label, uid))
				}
			}
		}
		if model.WeightedRouting.Enabled || len(model.WeightedRouting.Weights) > 0 {
			wrKeys := make([]string, 0, len(model.WeightedRouting.Weights))
			for uid := range model.WeightedRouting.Weights {
				wrKeys = append(wrKeys, uid)
			}
			sort.Strings(wrKeys)
			for _, uid := range wrKeys {
				w := model.WeightedRouting.Weights[uid]
				if !contains(model.Upstreams, uid) {
					errors = append(errors, fmt.Sprintf("模型「%s」weightedRouting 引用了不在该模型 upstreams 中的实例：%s", label, uid))
					continue
				}
				if math.IsNaN(w) || math.IsInf(w, 0) || w != math.Trunc(w) || w < 1 || w > 1000000 {
					errors = append(errors, fmt.Sprintf("模型「%s」weightedRouting 权重无效（实例 %s 的权重应为 1-1000000 的整数）", label, uid))
				}
			}
			if model.WeightedRouting.Enabled {
				missing := make([]string, 0)
				for _, uid := range model.Upstreams {
					if _, ok := model.WeightedRouting.Weights[uid]; !ok {
						missing = append(missing, uid)
					}
				}
				if len(missing) > 0 {
					errors = append(errors, fmt.Sprintf("模型「%s」启用加权流量分配 weightedRouting 时必须为所有候选实例配置权重，缺少：%s", label, strings.Join(missing, "、")))
				}
			}
		}
		for listName, list := range map[string][]string{"allDayTokens": model.TokenSchedule.AllDayTokens, "offPeakTokens": model.TokenSchedule.OffPeakTokens} {
			if len(list) > 1000 {
				errors = append(errors, fmt.Sprintf("模型「%s」tokenSchedule.%s 最多支持 1000 项", label, listName))
			}
			for _, tok := range list {
				if strings.TrimSpace(tok) == "" || len([]rune(tok)) > 128 || hasControl(tok) || strings.TrimSpace(tok) != tok {
					errors = append(errors, fmt.Sprintf("模型「%s」tokenSchedule.%s 中的 Token 无效（最长 128 字符且不能包含控制字符）", label, listName))
				}
			}
		}
		for _, tok := range model.TokenSchedule.AllDayTokens {
			if contains(model.TokenSchedule.OffPeakTokens, tok) {
				errors = append(errors, fmt.Sprintf("模型「%s」tokenSchedule 中 Token「%s」不能同时出现在全时段与闲时列表中", label, tok))
			}
		}
	}
	// Fallback chain references, cycles and depth.
	byName := map[string]*ModelRoute{}
	for i := range cfg.Models {
		byName[cfg.Models[i].Name] = &cfg.Models[i]
	}
	for i := range cfg.Models {
		m := &cfg.Models[i]
		for _, fb := range m.FallbackModels {
			if fb == m.Name {
				errors = append(errors, fmt.Sprintf("模型「%s」的 fallbackModels 不能引用自身", m.Name))
			} else if !canonicalModels[fb] {
				errors = append(errors, fmt.Sprintf("模型「%s」的 fallbackModels 引用了不存在的模型：%s", m.Name, fb))
			}
		}
		visiting := map[string]bool{}
		var walk func(name string, depth int) bool
		walk = func(name string, depth int) bool {
			if depth > 16 {
				return true
			}
			if visiting[name] {
				return true
			}
			visiting[name] = true
			defer delete(visiting, name)
			route := byName[name]
			if route == nil {
				return false
			}
			for _, fb := range route.FallbackModels {
				if visiting[fb] || walk(fb, depth+1) {
					return true
				}
			}
			return false
		}
		if walk(m.Name, 0) {
			errors = append(errors, fmt.Sprintf("模型「%s」的 fallbackModels 存在循环或链路过深（最多 16 层）", m.Name))
		}
	}

	// 模型调用监听端口
	listenerPorts := map[float64]bool{}
	for _, l := range cfg.Listeners {
		label := fmt.Sprintf("监听端口 %s", util.FormatNumber(l.Port))
		if math.IsNaN(l.Port) || l.Port != math.Trunc(l.Port) || l.Port < 0 || l.Port > 65535 {
			errors = append(errors, fmt.Sprintf("监听端口无效：%s（应为 0-65535 的整数）", util.FormatNumber(l.Port)))
		} else {
			if listenerPorts[l.Port] {
				errors = append(errors, fmt.Sprintf("监听端口重复：%s", util.FormatNumber(l.Port)))
			}
			listenerPorts[l.Port] = true
		}
		if len([]rune(l.Host)) > 255 || hasControlOrSpace(l.Host) {
			errors = append(errors, label+"的监听地址无效")
		}
		for _, name := range l.Models {
			if !modelNames[name] {
				errors = append(errors, fmt.Sprintf("%s引用了不存在的模型：%s", label, name))
			}
		}
	}
	errors = append(errors, validateExtensions(cfg)...)
	return errors
}

func findDatasource(cfg *Config, id string) *Datasource {
	for i := range cfg.Datasources {
		if cfg.Datasources[i].ID == id {
			return &cfg.Datasources[i]
		}
	}
	return nil
}

func idOrEmpty(id string) string {
	if id == "" {
		return "(无 ID)"
	}
	return id
}

func ipOrEmpty(ip string) string {
	if ip == "" {
		return "(空)"
	}
	return ip
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// ---------------- 文件读写 ----------------

func ResolveDataDir(cliValue string) string {
	raw := cliValue
	if raw == "" {
		raw = os.Getenv("AIRU_DATA_DIR")
	}
	if raw == "" {
		home, _ := os.UserHomeDir()
		raw = filepath.Join(home, ".airu")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return raw
	}
	return abs
}

func ResolveConfigPath(dataDir, cliConfig string) string {
	raw := cliConfig
	if raw == "" {
		raw = os.Getenv("AIRU_CONFIG")
	}
	if raw == "" {
		raw = filepath.Join(dataDir, "config.json")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return raw
	}
	return abs
}

// LoadOrCreateConfig 读取配置；不存在则生成默认配置。
func LoadOrCreateConfig(configPath string) (*Config, bool, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			cfg := DefaultConfig()
			if err := SaveConfigAtomic(configPath, cfg); err != nil {
				return nil, false, err
			}
			return cfg, true, nil
		}
		return nil, false, fmt.Errorf("读取配置文件失败（%s）：%v", configPath, err)
	}
	cfg, err := ParseConfigJSONWithBase(data, filepath.Dir(configPath))
	if err != nil {
		if ce, ok := err.(*ConfigError); ok {
			return nil, false, fmt.Errorf("配置文件校验失败（%s）：\n - %s", configPath, strings.Join(ce.Errors, "\n - "))
		}
		return nil, false, fmt.Errorf("配置文件不是有效 JSON（%s）：%v", configPath, err)
	}
	return cfg, false, nil
}

// SaveConfigAtomic 原子落盘并备份旧文件为 .bak。
func SaveConfigAtomic(configPath string, cfg *Config) error {
	dir := filepath.Dir(configPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var data []byte
	var err error
	if secretbox.Enabled() {
		data, err = marshalSealedConfig(cfg)
	} else {
		data, err = json.MarshalIndent(cfg, "", "  ")
	}
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := fmt.Sprintf("%s.tmp-%d-%d", configPath, os.Getpid(), timeNowMillis())
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	writeErr := func() error {
		if _, err := f.Write(data); err != nil {
			return err
		}
		_ = f.Sync() // 某些文件系统不支持，忽略
		return nil
	}()
	closeErr := f.Close()
	if writeErr != nil {
		_ = os.Remove(tmp)
		return writeErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	if _, err := os.Stat(configPath); err == nil {
		if bak, err := os.ReadFile(configPath); err == nil {
			_ = os.WriteFile(configPath+".bak", bak, 0o600)
			_ = os.Chmod(configPath+".bak", 0o600)
		}
	}
	if err := os.Rename(tmp, configPath); err != nil {
		// Windows 下极少数场景 rename 无法覆盖，退化为先删后改名
		_ = os.Remove(configPath)
		if err2 := os.Rename(tmp, configPath); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	_ = os.Chmod(configPath, 0o600)
	return nil
}

func timeNowMillis() int64 {
	return time.Now().UnixMilli()
}

// ---------------- secret sealing helpers ----------------

func decryptSecretString(v any) (any, error) {
	str, ok := v.(string)
	if !ok || str == "" || !secretbox.IsEncrypted(str) {
		return v, nil
	}
	plain, err := secretbox.OpenString(str)
	if err != nil {
		return nil, err
	}
	return plain, nil
}

func decryptStringMap(m map[string]any) error {
	for k, v := range m {
		out, err := decryptSecretString(v)
		if err != nil {
			return err
		}
		m[k] = out
	}
	return nil
}

func decryptStringSlice(arr []any) error {
	for i, v := range arr {
		out, err := decryptSecretString(v)
		if err != nil {
			return err
		}
		arr[i] = out
	}
	return nil
}

func decryptConfigSecrets(raw any) error {
	root, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	if auth, ok := root["auth"].(map[string]any); ok {
		for _, k := range []string{"adminPassword", "superPassword"} {
			if v, exists := auth[k]; exists {
				out, err := decryptSecretString(v)
				if err != nil {
					return fmt.Errorf("config.auth.%s 解密失败：%v", k, err)
				}
				auth[k] = out
			}
		}
		if arr, ok := auth["users"].([]any); ok {
			for i, it := range arr {
				if um, ok := it.(map[string]any); ok {
					if v, exists := um["password"]; exists {
						out, err := decryptSecretString(v)
						if err != nil {
							return fmt.Errorf("config.auth.users[%d].password 解密失败：%v", i, err)
						}
						um["password"] = out
					}
				}
			}
		}
	}
	if bm, ok := root["billing"].(map[string]any); ok {
		if wm, ok := bm["webhook"].(map[string]any); ok {
			if v, exists := wm["secret"]; exists {
				out, err := decryptSecretString(v)
				if err != nil {
					return fmt.Errorf("config.billing.webhook.secret 解密失败：%v", err)
				}
				wm["secret"] = out
			}
			if hh, ok := wm["headers"].(map[string]any); ok {
				if err := decryptStringMap(hh); err != nil {
					return fmt.Errorf("config.billing.webhook.headers 解密失败：%v", err)
				}
			}
		}
	}
	if dm, ok := root["distributed"].(map[string]any); ok {
		if v, exists := dm["redisPassword"]; exists {
			out, err := decryptSecretString(v)
			if err != nil {
				return fmt.Errorf("config.distributed.redisPassword 解密失败：%v", err)
			}
			dm["redisPassword"] = out
		}
	}
	if om, ok := root["oidc"].(map[string]any); ok {
		if v, exists := om["clientSecret"]; exists {
			out, err := decryptSecretString(v)
			if err != nil {
				return fmt.Errorf("config.oidc.clientSecret 解密失败：%v", err)
			}
			om["clientSecret"] = out
		}
	}
	if lm, ok := root["ldap"].(map[string]any); ok {
		if v, exists := lm["bindPassword"]; exists {
			out, err := decryptSecretString(v)
			if err != nil {
				return fmt.Errorf("config.ldap.bindPassword 解密失败：%v", err)
			}
			lm["bindPassword"] = out
		}
	}
	if jm, ok := root["jwtAuth"].(map[string]any); ok {
		if v, exists := jm["hmacSecret"]; exists {
			out, err := decryptSecretString(v)
			if err != nil {
				return fmt.Errorf("config.jwtAuth.hmacSecret 解密失败：%v", err)
			}
			jm["hmacSecret"] = out
		}
	}
	if arr, ok := root["upstreams"].([]any); ok {
		for i, it := range arr {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			if v, exists := m["apiKey"]; exists {
				out, err := decryptSecretString(v)
				if err != nil {
					return fmt.Errorf("config.upstreams[%d].apiKey 解密失败：%v", i, err)
				}
				m["apiKey"] = out
			}
			if hm, ok := m["headers"].(map[string]any); ok {
				if err := decryptStringMap(hm); err != nil {
					return fmt.Errorf("config.upstreams[%d].headers 解密失败：%v", i, err)
				}
			}
			if qm, ok := m["query"].(map[string]any); ok {
				if err := decryptStringMap(qm); err != nil {
					return fmt.Errorf("config.upstreams[%d].query 解密失败：%v", i, err)
				}
			}
			if om, ok := m["oauth"].(map[string]any); ok {
				if v, exists := om["clientSecret"]; exists {
					out, err := decryptSecretString(v)
					if err != nil {
						return fmt.Errorf("config.upstreams[%d].oauth.clientSecret 解密失败：%v", i, err)
					}
					om["clientSecret"] = out
				}
				if em, ok := om["extraParams"].(map[string]any); ok {
					if err := decryptStringMap(em); err != nil {
						return fmt.Errorf("config.upstreams[%d].oauth.extraParams 解密失败：%v", i, err)
					}
				}
			}
			if am, ok := m["awsSigV4"].(map[string]any); ok {
				for _, k := range []string{"secretKey", "accessKey", "sessionToken"} {
					if v, exists := am[k]; exists {
						out, err := decryptSecretString(v)
						if err != nil {
							return fmt.Errorf("config.upstreams[%d].awsSigV4.%s 解密失败：%v", i, k, err)
						}
						am[k] = out
					}
				}
			}
		}
	}
	if arr, ok := root["datasources"].([]any); ok {
		for i, it := range arr {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			for _, k := range []string{"token", "password"} {
				if v, exists := m[k]; exists {
					out, err := decryptSecretString(v)
					if err != nil {
						return fmt.Errorf("config.datasources[%d].%s 解密失败：%v", i, k, err)
					}
					m[k] = out
				}
			}
		}
	}
	if hm, ok := root["hooks"].(map[string]any); ok {
		for _, target := range []string{"preRequest", "postResponse"} {
			if tm, ok := hm[target].(map[string]any); ok {
				if hh, ok := tm["headers"].(map[string]any); ok {
					if err := decryptStringMap(hh); err != nil {
						return fmt.Errorf("config.hooks.%s.headers 解密失败：%v", target, err)
					}
				}
			}
		}
	}
	if cm, ok := root["cache"].(map[string]any); ok {
		if v, exists := cm["redisPassword"]; exists {
			out, err := decryptSecretString(v)
			if err != nil {
				return fmt.Errorf("config.cache.redisPassword 解密失败：%v", err)
			}
			cm["redisPassword"] = out
		}
		if sm, ok := cm["semantic"].(map[string]any); ok {
			if v, exists := sm["embeddingApiKey"]; exists {
				out, err := decryptSecretString(v)
				if err != nil {
					return fmt.Errorf("config.cache.semantic.embeddingApiKey 解密失败：%v", err)
				}
				sm["embeddingApiKey"] = out
			}
			if arr, ok := sm["embeddingProviders"].([]any); ok {
				for i, it := range arr {
					if pm, ok := it.(map[string]any); ok {
						if v, exists := pm["apiKey"]; exists {
							out, err := decryptSecretString(v)
							if err != nil {
								return fmt.Errorf("config.cache.semantic.embeddingProviders[%d].apiKey 解密失败：%v", i, err)
							}
							pm["apiKey"] = out
						}
					}
				}
			}
			if rm, ok := sm["rerank"].(map[string]any); ok {
				if v, exists := rm["apiKey"]; exists {
					out, err := decryptSecretString(v)
					if err != nil {
						return fmt.Errorf("config.cache.semantic.rerank.apiKey 解密失败：%v", err)
					}
					rm["apiKey"] = out
				}
				if hh, ok := rm["headers"].(map[string]any); ok {
					if err := decryptStringMap(hh); err != nil {
						return fmt.Errorf("config.cache.semantic.rerank.headers 解密失败：%v", err)
					}
				}
			}
		}
	}
	if gm, ok := root["guardrails"].(map[string]any); ok {
		if mm, ok := gm["moderation"].(map[string]any); ok {
			if v, exists := mm["apiKey"]; exists {
				out, err := decryptSecretString(v)
				if err != nil {
					return fmt.Errorf("config.guardrails.moderation.apiKey 解密失败：%v", err)
				}
				mm["apiKey"] = out
			}
			if hh, ok := mm["headers"].(map[string]any); ok {
				if err := decryptStringMap(hh); err != nil {
					return fmt.Errorf("config.guardrails.moderation.headers 解密失败：%v", err)
				}
			}
		}
	}
	if vm, ok := root["vip"].(map[string]any); ok {
		if arr, ok := vm["tokens"].([]any); ok {
			if err := decryptStringSlice(arr); err != nil {
				return fmt.Errorf("config.vip.tokens 解密失败：%v", err)
			}
		}
	}
	if obm, ok := root["observability"].(map[string]any); ok {
		if tm, ok := obm["tracing"].(map[string]any); ok {
			if hh, ok := tm["headers"].(map[string]any); ok {
				if err := decryptStringMap(hh); err != nil {
					return fmt.Errorf("config.observability.tracing.headers 解密失败：%v", err)
				}
			}
		}
		if am, ok := obm["audit"].(map[string]any); ok {
			if sm, ok := am["ship"].(map[string]any); ok {
				if hh, ok := sm["headers"].(map[string]any); ok {
					if err := decryptStringMap(hh); err != nil {
						return fmt.Errorf("config.observability.audit.ship.headers 解密失败：%v", err)
					}
				}
			}
		}
	}
	return nil
}

func sealMapValues(m map[string]any) error {
	for k, v := range m {
		str, ok := v.(string)
		if !ok || str == "" || secretbox.IsEncrypted(str) {
			continue
		}
		sealed, err := secretbox.SealString(str)
		if err != nil {
			return err
		}
		m[k] = sealed
	}
	return nil
}

func sealStringSlice(arr []any) error {
	for i, v := range arr {
		str, ok := v.(string)
		if !ok || str == "" || secretbox.IsEncrypted(str) {
			continue
		}
		sealed, err := secretbox.SealString(str)
		if err != nil {
			return err
		}
		arr[i] = sealed
	}
	return nil
}

func sealSecretKey(m map[string]any, key string) error {
	str, ok := m[key].(string)
	if !ok || str == "" || secretbox.IsEncrypted(str) {
		return nil
	}
	sealed, err := secretbox.SealString(str)
	if err != nil {
		return err
	}
	m[key] = sealed
	return nil
}

func sealConfigMap(root map[string]any) error {
	if auth, ok := root["auth"].(map[string]any); ok {
		for _, k := range []string{"adminPassword", "superPassword"} {
			if err := sealSecretKey(auth, k); err != nil {
				return err
			}
		}
		if arr, ok := auth["users"].([]any); ok {
			for _, it := range arr {
				if um, ok := it.(map[string]any); ok {
					if err := sealSecretKey(um, "password"); err != nil {
						return err
					}
				}
			}
		}
	}
	if bm, ok := root["billing"].(map[string]any); ok {
		if wm, ok := bm["webhook"].(map[string]any); ok {
			if err := sealSecretKey(wm, "secret"); err != nil {
				return err
			}
			if hh, ok := wm["headers"].(map[string]any); ok {
				if err := sealMapValues(hh); err != nil {
					return err
				}
			}
		}
	}
	if dm, ok := root["distributed"].(map[string]any); ok {
		if err := sealSecretKey(dm, "redisPassword"); err != nil {
			return err
		}
	}
	if om, ok := root["oidc"].(map[string]any); ok {
		if err := sealSecretKey(om, "clientSecret"); err != nil {
			return err
		}
	}
	if lm, ok := root["ldap"].(map[string]any); ok {
		if err := sealSecretKey(lm, "bindPassword"); err != nil {
			return err
		}
	}
	if jm, ok := root["jwtAuth"].(map[string]any); ok {
		if err := sealSecretKey(jm, "hmacSecret"); err != nil {
			return err
		}
	}
	if arr, ok := root["upstreams"].([]any); ok {
		for _, it := range arr {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			if err := sealSecretKey(m, "apiKey"); err != nil {
				return err
			}
			if hm, ok := m["headers"].(map[string]any); ok {
				if err := sealMapValues(hm); err != nil {
					return err
				}
			}
			if qm, ok := m["query"].(map[string]any); ok {
				if err := sealMapValues(qm); err != nil {
					return err
				}
			}
			if om, ok := m["oauth"].(map[string]any); ok {
				if err := sealSecretKey(om, "clientSecret"); err != nil {
					return err
				}
				if em, ok := om["extraParams"].(map[string]any); ok {
					if err := sealMapValues(em); err != nil {
						return err
					}
				}
			}
			if am, ok := m["awsSigV4"].(map[string]any); ok {
				for _, k := range []string{"secretKey", "accessKey", "sessionToken"} {
					if err := sealSecretKey(am, k); err != nil {
						return err
					}
				}
			}
		}
	}
	if arr, ok := root["datasources"].([]any); ok {
		for _, it := range arr {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			for _, k := range []string{"token", "password"} {
				if err := sealSecretKey(m, k); err != nil {
					return err
				}
			}
		}
	}
	if hm, ok := root["hooks"].(map[string]any); ok {
		for _, target := range []string{"preRequest", "postResponse"} {
			if tm, ok := hm[target].(map[string]any); ok {
				if hh, ok := tm["headers"].(map[string]any); ok {
					if err := sealMapValues(hh); err != nil {
						return err
					}
				}
			}
		}
	}
	if cm, ok := root["cache"].(map[string]any); ok {
		if err := sealSecretKey(cm, "redisPassword"); err != nil {
			return err
		}
		if sm, ok := cm["semantic"].(map[string]any); ok {
			if err := sealSecretKey(sm, "embeddingApiKey"); err != nil {
				return err
			}
			if arr, ok := sm["embeddingProviders"].([]any); ok {
				for _, it := range arr {
					if pm, ok := it.(map[string]any); ok {
						if err := sealSecretKey(pm, "apiKey"); err != nil {
							return err
						}
					}
				}
			}
			if rm, ok := sm["rerank"].(map[string]any); ok {
				if err := sealSecretKey(rm, "apiKey"); err != nil {
					return err
				}
				if hh, ok := rm["headers"].(map[string]any); ok {
					if err := sealMapValues(hh); err != nil {
						return err
					}
				}
			}
		}
	}
	if gm, ok := root["guardrails"].(map[string]any); ok {
		if mm, ok := gm["moderation"].(map[string]any); ok {
			if err := sealSecretKey(mm, "apiKey"); err != nil {
				return err
			}
			if hh, ok := mm["headers"].(map[string]any); ok {
				if err := sealMapValues(hh); err != nil {
					return err
				}
			}
		}
	}
	if vm, ok := root["vip"].(map[string]any); ok {
		if arr, ok := vm["tokens"].([]any); ok {
			if err := sealStringSlice(arr); err != nil {
				return err
			}
		}
	}
	if obm, ok := root["observability"].(map[string]any); ok {
		if tm, ok := obm["tracing"].(map[string]any); ok {
			if hh, ok := tm["headers"].(map[string]any); ok {
				if err := sealMapValues(hh); err != nil {
					return err
				}
			}
		}
		if am, ok := obm["audit"].(map[string]any); ok {
			if sm, ok := am["ship"].(map[string]any); ok {
				if hh, ok := sm["headers"].(map[string]any); ok {
					if err := sealMapValues(hh); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func marshalSealedConfig(cfg *Config) ([]byte, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if err := sealConfigMap(m); err != nil {
		return nil, err
	}
	return json.MarshalIndent(m, "", "  ")
}

func normalizeOrganizations(raw any) []OrganizationConfig {
	out := []OrganizationConfig{}
	if raw == nil {
		return out
	}
	arr, ok := raw.([]any)
	if !ok {
		return out
	}
	seen := map[string]bool{}
	for _, item := range arr {
		m, ok := isMap(item)
		if !ok {
			continue
		}
		name := trimmed(m["name"])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, OrganizationConfig{
			Name: name, DailyBudgetUsd: numOr(m["dailyBudgetUsd"], 0), MonthlyBudgetUsd: numOr(m["monthlyBudgetUsd"], 0),
			RateLimit: normalizeOrgRateLimit(m["rateLimit"]),
		})
	}
	return out
}
