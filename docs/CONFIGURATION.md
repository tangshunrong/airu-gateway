# Configuration Reference

[English](CONFIGURATION.md) | [简体中文](zh/CONFIGURATION.md)

Airu uses a single JSON configuration file (default `<dataDir>/config.json`). With the exception of a few items that require a restart, such as `cluster`, all fields can be hot-updated via `PUT /api/config` or the embedded dashboard (atomic write to disk + `.bak` backup + rollback on validation failure).

- Full examples: [configs/airu.example.json](../configs/airu.example.json), [configs/minimal.json](../configs/minimal.json)
- JSON Schema (draft 2020-12): [docs/config.schema.json](config.schema.json)
- The field names `npu*` and `vllm*` are historical names and are actually vendor-agnostic: `npu*` refers to generic accelerator metrics (by default querying the `accelerator_*` templates, custom PromQL supported); `vllmMode` defaults to `off` and only enables vLLM engine metric adaptation when explicitly set to `auto/direct/prom`.

## Top-Level Structure

| Field | Description |
|---|---|
| `version` | Config version, currently `1` (backward-compatible field additions do not bump the version, see [CONFIG_MIGRATION.md](CONFIG_MIGRATION.md)) |
| `auth` (optional) | Default login username/password (`adminUser/adminPassword/superUser/superPassword`); password fields are masked when returned by the HTTP API, and the server retains the real values when saving; startup prints a security warning if plaintext passwords are present |
| `scheduler` | Scheduling weights, full-scale values, overload thresholds, retries and cooldowns |
| `collector` | Direct `/metrics` and Prometheus collection intervals/timeouts/staleness time |
| `proxy` | Request body limit, connect/idle timeouts, max connections per instance |
| `logging` | Ring buffer logs, console format/level, access log separation |
| `watchdog` | Process memory / event loop lag watchdog |
| `affinity` | SSE / multi-turn session affinity |
| `dynamicPool` | Dynamic connection pool (per-machine scaling, queuing, overload admission throttling) |
| `rateLimit` | RPM/TPM/concurrency/daily/monthly quotas and per-request token caps |
| `report` | Peak report sampling and retention policy |
| `ipBlock` | IP range blocking (silent disconnect) |
| `lowPriorityIps` | Low-priority IP ranges (queued later) |
| `vip` | VIP token priority admission and guaranteed normal capacity |
| `observability` | `/metrics`, OTLP traces, audit logs and external shipping (Webhook / Syslog) |
| `apiKeys` | Gateway API key inference validation and upstream forwarding switch |
| `timeSchedule` | Weekly busy/off-peak schedule for API keys with off-peak-only models (`enabled`, `timezone`, `mode`, `windows`), see below |
| `cluster` | Multi-replica control plane peer sync, Redis lease-based leader election |
| `cors` | Optional CORS middleware (disabled by default) |
| `cache` | Optional response cache (memory / disk persistence / Redis shared / SSE stream cache, disabled by default) |
| `hooks` | External HTTP policy hooks (pre-request allow/block/rewrite, post-response check/rewrite for non-streaming) |
| `guardrails` | Built-in guardrails (PII redaction, prompt injection detection, custom block regexes, prompt length cap) |
| `teams` | Teams/projects and their daily/monthly budgets (used with the API key `team` field and billing export) |
| `securityHeaders` | Browser security response headers (CSP / X-Frame-Options / Referrer-Policy, etc., enabled by default) |
| `sso` | Trusted reverse proxy header SSO (works with oauth2-proxy/Authentik etc. for OIDC/LDAP/MFA) |
| `oidc` | Native OIDC authorization code + PKCE login (JWKS/id_token validation, group-to-role mapping, org claim) |
| `ldap` | LDAP/AD login (service account bind + user search + user bind, group mapping, StartTLS/LDAPS) |
| `jwtAuth` | Stateless JWT/OIDC Bearer validation for inference endpoints `/v1/*` (JWKS or HMAC; model/team/org claims; `jwksRefreshSec` controls periodic JWKS refresh, 30–86400, default 300) |
| `distributed` | Multi-replica Redis-shared rate limit/quota/budget state (`backend: redis`, failure open/closed configurable) |
| `billing` | Usage ledger, monthly invoice settlement (JSON/CSV/HTML), external reconciliation and billing webhook |
| `organizations` | Organization hierarchy (teams belong to orgs, org daily/monthly budgets, org-level rate limits, tenant admin isolation) |
| `encryption` | Optional field-level encryption at rest (local AES-256-GCM master key ring / Vault KV / Vault Transit / AWS KMS) |
| `modelDiscovery` | Auto-discovery of upstream `/v1/models`: periodic probing, exposing discovered models via `/v1/models`, optional auto-routing, see below |
| `mfaPolicy` | Enforced MFA policy: `{enforce, roles:[...]}`; when a matching role has no MFA bound, after login it may only access authentication and the read-only overview until bound, see Identity System |
| `listeners` | List of model-serving listen ports |
| `datasources` | Prometheus / metrics data sources |
| `upstreams` | OpenAI-compatible inference service instances (vLLM / SGLang / TGI / Ollama / cloud OpenAI-compatible APIs, etc.) |
| `models` | Model routing |

## Scheduling `scheduler`

| Field | Default | Description |
|---|---|---|
| `weights.kvCache/waiting/running/npuUtil/npuHbm/npuTemp/inflight` | 1.0 / 1.0 / 0.4 / 0.5 / 0.4 / 0.3 / 1.0 | Sub-item weights (0–100) |
| `weights.queue` | 0.8 | Gateway dynamic pool pressure weight: `(active + queued) / (concurrency limit + queued)`; the fuller the concurrency slots are or the longer the queue, the higher the load score, so new requests prefer idle instances |
| `weights.prefixCache` | 0.15 | Engine prefix cache hit rate weight: `(1 - hit rate/100)` is added to the load score; not penalized when the metric is absent |
| `fullScale.waiting/running` | 4 / 32 | **Per machine** full-scale values (multiplied by machine count when evaluating an instance) |
| `thresholds.kvCache/npuUtil/npuHbm/npuTemp` | 90 / 95 / 95 / 90 | Percentage/temperature overload thresholds (% / °C) |
| `thresholds.waiting` | 2 | **Per machine** engine waiting overload threshold (integer; actual threshold = value × machine count); does not apply to backends without engine waiting metrics |
| `tempWarn` | 80 | Temperature penalty starting point (°C) |
| `inflightTokenCapacity` | 131072 | **Per machine** in-flight token normalization capacity (× machine count) |
| `longContextThreshold` | 16000 | Threshold for forcing long-context routing to the lowest KV (tokens, 0 = disabled) |
| `maxAttempts` | 2 | Max attempts (including the first, 1–8) |
| `retryOnStatuses` | [502,503,504] | Status codes to auto-retry before the first byte (400–599) |
| `failureCooldownMs` | 3000 | Failure cooldown time (ms) |
| `prefixCache` | off | Soft prefix cache affinity config, see table below |
| `smartRouting` | off | Latency/cost/SLO-aware scoring and error-rate outlier ejection, see table below |
| `hedging` | off | Same-request hedging: for non-streaming requests, when the first candidate takes longer than `delayMs` to complete, request the next candidate in parallel; the first to succeed is returned, see table below |

### Prefix Cache Affinity `scheduler.prefixCache`

Disabled by default. When enabled, it remembers the most recently selected healthy instance by prompt prefix hash and grants a load score reduction when the same prefix hits again during route selection (soft preference, not a hard binding):

| Field | Default | Description |
|---|---|---|
| `enabled` | false | Whether prefix cache affinity routing is enabled |
| `weight` | 0.5 | Affinity bonus weight (0–10): the preferred instance's load score is reduced by this value before comparison when the prefix hits |
| `ttlMs` | 600000 | Prefix mapping TTL (1000–86400000 ms) |
| `maxEntries` | 20000 | Max prefix mapping entries (LRU, 100–1000000) |
| `prefixChars` | 1024 | Take the first N characters of system/instructions/tools + message content to compute SHA-256 (32–32768) |
| `minChars` | 128 | Prefix affinity is not enabled when the prompt prefix is shorter than this, preventing short prompts from sticking traffic to a single instance (16–32768, must not exceed `prefixChars`) |

Constraints: the bonus applies only to candidate instances that are not overloaded and not cooling down; hard session affinity (`affinity`) still takes priority over prefix affinity; the preferred instance automatically yields when it is overloaded/cooling down or the whole pool is overloaded. The "prefix cache hit rate" metric (`prefixCacheHit`, 0–100) preferentially parses `vllm:gpu_prefix_cache_hit_rate` / `vllm:prefix_cache_hit_rate` (ratio) or the `prefix_cache_queries`/`prefix_cache_hits` counters from direct vLLM `/metrics`; it can also be queried via the data source `queries.vllmPrefixCache`; it only participates in scoring when the scheduling weight `weights.prefixCache > 0` and the metric is fresh.

## Collector `collector`

| Field | Default | Description |
|---|---|---|
| `directIntervalMs` / `directTimeoutMs` | 1000 / 2000 | Direct engine `/metrics` collection interval and timeout (ms) |
| `promIntervalMs` / `promQueryTimeoutMs` | 2500 / 3000 | Prometheus metric collection interval and per-query timeout (ms) |
| `staleAfterMs` | 10000 | Metric staleness time; after expiry, scheduling treats them as missing |

## Proxy `proxy`

| Field | Default | Description |
|---|---|---|
| `maxBodyBytes` | 16777216 (16MB) | Single request body limit; exceeding it returns 413 `request_too_large` |
| `connectTimeoutMs` | 3000 | Upstream TCP connect timeout (ms) |
| `upstreamIdleTimeoutMs` | 600000 | Upstream response idle timeout (ms, 0 = no timeout) |
| `maxSocketsPerHost` | 500 | Max connections per instance (followed when dynamic pool `maxConcurrency: 0`) |

## Logging `logging`

| Field | Default | Description |
|---|---|---|
| `ringSize` | 3000 | In-memory ring log entries (100–100000) |
| `stdout` | true | Whether to output to the console |
| `flushIntervalMs` | 200 | SSE live log batch push interval (ms) |
| `maxStreamClients` | 20 | Max concurrent clients for log SSE (1–200) |
| `format` | `text` | Console format: `text` (human-readable, with local time/IP prefix) or `json` (one JSON per line, with structured fields `id/ts/level/type/text/...`) |
| `level` | `info` | Minimum level entering the ring buffer/console/SSE: `debug` / `info` / `warn` / `error` |
| `accessLog` | true | Whether to output route/done/retry access records to the main log (ring buffer, console, SSE) |
| `accessFile` | `""` | Optional, a relative filename under the data directory (e.g. `access.jsonl`); access records are additionally appended as JSONL, rotated to `.1` when exceeding 50MB. For clean separation set `accessLog: false` + `accessFile: "access.jsonl"` |

## Watchdog `watchdog`

| Field | Default | Description |
|---|---|---|
| `intervalMs` | 2000 | Health check interval (ms) |
| `maxRssMb` | 2048 | Process RSS warning/restart limit (MB, 0 = disabled) |
| `eventLoopLagWarnMs` | 1500 | Scheduling loop lag warning threshold (ms) |
| `unhealthyThreshold` | 3 | Number of consecutive anomalies before being judged unhealthy |

## Session Affinity `affinity`

| Field | Default | Description |
|---|---|---|
| `enabled` | true | Whether session affinity is enabled (the same session prefers the same instance) |
| `ttlMs` | 1800000 | Affinity mapping TTL (ms) |
| `maxEntries` | 20000 | Max affinity table entries |
| `headers` | `x-session-id`, `x-conversation-id`, `x-chat-id`, `x-session-affinity` | Request headers to extract the session ID from (in order) |
| `bodyFields` | `session_id`, `conversation_id`, `chat_id`, `sessionId`, `conversationId`, `chatId`, `thread_id`, `threadId`, `metadata.session_id`, `metadata.conversation_id` | Request body fields to extract the session ID from (supports `metadata.x` dot paths) |
| `contentHash` | true | When there is no explicit session ID, generate the affinity key from a fingerprint of model + system + first user message content |
| `streamOnly` | false | When true, affinity is only enabled for streaming requests |

## Dynamic Connection Pool `dynamicPool`

| Field | Default | Description |
|---|---|---|
| `enabled` | true | Whether in-flight concurrency limiting and queuing are enabled |
| `perMachine` | true | Per-machine dimension: the concurrency/queue values below are per-machine values, actually × the instance's machine count |
| `minConcurrency` | 4 | Per-machine concurrency lower bound |
| `maxConcurrency` | 0 | Per-machine concurrency upper bound; 0 = follow `proxy.maxSocketsPerHost` (not multiplied by machine count) |
| `initialConcurrency` | 0 | Per-machine initial limit; 0 = start from the maximum |
| `overloadConcurrency` | 1 | Per-machine overload/cooldown concurrency limit (0 = fully pause admission); must not exceed `minConcurrency` |
| `decreaseFactor` | 0.5 | Failure decrease factor (0.1–0.99) |
| `recoveryIntervalMs` | 2000 | Recovery interval (ms) |
| `recoveryStep` | 0 | Per-machine recovery step; 0 = automatically take 10% of the effective max limit |
| `queueTimeoutMs` | 30000 | Queue timeout (0 = no timeout); on timeout returns 504 `pool_queue_timeout` |
| `maxQueue` | 2000 | Max queue size per priority queue per machine (× machine count); 0 = no queuing |
| `metricPressure` | true | Whether to shrink linearly with metric pressure |
| `pressureStart` | 0.6 | Pressure start ratio (0–0.95) |

**Scaling by machine count**: machine count resolution order: `upstreams[].machineCount` → distinct host count of `monitor.npuTarget` → 1. Example: 30 per-machine concurrency across 8 instances = 240, across 4 instances = 120.

**Overload admission throttling**: engine `waiting > thresholds.waiting × machine count` → judged overloaded; dynamic pool concurrency drops to `overloadConcurrency × machine count` and excess requests enter the queue; it recovers after waiting falls back. This mechanism does not apply when engine metrics are absent.

## Rate Limiting `rateLimit`

| Field | Default | Description |
|---|---|---|
| `enabled` | true | Master switch; a limit of 0 below means unlimited |
| `keyHeaders` | `authorization`, `x-api-key`, `x-user-id` | Request headers used to identify the caller's key (matched in order, case-insensitive) |
| `keyFallbackToIp` | true | Count by client IP when none of the headers are present |
| `windowMs` | 60000 | RPM/TPM sliding window (ms, 1000–3600000) |
| `rpmPerKey` / `rpmGlobal` | 0 / 0 | Per-key / global requests per window limit |
| `tpmPerKey` / `tpmGlobal` | 0 / 0 | Per-key / global tokens per window limit |
| `concurrencyPerKey` / `concurrencyGlobal` | 0 / 0 | Per-key / global concurrency limit |
| `maxPromptTokens` / `maxOutputTokens` | 0 / 0 | Per-request input token estimate limit / cap on the request's declared `max_tokens` (returns 400 when exceeded) |
| `dailyRequestsPerKey` / `dailyRequestsGlobal` | 0 / 0 | Daily request quota (resets across days) |
| `dailyTokensPerKey` / `dailyTokensGlobal` | 0 / 0 | Daily token quota |
| `monthlyRequestsPerKey` / `monthlyRequestsGlobal` | 0 / 0 | Monthly request quota |
| `monthlyTokensPerKey` / `monthlyTokensGlobal` | 0 / 0 | Monthly token quota |

Daily/monthly quotas are persisted in `<dataDir>/quota-state.json`; VIPs can bypass rate limits/quotas (see `vip`).

## Peak Report `report`

| Field | Default | Description |
|---|---|---|
| `enabled` | true | Whether peak recording and reporting are enabled |
| `sampleIntervalMs` | 5000 | Sampling interval (ms, 1000–60000) |
| `historyHours` | 24 | Minute-level history retention (hours, 1–168), used to backfill historical reports |
| `maxSessions` | 20 | Max report sessions retained (5–200) |
| `maxSessionHours` | 12 | Max duration of a single recording (hours, 1–72) |
| `autoPeakEnabled` | false | Whether to automatically start/stop recording by time window |
| `autoPeakWindows` | [] | Array of automatic peak windows, format `"HH:MM-HH:MM"` (supports crossing midnight) |

## IP Blocking `ipBlock` / Low Priority `lowPriorityIps`

| Field | Default | Description |
|---|---|---|
| `ipBlock.enabled` | true | Whether IP blocking is enabled |
| `ipBlock.rules` | [] | Rule array (up to 1000), supporting single IP, CIDR, `a.b.c.1-20`/`a.b.c.1-a.b.c.20` ranges; on match the connection is dropped directly without returning an HTTP response |
| `lowPriorityIps.enabled` | true | Whether low-priority IP ranges are enabled |
| `lowPriorityIps.rules` | [] | Same format as above (up to 1000); requests from matching IPs are queued after normal/VIP requests, and VIP requests are not downgraded |

## VIP `vip`

| Field | Default | Description |
|---|---|---|
| `enabled` | true | Whether VIP priority admission is enabled |
| `tokens` | [] | VIP token list (up to 10000), matched against headers such as `Authorization: Bearer` / `x-api-key` |
| `bypassRateLimit` | true | VIP requests skip RPM/TPM/concurrency/daily/monthly quotas and do not consume normal users' quota |
| `bypassTokenCaps` | true | VIP requests skip per-request input/output token caps |
| `poolPriority` | true | VIP requests are admitted first when queued in the dynamic connection pool |
| `poolReserve` | 2 | Concurrency slots reserved per instance for VIP (0–1000); when there are no VIPs, all capacity belongs to normal users |

## Data Sources `datasources`

| Field | Default | Description |
|---|---|---|
| `id` / `name` / `url` | — | Identifier, display name, and Prometheus base URL |
| `timeoutMs` | 3000 | Query timeout (ms) |
| `auth` | `none` | Auth method: `none` / `bearer` / `basic` |
| `token` / `username` / `password` | `""` | Bearer token or Basic credentials (masked by role on the HTTP config API) |
| `insecure` | false | Whether to skip Prometheus TLS certificate verification |
| `hostHeader` / `hosts` | `""` / `{}` | Custom Host header / hostname→IP mapping (`{"prom.example.com":"10.0.0.5"}`) |
| `chipLabel` | `""` | Accelerator card label name (determined by the monitoring system, e.g. `id` / `gpu` / `chip`; leave empty for node-level metrics) |
| `queries.npuUtil/npuHbm/npuTemp/vllmRunning/vllmWaiting/vllmKvCache/vllmPrefixCache` | built-in generic templates | PromQL templates supporting `{target}`/`{chips}`; leave empty to skip collecting that item. The default accelerator example metrics are `accelerator_*`; replace them according to your actual exporter; engine metrics (including the optional prefix cache hit rate `vllmPrefixCache`) are an optional adaptation |

### Smart Routing `scheduler.smartRouting`

| Field | Default | Description |
|---|---|---|
| `latencyWeight` | 0 | Latency-aware weight (0–100, 0 = disabled): each instance's historical average request duration is normalized against the max duration among candidates and added to the load score (successful request durations accumulated over a sliding window) |
| `costWeight` | 0 | Cost-aware weight (0–100, 0 = disabled): estimate request cost from `upstreams[].inputCostPer1M/outputCostPer1M` (input uses estimated prompt tokens, output estimated at 256 tokens), normalized relative to the maximum cost and added to the load score |
| `outlierEnabled` | false | Whether to enable error-rate-based outlier instance ejection; once enabled, a single failure no longer immediately cools down per `failureCooldownMs`, but is decided by a sliding window |
| `outlierWindow` | 20 | Sliding window request count (2–1000) |
| `outlierMinRequests` | 5 | Minimum samples in the window before judging (1–1000) |
| `outlierErrorRate` | 50 | Cool down the instance when the error rate reaches this percentage (1–100) |
| `outlierCooldownMs` | 30000 | Outlier ejection cooldown (100–3600000 ms) |
| `sloWeight` | 0 | Latency SLO penalty weight (0–100, 0 = disabled): for instances with `latencySloMs` configured whose average duration exceeds it, deduct `sloWeight × clamp(avg/SLO - 1, 0, 1)` |
| `sloAutoWeight` | false | Latency SLO auto weight: once samples ≥ `sloMinSamples`, dynamically scale the instance weight by `1/(avg/SLO)` (clamped to 0.25–2x), with no manual tuning needed |
| `sloMinSamples` | 5 | 1–10000; minimum duration samples required before computing the SLO auto weight/penalty |

### Same-Request Hedging `scheduler.hedging`

| Field | Default | Description |
|---|---|---|
| `enabled` | false | Whether hedging is enabled |
| `delayMs` | 500 | 1–60000; how many milliseconds after the primary request is sent before launching a hedge request |
| `maxParallel` | 2 | 2–4; maximum parallel candidates for the same request |

Only applies to non-streaming requests; automatically skipped when the response cache key is non-empty (cache hit path), when `hooks.postResponse` is enabled, or when output-side moderation is enabled. Candidates are sorted by scheduling score; after the primary candidate is sent, one hedge candidate is launched every `delayMs`; the first successful result (`kind=done` and not an upstream error) is returned, and the remaining requests are canceled, releasing connections, concurrency and rate-limit slots; the winning response carries `X-Gateway-Hedge: true`.

## Service Instances `upstreams`

| Field | Default | Description |
|---|---|---|
| `id` / `name` / `baseUrl` | — | Identifier (`[A-Za-z0-9_-]{1,64}`), name, OpenAI-compatible base URL |
| `enabled` / `weight` | true / 1 | Enable/disable and scheduling weight (0.1–10) |
| `apiKey` | `""` | Static upstream key (sent per `apiKeyHeader` / `apiKeyPrefix`); when empty, client credentials are passed through (gateway-issued keys are stripped by default, see `apiKeys.forwardClientKey`) |
| `apiKeyHeader` / `apiKeyPrefix` | `Authorization` / `"Bearer "` | Credential header and prefix; set `apiKeyPrefix: ""` to send a bare key (e.g. `x-api-key`) |
| `headers` | `{}` | Custom upstream request headers (empty values ignored) |
| `query` | `{}` | Query parameters appended to every upstream request (up to 32), e.g. `{"api-version":"2024-10-21"}` (Azure OpenAI compatible) |
| `hostHeader` / `sni` | `""` | Upstream Host/VHost header and TLS SNI |
| `tlsInsecureSkipVerify` / `tlsMaxVersion` | false / `""` | Disable certificate verification only for a specific self-signed upstream / restrict TLS to `1.2` or `1.3`; other upstreams keep strict verification |
| `tlsCaFile` | `""` | Custom CA PEM file (strictly verifies this upstream's certificate) |
| `tlsClientCertFile` / `tlsClientKeyFile` | `""` | mTLS client certificate/key files, must be configured as a pair; config validation loads and verifies them |
| `oauth` | off | OAuth2 `client_credentials` config, see table below; once enabled, sends `Authorization: Bearer <access_token>` to the upstream by default and caches the token |
| `awsSigV4` | off | AWS Signature Version 4 signing (`region/service/accessKey/secretKey/sessionToken`); once enabled, overrides static/OAuth/tenant Authorization |
| `machineCount` | 0 | Optional machine count (1–1000); 0 = auto: distinct host count of `monitor.npuTarget` → 1 |
| `inputCostPer1M` / `outputCostPer1M` | 0 | Upstream cost for this instance (USD/1M tokens), used by `scheduler.smartRouting.costWeight` cost-aware routing |
| `maxRpm` / `maxTpm` / `maxConcurrency` | 0 | Per-upstream independent rate limits (0 = unlimited): requests/tokens per minute and in-flight concurrency; when triggered, skip this instance for the next candidate; if all candidates are rate-limited, returns 429 `upstream_rate_limited` |
| `requestTimeoutMs` / `idleTimeoutMs` | 0 | Per-upstream independent timeouts (ms): total timeout per attempt / upstream idle timeout; precedence: instance > model > global |
| `org` | `""` | Owning organization (tenant isolation): when non-empty, only models/keys/requests of that org's tenants may use it; other orgs' models referencing this instance report an error during config validation |
| `region` | `""` | Cross-region failover label (≤64 chars, no whitespace); works with model `regions` for region-layered failover |
| `latencySloMs` | 0 | Latency target for this instance (ms, 0 = SLO disabled); used by `smartRouting.sloWeight/sloAutoWeight` |
| `monitor.npuEnabled/npuSourceId/npuTarget/npuChips` | false/empty | Accelerator metric association; `npuTarget` supports multiple values/IP ranges |
| `monitor.vllmMode` | `off` | `off` / `auto` / `direct` / `prom`; keep `off` for non-vLLM backends |
| `monitor.vllmMatchMode/vllmSourceId/vllmTarget/metricsUrl` | `instance`/empty | Optional vLLM engine metric match mode (`instance`/`model`) and address |

### Upstream OAuth `upstreams[].oauth`

| Field | Default | Description |
|---|---|---|
| `enabled` | false | Whether OAuth2 token acquisition is enabled |
| `tokenUrl` | — | Token endpoint (http/https) |
| `clientId` / `clientSecret` | — | Client credentials; when `clientSecret` is non-empty, HTTP Basic auth is used, otherwise it is sent as a `client_id` form field (public client) |
| `scope` / `audience` | `""` | `scope` / `audience` in the form |
| `extraParams` | `{}` | Extra form parameters |
| `expirySkewSec` | 60 | How many seconds before expiry to refresh the token (0–3600) |

**Upstream credential precedence**: API key-mapped upstream credentials (multi-tenant, `api-keys.json`) → `oauth` token → static `apiKey` → pass through client credentials (`apiKeys.forwardClientKey` controls whether the gateway key is retained). Headers with the same name in `headers` are applied last.

## Model Routing `models`

| Field | Default | Description |
|---|---|---|
| `name` / `enabled` / `upstreams` / `upstreamModel` / `note` | — / true | Model name, enable/disable, candidate instance ID list, unified upstream model name rewrite, note |
| `upstreamModels` | {} | Optional, override the upstream model name per instance ID (e.g. `{"u1":"qwen-7b","u2":"qwen-14b"}`); used when different instances under the same route provide different model names. Before forwarding, the request body `model` is rewritten by precedence: `upstreamModels[instance ID]` > `upstreamModel` > route `name`. Keys must be instances in that model's `upstreams`; model names are at most 256 chars and cannot contain control characters |
| `maxQueue` | inherit global | Optional, per-model queue cap in a single instance's current priority queue (0 = no queue; multiplied by machine count when `perMachine`) |
| `maxConcurrency` | unlimited | Optional, max in-flight requests for this model across the whole gateway (across all upstreams, 0/omitted = unlimited); returns 429 `model_concurrency_exceeded` when reached |
| `requestTimeoutMs` | unlimited | Optional, total timeout per request (ms, covers dynamic pool queuing + upstream retries + streaming output; 0/omitted = unlimited); returns 504 `model_timeout` on timeout |
| `idleTimeoutMs` | inherit global | Optional, overrides `proxy.upstreamIdleTimeoutMs` (0/omitted = inherit global; otherwise 1000–3600000), for upstream response idle timeout of this model |
| `fallbackModels` | [] | Optional, fallback model chain (ordered); when the primary model fails entirely before the first byte is written, switch to the next model/its upstreams; self-reference/cycles forbidden, at most 16 levels; a fallback success counts toward the requested model's stats, but cost is estimated at the actual fallback model's unit price |
| `cacheTtlMs` | 0 | Optional, response cache TTL override for this model (100–86400000 ms; 0/omitted inherits `cache.ttlMs`) |
| `defaultParams` | {} | Optional, request JSON top-level default parameters: filled in when the field is absent (cannot contain `model`/`stream`) |
| `overrideParams` | {} | Optional, request JSON top-level forced override parameters (e.g. enforce a `max_tokens` cap; cannot contain `model`/`stream`) |
| `removeParams` | [] | Optional, list of field names removed from the request JSON top level before forwarding |
| `routeRules` | [] | Optional, restrict candidate instances to a subset by request headers / gateway key attributes: `[{header,value,apiKeyName,apiKeyId,team,upstreams}]`, conditions are ANDed, the first match takes effect, `upstreams` must be a subset of that model's `upstreams` |
| `org` | `""` | Owning organization; when non-empty, only that org's tenants can see the model in `/v1/models` and route to it; other orgs' requests are treated as an unknown model |
| `regions` | [] | Cross-region failover order (e.g. `["east","west"]`, up to 16); upstreams are grouped into tiers by their `region`, candidates are ordered by tier first then scheduling score; unlisted regions come last |
| `costRouting` | off | Semantic/complexity cost routing: `{enabled, simpleMaxPromptTokens(default 512), complexKeywords:[...], simpleUpstreams:[...], complexUpstreams:[...]}`; when the request's estimated prompt tokens exceed the threshold, contain images/tool calls, or the prompt hits complex keywords, prefer `complexUpstreams`, otherwise prefer `simpleUpstreams`; scenarios without configured subsets still use all candidates |
| `canary` | off | Percentage canary split: `{enabled, percent(0-100), upstreams:[instance ID], stickyBy, header}`; `stickyBy` defaults to `user` (sticky by user/tenant, the same subject always enters the same branch), options `request` (random per traceId, re-bucketed per request), `api_key`, `team`, `org`, `client_ip`, `header` (requires `header` name); requests falling into the `percent` proportion only use the canary subset, the rest only use the non-canary subset (falls back to all candidates when the subset is empty) |
| `weightedRouting` | off | Strict proportional traffic distribution: `{enabled, weights:{instance ID: positive integer 1-1000000}}`; when enabled, every instance in `upstreams` must have a weight and requests are selected by smooth weighted round-robin, giving exact configured ratios over each full weight cycle (e.g. 70/30 → exactly 70/30 over 100 requests, interleaved smoothly). Load score, session affinity and prefix cache are ignored for selection; candidate subsets from `routeRules` / `canary` / `costRouting` still apply first. Cooling instances are skipped temporarily and remaining weights are renormalized; failed requests still retry other candidates/fallback models; hedging is disabled for weighted routes. Configured in the model modal (or JSON) and hot-reloaded |
| `tokenSchedule` | off | Model-level token time access: `{allDayTokens:[API Key ID or name...], offPeakTokens:[...]}`. Entries match gateway-issued API keys by Key ID or Key name. If either list is non-empty, only listed tokens may call the model: all-day tokens pass anytime; off-peak tokens pass only while the global `timeSchedule` is off-peak (busy returns 403 `model_offpeak_only`); unlisted tokens and anonymous requests receive 403 `model_not_allowed`. A token cannot appear in both lists (max 1000 entries per list, 128 chars each). Both lists empty = unrestricted. Applied to `/v1/chat/completions`, `/v1/messages` and `/v1/models` visibility; combined with per-key `models`/`offPeakModels` (both must allow). Configured in the model modal (or JSON) and hot-reloaded |
| `cachedInputPricePer1M` | same as input price | Cached input token unit price (USD/1M); omitted = same as `inputPricePer1M`; `0` = cache hits are free |
| `audioInputPricePer1M` / `audioOutputPricePer1M` | 0 | Audio input/output token unit price (USD/1M, 0 = fall back to the normal input/output price) |
| `imagePrice` | 0 | Fixed price per image (USD/image, billed by the number of image content blocks in the request) |

## Model Auto-Discovery `modelDiscovery`

Disabled by default. When enabled, the gateway periodically probes each upstream's `GET /v1/models`, merges the models actually provided by upstreams into the gateway `/v1/models` response, and can automatically route models not declared in `models`:

```json
{
  "modelDiscovery": {
    "enabled": true, "intervalMs": 60000, "timeoutMs": 3000,
    "autoRoute": true, "exposeUnconfigured": true
  }
}
```

| Field | Default | Description |
|---|---|---|
| `enabled` | false | Whether periodic probing is enabled |
| `intervalMs` | 60000 | Probe interval (1000–86400000 ms, automatically clamped to 1000 if less than 1000) |
| `timeoutMs` | 3000 | Single probe timeout (100–60000 ms) |
| `autoRoute` | true | Auto-routing: when a requested model is not declared in `models` but discovered by an upstream, automatically create a temporary route based on the discovered healthy upstream |
| `exposeUnconfigured` | true | Whether to merge discovered models not declared in `models` into `/v1/models` and `/v1/models/{id}` (`owned_by: airu-discovered`) |

- Probing reuses the upstream's credentials (static API key / headers / query / TLS settings) to access `{baseUrl}/v1/models`; it does not rely on OAuth token refresh.
- Explicitly declared models and aliases take precedence over discovered models; when an explicit route configures `org`, discovered models do not bypass org isolation (other orgs' upstreams are not exposed to the current tenant).
- Manual immediate refresh: `POST /api/models/discover` (requires `config:write`), returns a snapshot of each upstream's discovery result; audit action `model_discovery_refresh`.
- Observation: `airu_discovered_models{upstream}` and `airu_model_discovery_last_success_timestamp_seconds{upstream}`.

## Listen Ports `listeners`

| Field | Default | Description |
|---|---|---|
| `port` / `host` | — / `""` | Model-serving listen port (0–65535, supports hot add/remove) and bind address |
| `models` | [] | Array of model names exposed on this port; empty = all models. When `listeners` is non-empty, the main port only serves the dashboard/admin/health checks |

## Observability `observability`

```json
{
  "metricsEnabled": true,
  "metricsPath": "/metrics",
  "metricsRequireAuth": false,
  "tracing": {
    "enabled": false,
    "otlpEndpoint": "http://collector:4318",
    "sampleRate": 1.0,
    "serviceName": "airu",
    "headers": {},
    "insecure": false,
    "tlsCaFile": "",
    "timeoutMs": 5000,
    "batchSize": 128,
    "flushIntervalMs": 2000,
    "maxQueueSize": 512,
    "retryMax": 3,
    "retryBackoffMs": 200
  },
  "audit": {
    "enabled": true,
    "maxEntries": 5000,
    "maxFileMb": 20,
    "ship": {
      "enabled": false,
      "type": "webhook",
      "url": "",
      "protocol": "udp",
      "timeoutMs": 2000,
      "headers": {}
    }
  }
}
```

| Field | Default | Description |
|---|---|---|
| `metricsEnabled` / `metricsPath` / `metricsRequireAuth` | true / `/metrics` / false | Prometheus metrics switch, path (must start with `/`), and whether admin access is required |
| `tracing.enabled` / `otlpEndpoint` / `sampleRate` / `serviceName` | false / `""` / 1.0 / `airu` | OTLP/HTTP JSON export switch, collector address (`/v1/traces` is appended automatically), sample rate (0–1), service name |
| `tracing.headers` | `{}` | Extra request headers sent to the collector (e.g. `Authorization`) |
| `tracing.insecure` / `tlsCaFile` | false / `""` | Skip collector TLS verification / custom CA PEM file |
| `tracing.timeoutMs` | 5000 | Single export timeout (100–60000ms) |
| `tracing.batchSize` / `flushIntervalMs` | 128 / 2000 | Batch size (1–2048) and flush interval (100–60000ms) |
| `tracing.maxQueueSize` | 512 | Async queue limit (1–100000); when full, items are dropped and counted without blocking requests |
| `tracing.retryMax` / `retryBackoffMs` | 3 / 200 | Retry count on failure (network error / 429 / 5xx) (0–10) and exponential backoff base (10–10000ms) |
| `audit.enabled` / `maxEntries` / `maxFileMb` | true / 5000 / 20 | Audit log switch, in-memory ring entry count, and single `audit.jsonl` file size limit |
| `audit.ship.enabled` / `type` / `url` | false / `webhook` / `""` | Async audit shipping switch, target type (`webhook` or `syslog`), and address: Webhook is an `http(s)://` URL; Syslog is `host:port`, `udp://host:port`, or `tcp://host:port` |
| `audit.ship.protocol` / `timeoutMs` | `udp` / 2000 | Syslog transport protocol (`udp`/`tcp`; when `url` has a `udp://`/`tcp://` prefix, the URL takes precedence); per-record send timeout (100–30000ms) |
| `audit.ship.headers` | `{}` | Extra Webhook request headers (e.g. `Authorization`); stored on disk as ciphertext with config when static encryption is enabled |
| `pprofEnabled` | false | Enables `/debug/pprof/` profiling endpoints requiring admin/superuser authentication (goroutine/heap/allocs/block/mutex/threadcreate/CPU profile) |

## API Keys and Cluster `apiKeys` / `cluster`

```json
{
  "apiKeys": { "requireForInference": false, "forwardClientKey": false },
  "cluster": { "enabled": false, "nodeId": "", "peers": ["http://gw2:8080"], "syncIntervalMs": 5000, "leaderElection": true, "leaderTtlSec": 15 }
}
```

| Field | Default | Description |
|---|---|---|
| `apiKeys.requireForInference` | `false` | When `true`, `/v1/*` must carry a valid gateway-issued API key |
| `apiKeys.forwardClientKey` | `false` | Whether to pass the gateway-issued client API key through to upstreams; by default the gateway key in `Authorization` / `x-api-key` / `api-key` is stripped to avoid leaking keys into upstream logs |
| `cluster.enabled` | `false` | Enable multi-replica control plane sync; when combined with `distributed`, control plane snapshots are also written to Redis shared storage and reconciled |
| `cluster.nodeId/peers/syncIntervalMs` | auto / `[]` / `5000` | Node identifier, peer list, pull interval (milliseconds, 1000–600000) |
| `cluster.leaderElection` / `leaderTtlSec` | true / 15 | Enable Redis lease-based leader election (requires `distributed.enabled=true`); lease TTL 5–300 seconds (automatically clamped if out of range); leader status is in `overview.leader` and `airu_cluster_leader*` metrics |

The cluster shared secret is not stored in the config; use the environment variable `AIRU_CLUSTER_SECRET` (do not commit it to the repository). `apiKeys` can be hot-updated from the dashboard API Keys page or `POST /api/keys/settings`; `cluster` requires editing the config file and restarting.

## Time Schedule `timeSchedule`

Defines recurring weekly busy/off-peak periods used by API keys with **off-peak-only models**. Disabled by default; when disabled, every time is treated as off-peak, so off-peak-only models are not restricted.

```json
"timeSchedule": {
  "enabled": true,
  "timezone": "Asia/Shanghai",
  "mode": "busy",
  "windows": [
    { "days": ["mon", "tue", "wed", "thu", "fri"], "start": "09:00", "end": "18:00" },
    { "days": ["fri"], "start": "22:00", "end": "06:00" }
  ]
}
```

| Field | Default | Description |
|---|---|---|
| `enabled` | `false` | Enables busy/off-peak classification. When `false`, all times are treated as off-peak (off-peak-only models are allowed). |
| `timezone` | `Local` | `Local` (server timezone), `UTC`, a fixed offset such as `+08:00` / `UTC+8` / `GMT-05:30`, or an IANA name such as `Asia/Shanghai` when the host has timezone data. Fixed offsets do not depend on system tzdata. |
| `mode` | `busy` | `busy`: `windows` lists busy periods and everything else is off-peak. `offPeak`: `windows` lists off-peak periods and everything else is busy. |
| `windows` | `[]` | Up to 50 recurring weekly windows; required (at least one) when `enabled=true`. |
| `windows[].days` | — | Non-empty array of weekdays: `mon`, `tue`, `wed`, `thu`, `fri`, `sat`, `sun` (full names such as `monday` are accepted on input and normalized). |
| `windows[].start` / `end` | — | Local `HH:MM` (00:00–23:59). Start equals end is rejected. If `end` is earlier than `start`, the window crosses midnight and also covers the next day until `end` (e.g. Fri 22:00–06:00 covers Sat 00:00–06:00). |

Saving the configuration applies the schedule hot. The evaluated status (`busy`, `state`, `now`) is exposed in `GET /api/overview` and `GET /api/keys` as `timeSchedule`, and enforced on inference requests and `/v1/models` filtering.

The same busy/off-peak state is also used by per-model `tokenSchedule` (see `models[].tokenSchedule` above): `offPeakTokens` are rejected with 403 `model_offpeak_only` while busy.

### Per-Key Model Allowlist / Off-Peak Models / Quota Overrides / Upstream Credentials

When creating an API key via `POST /api/keys` (or editing metadata/model lists with `PUT /api/keys/{id}`), the following can be attached (stored in `<dataDir>/api-keys.json`; the API list does not return plaintext upstream credentials):

```json
{
  "name": "tenant-a",
  "models": ["chat-model"],
  "offPeakModels": ["batch-model"],
  "rateLimit": { "rpm": 60, "dailyTokens": 1000000 },
  "upstreamCredentials": { "llm-01": "tenant-upstream-secret" }
}
```

- `models`: all-day allowed models. When both `models` and `offPeakModels` are empty, all models are allowed at all times. If either list is non-empty, the effective allowlist is `models` ∪ `offPeakModels` (so setting only `offPeakModels` means there are no all-day models). Other models return 403 `model_not_allowed`.
- `offPeakModels`: models allowed only during off-peak hours. While the schedule reports busy, requests for these models return 403 `model_offpeak_only` and they are hidden from `/v1/models` / `/v1/models/{id}` for that key. The same model must not appear in both lists.
- `rateLimit`: available fields `rpm` / `tpm` / `concurrency` / `dailyRequests` / `dailyTokens` / `monthlyRequests` / `monthlyTokens`; omitted inherits the global `rateLimit.*PerKey`, `0` means that item is unlimited for this key. Once any override is configured, it takes effect for that key even if global rate limiting is disabled.
- `upstreamCredentials`: maps upstream IDs to tenant-specific upstream secrets, with the highest precedence (overrides static `apiKey` and `oauth`).
- `PUT /api/keys/{id}` updates `name`, `note`, `team`, `expiresAt`, `models` and `offPeakModels`; hash, usage stats, `rateLimit`, `org` and `upstreamCredentials` are preserved.

When `requireForInference=false`, valid gateway API keys are still recognized and the above policies/stats are applied, while unknown client credentials are passed through as-is.

### Login Security

- If no password is configured on first startup, a random strong password is generated and written to `<dataDir>/INITIAL_CREDENTIALS.txt` (0600), and printed only once;
- Passwords use PBKDF2-HMAC-SHA256 (600,000 iterations, `auth-state.json`);
- Login failure lockout: same IP + username 5 times in 10 minutes, or same IP 20 times in 10 minutes, locks for 5 minutes; HTTP returns `429` with `Retry-After`.

## Response Cache `cache`

Disabled by default (zero overhead when disabled). When enabled, it caches non-streaming JSON inference responses using LRU+TTL exact/normalized matching; when `cache.stream=true`, SSE responses are also cached (the first request captures while forwarding, and hits replay the whole stream).

| Field | Default | Description |
|---|---|---|
| `enabled` | false | Master cache switch |
| `ttlMs` / `maxEntries` / `maxBodyBytes` | 60000 / 1000 / 1MB | Expiry, max in-memory entries, max single response body size |
| `stream` | false | Whether to cache `text/event-stream` SSE responses |
| `normalize` | true | Normalize the request JSON (key sorting/whitespace normalization) to generate the cache key |
| `ignoreFields` | [] | Request top-level fields ignored when generating the cache key (e.g. `user`, `stream_options`) |
| `persist` / `diskMaxMb` | false / 32 | Persist to `<dataDir>/cache.json` (0600) for reuse across restarts/shared disks, evicting over-capacity entries by access time |
| `redisAddr` / `redisAddrs` / `redisCluster` | `""` / `[]` / false | Optional Redis shared cache; Cluster mode supports `MOVED`/`ASK` redirects (requires `redisDb=0`) |
| `redisSentinelAddrs` / `redisMasterName` | `[]` / `""` | Sentinel master auto-discovery (requires the master name) |
| `redisTls` / `redisTlsCaFile` / `redisTlsSkipVerify` / `redisTlsServerName` | false / `""` / false / `""` | Redis TLS (TLS 1.2+): custom CA, skip verification (tests/trusted networks only), ServerName |
| `redisPassword` / `redisDb` / `redisKeyPrefix` | `""` / 0 / `airu:cache:` | Redis password (supports encryption at rest), DB, key prefix; falls back to memory when Redis is unavailable and counts `redisErrors` |
| `encrypt` | false | Cache encryption at rest: the disk `cache.json` as a whole and Redis entries use the `encryption` master key (requires `encryption.enabled=true`); the in-memory cache remains plaintext |
| `allowHeterogeneousModels` | false | Whether different upstream model names under the same route may share the cache (skipped by default) |

The cache key includes the canonical model name and tenant (gateway key ID / client credential hash / client IP) to avoid cross-tenant hits; clients sending `Cache-Control: no-cache` or `no-store` bypass the cache; upstream `no-store` responses are not cached; cache hits do not incur upstream cost; response header `X-Gateway-Cache: HIT|MISS` (semantic hits are `SEMANTIC`).
- **Per-model TTL**: `models[].cacheTtlMs` (100–86400000 ms, 0/omitted = inherit `cache.ttlMs`) overrides the cache expiry time for that model; the semantic index TTL does not exceed the corresponding cache entry's expiry.
- **Same-request singleflight (stampede protection)**: on an exact cache miss for a non-streaming request, only one of the concurrent requests with the same cache key (the leader) fetches from the origin to fill the cache; the rest wait and then receive the response with `X-Gateway-Cache: HIT` and `X-Gateway-Cache-Coalesced: true` (no duplicate origin fetch; if the leader fails/is not cached, waiters continue with the normal origin flow), counted as `airu_cache_coalesced_total`. Streaming requests are not coalesced.
- **Bulk invalidation**: `DELETE /api/cache?model=&keyId=&org=` or `POST /api/cache/invalidate` body `{"model","keyId","org"}` (all fields optional; all empty = clear everything; `keyId` also accepts `key`); invalidates exact entries and the semantic index in memory/disk/Redis filtered by model/key/org; identities bound to an org are forced to only invalidate their own org's cache.

**Upstream actual-model isolation and invalidation**: cache entries record `model`/`upstreamId`/`upstreamModel`. When multiple instances of the same route map to different real model names (multiple distinct values in `upstreamModels`), response caching is **skipped by default**, preventing model A's response from being returned to a request that might route to model B; set `cache.allowHeterogeneousModels: true` explicitly when sharing is truly needed. Administrators can call `DELETE /api/cache?model=<route name>` (or `POST /api/cache/invalidate` body `{"model":"..."}`, empty clears all; requires `cache:manage`) to invalidate memory/disk cache and the semantic index by model (Redis backends execute DEL on locally known keys).

### Semantic Cache `cache.semantic`

After an exact cache miss, matches historical responses by prompt embedding cosine similarity (non-streaming only, or `cache.stream=true`):

```json
{ "cache": { "enabled": true, "semantic": {
  "enabled": true, "mode": "local", "similarityThreshold": 0.9, "maxEntries": 200, "ttlMs": 0,
  "embeddingUrl": "", "embeddingModel": "", "embeddingApiKey": "", "embeddingTimeoutMs": 3000,
  "embeddingProviders": [],
  "rerank": { "enabled": false, "url": "", "model": "", "apiKey": "", "headers": {}, "timeoutMs": 3000, "topK": 5, "minScore": 0, "candidateThreshold": 0 }
} } }
```

| Field | Default | Description |
|---|---|---|
| `enabled` / `mode` | false / `local` | Semantic cache switch and vector mode: `local` local deterministic hashed feature vectors (word/char n-grams, zero-dependency, works offline); `http` calls an OpenAI-compatible `/v1/embeddings` endpoint |
| `similarityThreshold` | 0.9 | Cosine similarity threshold (0–1) |
| `maxEntries` / `ttlMs` | 200 / 0 | Max semantic index entries and TTL (0 = inherit `cache.ttlMs`) |
| `embeddingUrl` / `embeddingModel` / `embeddingApiKey` | `""` | Embedding endpoint URL, model name, and Bearer key when `mode=http` (`embeddingApiKey` is stored encrypted when static encryption is enabled) |
| `embeddingTimeoutMs` | 3000 | Embedding request timeout (100–30000 ms); on failure only the semantic cache is skipped and counted, without affecting the request |
| `embeddingProviders` | [] | Ordered multi-embedding-provider failover list (up to 8): `{mode:"local"\|"http", url, model, apiKey, timeoutMs}`; when non-empty, takes precedence over the legacy single-provider fields, trying in order until one succeeds; only if all fail is the semantic cache skipped and counted |
| `rerank` | off | Candidate reranking: `{enabled, url, model, apiKey, headers, timeoutMs(100-30000), topK(1-50), minScore(0-1), candidateThreshold(0-1)}`. When enabled, first filters up to `topK` candidates carrying the original prompt using similarity `candidateThreshold` (0 = auto `similarityThreshold-0.15`, floor 0.05), calls the OpenAI/Jina/Cohere-compatible rerank endpoint (`POST {query, documents, top_n, model?}`, parsing `results[].relevance_score/score`, `data[].score`, or `scores[]`), and selects the highest-scoring candidate ≥ `minScore`; if the rerank call fails, falls back to cosine similarity while still requiring `similarityThreshold` |

## External Policy Hooks `hooks` and Built-in Guardrails `guardrails`

```json
{
  "hooks": {
    "enabled": false,
    "preRequest": { "enabled": false, "url": "http://policy:8080/pre", "timeoutMs": 2000, "failureMode": "open", "headers": {} },
    "postResponse": { "enabled": false, "url": "http://policy:8080/post", "timeoutMs": 2000, "failureMode": "open", "headers": {} }
  },
  "guardrails": {
    "enabled": false,
    "pii": { "enabled": false, "types": ["email", "phone", "credit_card", "id_card"], "replacement": "[REDACTED]" },
    "promptInjection": { "enabled": true, "action": "block", "extraPatterns": [] },
    "blockPatterns": [],
    "maxPromptChars": 0,
    "moderation": { "enabled": false, "url": "", "apiKey": "", "model": "", "timeoutMs": 3000, "failureMode": "open", "headers": {}, "action": "block", "checkInput": true, "checkOutput": false }
  }
}
```

- **External hooks**: `preRequest` receives `{phase:"pre_request", request_id, model, stream, client_ip, headers(masked), api_key_id/name, team, body}` before routing/rate limiting, and returns `{action:"allow"|"block"|"rewrite", status?, code?, message?, body?}`; `block` returns an error directly (default 403), `rewrite` replaces the request with the returned JSON body (cannot switch models). `postResponse` only applies to non-streaming JSON 2xx responses (SSE skipped); the payload includes `upstream_id/name/status/body`, and can `block` (replace with an error response) or `rewrite` the response body. `failureMode: open` allows on call failure, `closed` returns 503 `hook_*_unavailable`; `headers` can configure auth headers; note that URL/headers are sensitive configuration.
- **Built-in guardrails**: `pii` redacts string fields of the request JSON by type regex (skipping `model`/`stream`), with hits counted in `airu_guardrail_hits_total`; `promptInjection` has built-in common prompt injection patterns plus `extraPatterns`; `action=block` returns 400 `guardrail_prompt_injection`, `log` only logs; `blockPatterns` hits return 400 `guardrail_blocked`; `maxPromptChars>0` exceeding the limit returns 400 `guardrail_prompt_too_long`. Only JSON requests are processed.
- **Pluggable content safety moderation `guardrails.moderation`**: calls an external moderation provider (OpenAI-compatible `POST /moderations` or a simple JSON returning `{flagged, categories}`; `apiKey` is sent as Bearer, `headers` can add auth headers); `checkInput` checks the prompt, `checkOutput` checks the model output before a non-streaming response is written (an output hit returns 400 `moderation_output_blocked`). `action: block` blocks (input 400 `moderation_blocked`), `log` only logs; `failureMode: open` allows and logs when the moderation service errors, `closed` returns 503 `moderation_unavailable`. Hits are counted in `airu_guardrail_hits_total{guardrail="moderation"}`. `moderation.enabled` can work independently of `guardrails.enabled`.

## Teams `teams` and Billing/Budgets

```json
{
  "organizations": [ { "name": "acme", "dailyBudgetUsd": 100, "monthlyBudgetUsd": 2000,
    "rateLimit": { "rpm": 600, "tpm": 2000000, "concurrency": 32, "dailyRequests": 0, "dailyTokens": 0, "monthlyRequests": 0, "monthlyTokens": 0 } } ],
  "teams": [ { "name": "team-a", "org": "acme", "dailyBudgetUsd": 10, "monthlyBudgetUsd": 200 } ]
}
```

An API key can belong to a team via the `team` field (`POST /api/keys` supports `team`/`org`, `rateLimit.dailyBudgetUsd`, `rateLimit.monthlyBudgetUsd`, `rateLimit.budgetUsd`); if `org` is not filled in at creation, it is derived automatically from the team config. Budgets are checked before forwarding, and exceeding them returns 429: `budget_exceeded` (cumulative), `daily_budget_exceeded`, `monthly_budget_exceeded`, `team_budget_exceeded` (team daily/monthly), `org_budget_exceeded` (org daily/monthly). Spend is computed from per-item model unit prices (input/output/cached input/audio input/audio output/image); when the response carries `usage.prompt_tokens_details.cached_tokens/audio_tokens` and `completion_tokens_details.audio_tokens`, billing uses the actual tokens and per-item prices; cache-hit responses are not billed; `GET /api/billing/export?format=csv|json` (requires `billing:read`, tenant admins may only export their own org) exports per-key/team/summary bills.

### Tenant Isolation and Tenant Config API

- Model route `models[].org`, upstream `upstreams[].org`, and the `org` of API keys / teams / users together form the tenant boundary: `/v1/models` and inference routing filter by the requesting identity's org; models may only reference upstreams of the same org (or upstreams with no org), and cross-org references are rejected at the config validation stage; models/upstreams with no org are global resources visible to all orgs.
- Org-level rate limiting: `organizations[].rateLimit` supports `rpm/tpm/concurrency/dailyRequests/dailyTokens/monthlyRequests/monthlyTokens` (0 = unlimited); atomic counting/pre-checking per org before forwarding, returning 429 when exceeded. When `distributed` is enabled, it is shared across replicas via Redis.
- Tenant config API (requires `tenant:manage`, which `org_admin` has by default): `GET /api/tenant/config` returns the models visible to this org, upstreams (apiKey, headers, query, OAuth clientSecret/extraParams, AWS SigV4 credentials all masked to empty), teams, and org info; `PUT /api/tenant/config` only allows modifying this org's resources, and the server forcibly writes `org` and rejects occupying global or other orgs' upstream IDs / model names / aliases; resubmitting credential fields masked to empty preserves the original values; this org's `rateLimit` can be merged; changes go through the same validation/atomic-write flow as the global config, audit action `tenant_config_update`.
- Audit is isolated by org: when `org_admin` calls `GET /api/audit`, the server forcibly returns only this org's entries (ignoring the `org` query parameter); global admins can filter with `?org=`. The audit hash chain appends the org field to entries carrying `org`, while old entries' hashes remain compatible.

## Security Headers `securityHeaders` and SSO `sso`

- `securityHeaders` is enabled by default: `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, `Permissions-Policy`, and `csp` (by default allows own resources and inline styles/scripts for compatibility with the embedded console, and can be tightened as needed). It can be disabled with `enabled:false` or overridden item by item.
- `sso` is for fronting oauth2-proxy / Authentik / Authelia / enterprise SSO proxies: `headerUser`/`headerGroups` (default `X-Auth-Request-User` / `X-Auth-Request-Groups`) are trusted only when the TCP peer IP matches `trustedProxies`; group names matching `superuserGroups` → superuser, matching `adminGroups` → admin, otherwise `defaultRole` (`viewer`/`admin`). `sso.enabled=true` must configure at least one `trustedProxies` (IP or CIDR), otherwise validation fails. OIDC/LDAP/MFA are provided by the fronting proxy; Airu does not store an SSO user table directly.

## Encryption at Rest `encryption`

Optional: perform **field-level encryption at rest** on sensitive fields in `config.json` and `api-keys.json` (disabled by default; plaintext config behavior is unchanged). When enabled, encrypted fields are automatically decrypted in memory and when forwarding, and automatically encrypted into prefixed ciphertext when written to disk (`PUT /api/config`, config hot-update save, API key save):

- `enc:v1:...`: local AES-256-GCM (`keySource=local`, or `vault` after fetching the master key and encrypting locally; random nonce per encryption)
- `enc:vault:...`: Vault Transit remote encryption/decryption (`keySource=vault-transit`; only the ciphertext returned by Vault is stored in the config)
- `enc:awskms:...`: AWS KMS symmetric encryption/decryption (`keySource=aws-kms`, invoking `TrentService.Encrypt/Decrypt` via stdlib SigV4)

```json
{
  "encryption": {
    "enabled": true,
    "keySource": "local",
    "keyFile": "",
    "vaultAddr": "",
    "vaultSecretPath": "secret/data/airu",
    "vaultKeyField": "masterKey",
    "vaultTransitKey": "airu",
    "awsRegion": "",
    "awsKmsKeyId": "",
    "awsKmsEndpoint": ""
  }
}
```

| Field | Default | Description |
|---|---|---|
| `enabled` | false | Encryption-at-rest switch; when `true`, the master key must be loadable at startup, otherwise startup fails (fail-closed) |
| `keySource` | `local` | `local` (local AES-256-GCM) / `vault` (fetch a 32-byte master key from Vault KV v2 at startup, then use local AES) / `vault-transit` (remote Transit encryption/decryption) / `aws-kms` (AWS KMS symmetric encryption/decryption) |
| `keyFile` | `""` | `local` master key file path (content is base64/hex of a 32-byte key; supports `env:VAR_NAME` to read from an environment variable); the environment variable `AIRU_MASTER_KEY` takes precedence over this field |
| `vaultAddr` / `vaultSecretPath` / `vaultKeyField` | `""` / `secret/data/airu` / `masterKey` | Vault address (empty → `VAULT_ADDR` / `AIRU_VAULT_ADDR`); KV path and field name read in `vault` mode (compatible with KV v1/v2); the token is only read from `AIRU_VAULT_TOKEN` / `VAULT_TOKEN` |
| `vaultTransitKey` | `airu` | Transit key name for `vault-transit` mode; token/address sources as above |
| `awsRegion` / `awsKmsKeyId` / `awsKmsEndpoint` | `""` / `""` / `""` | KMS region (empty → `AWS_REGION` / `AWS_DEFAULT_REGION`), key ID/ARN/alias, optional custom KMS endpoint (e.g. VPC endpoint or local compatible service); credentials are read from `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` / `AWS_SESSION_TOKEN` |

**Encryption scope**: `auth.adminPassword/superPassword`, `upstreams[].apiKey`, `upstreams[].headers` values, `upstreams[].query` values, `upstreams[].oauth.clientSecret/extraParams` values, `upstreams[].awsSigV4.{accessKey,secretKey,sessionToken}`, `datasources[].{token,password}`, `hooks.{preRequest,postResponse}.headers` values, `observability.tracing.headers` values, `observability.audit.ship.headers` values, `cache.redisPassword`, `vip.tokens`, and each key's `upstreamCredentials` values in `api-keys.json`.

Notes:

- The `encryption` config block itself (algorithm/address/key file path) is not encrypted; **do not write the master key or Vault/AWS credentials into `config.json`** — use environment variables or a key file (0600).
- The `config.json.bak` generated before first enabling encryption may still contain old plaintext; after confirming encryption is in effect, clean up old `.bak` files and historical backups.
- Encrypted fields depend on the corresponding key source for decryption: if the master key is missing / the key mismatches / ciphertext is corrupted, config load or API key load reports an error and refuses to start (it does not fall back to plaintext).
- **Disabling encryption / rotating keys / changing `keySource`**: first keep the original `keySource` and key available, set `enabled` to `false`, and restart — the gateway then enters "decrypt-only, no encrypt" mode (old ciphertext is still readable, newly saved values are written back as plaintext); save the config once via the UI/API (and let API Keys save once, e.g. modify any key or wait for usage to be persisted; alternatively back up `api-keys.json` and recreate via the UI) to confirm the `enc:` prefix no longer appears on disk; then change to the new `keySource`, set `enabled: true` again, and restart. Changing `keySource` directly without first converting to plaintext fails at startup because the ciphertext origin doesn't match the key source.
- `config.json` and `api-keys.json` are ciphertext on disk, but the `--backup` archive itself is not re-encrypted; backups still need to be protected as sensitive files. `--check-config` also reads the `encryption` config and the required environment variables.
- Encryption at rest only covers the gateway's on-disk files; cluster snapshots, Webhook/Syslog shipped content, and upstream HTTP traffic still rely on network isolation/TLS.
- **Master key ring and rotation (`--rekey`)**: in `local` mode you can configure `encryption.previousKeyFiles` (list of old 32-byte master key files) or the environment variable `AIRU_MASTER_KEY_PREVIOUS` (comma/newline-separated old keys); old ciphertext is decrypted with old keys, and new writes always use the current master key (`enc:v1:` unchanged). Rotation steps: configure the new master key + old keys (previous) → run `airu --rekey --config <config.json> --data-dir <dir>`, which rewrites `config.json`, `api-keys.json`, and `auth-state.json` (including MFA secrets) with the current master key and backs up the old files → after confirming startup works with the new key, remove the old keys. Vault Transit / AWS KMS ciphertext itself carries the key version and historical ciphertext is decrypted automatically by the backend; for cross-`keySource` migration, first use the decrypt-only flow to convert to plaintext, then re-enable.

## Secret References (`${ENV:...}` / `${FILE:...}`)

Config string values support resolving references at load time (also validated by `--check-config`; missing references fail):

- `${ENV:NAME}`: reads the environment variable `NAME`; `${ENV:NAME:-default}` uses the default when the variable is unset or empty
- `${FILE:/abs/path}` or `${FILE:relative.path}`: reads the file content and strips trailing newlines; relative paths are based on the directory containing `config.json`

References are resolved before decrypting fields and normalization; note that saving config via the UI writes the resolved values back (as ciphertext on disk if encryption at rest is enabled); if you want secrets to always be read from environment variables, it is recommended to override config directly with environment variables (or keep the config file read-only when plaintext on disk is not desired).

## OIDC / LDAP / JWT Identity System

### Native OIDC Login `oidc`

```json
{
  "oidc": {
    "enabled": true, "issuer": "https://idp.example.com", "clientId": "airu",
    "clientSecret": "", "redirectUrl": "https://gateway.example.com/api/auth/oidc/callback",
    "scopes": ["openid", "profile", "email"], "usernameClaim": "preferred_username", "emailClaim": "email",
    "groupsClaim": "groups", "orgClaim": "org", "adminGroups": ["airu-admins"], "orgAdminGroups": ["tenant-admins"],
    "superuserGroups": [], "defaultRole": "viewer", "allowedDomains": ["example.com"],
    "timeoutMs": 5000, "tlsCaFile": "", "insecureSkipVerify": false
  }
}
```

- Login entry `GET /api/auth/oidc/login?redirect=/...` → generates signed `state` + `nonce` + PKCE S256 → redirects to the IdP `authorization_endpoint` (auto-obtained via Discovery); callback `GET /api/auth/oidc/callback` exchanges code+verifier for a token, validates `id_token` using JWKS (RS/PS/ES families, validating iss/aud/exp/nbf/nonce), then issues an HttpOnly session cookie (`airu_session`, SameSite=Lax, Secure under HTTPS).
- Role mapping: `superuserGroups` → superuser, `adminGroups` → admin, `orgAdminGroups` → org_admin, otherwise `defaultRole` (viewer/admin); `orgClaim` is written to the org; a `permissions` claim (string array) can add fine-grained permissions; `allowedDomains` restricts email domains. `clientSecret` supports encryption at rest. For multi-replica deployments, configure `AIRU_CLUSTER_SECRET` (shared state HMAC) or ensure load balancer stickiness.

### LDAP / Active Directory Login `ldap`

```json
{
  "ldap": {
    "enabled": true, "url": "ldaps://ldap.example.com:636", "startTls": false,
    "bindDn": "cn=airu,ou=services,dc=example,dc=com", "bindPassword": "",
    "baseDn": "ou=users,dc=example,dc=com", "userFilter": "(|(uid={username})(mail={username}))",
    "groupAttribute": "memberOf", "orgAttribute": "org",
    "adminGroups": ["airu-admins"], "orgAdminGroups": [], "superuserGroups": [],
    "defaultRole": "viewer", "timeoutMs": 4000, "tlsCaFile": "", "insecureSkipVerify": false
  }
}
```

Pure stdlib LDAP v3 client (no external dependencies): service account (or anonymous) bind → search for the user DN by `userFilter` (supports `(attr=value)`, `(&...)`, `(|...)`, `(!...)`, `(attr=*)`) → bind with user DN + password to verify identity → read `groupAttribute` and `orgAttribute` to map role/org. Shares `/api/auth/login` with local accounts (falls back to LDAP after password login failure, returning a unified error to avoid enumeration); sessions issued after LDAP login are `via: external`, no local password is stored, and local password changes are not supported. `startTls` upgrades `ldap://` to TLS; `ldaps://` uses default port 636.

### Inference JWT Auth `jwtAuth`

```json
{
  "apiKeys": { "requireForInference": true },
  "jwtAuth": {
    "enabled": true, "issuer": "https://idp.example.com", "audience": "airu",
    "jwksUrl": "https://idp.example.com/.well-known/jwks.json", "hmacSecret": "", "jwksRefreshSec": 300,
    "algorithms": ["RS256", "ES256"], "userClaim": "sub", "groupsClaim": "groups", "allowedGroups": [],
    "modelsClaim": "models", "allowedModels": ["chat-model"], "teamClaim": "team", "defaultTeam": "",
    "orgClaim": "org", "timeoutMs": 5000, "tlsCaFile": "", "insecureSkipVerify": false
  }
}
```

When enabled, `/v1/*` `Authorization: Bearer <JWT>` is validated as a JWT when it is not a gateway API key (JWKS or `hmacSecret` for HS algorithms/local testing; `alg=none` is forbidden); validates iss/aud/exp/nbf and optional `allowedGroups`; `userClaim` is used as the username, the intersection of the `models` claim and `allowedModels` is the model allowlist (empty or no intersection returns 403 `model_not_allowed`), and `team`/`org` are used for team/org budgets and route rules. JWT identities are recorded in the ledger/usage as `jwt:<username>`; by default the client Bearer JWT is likewise not forwarded to upstreams (only passed through when `apiKeys.forwardClientKey=true`).

- **JWKS rotation and caching**: JWKS is prefetched at startup and then refreshed in the background per `jwksRefreshSec` (30–86400 seconds, default 300); an unknown `kid` immediately triggers a forced refresh (subject to throttling) to promptly accept new IdP signing keys; a refresh failure keeps the old cache for continued verification. Observation metrics: `airu_jwt_jwks_keys`, `airu_jwt_jwks_fetches_total{result}`, `airu_jwt_jwks_last_success_timestamp_seconds`, `airu_jwt_verifications_total{result}`.

### Local Multi-User, Fine-Grained Permissions and MFA

- User sources: built-in `admin`/`superuser`, `config.json` `auth.users` (static local users, passwords encrypted at rest), and local users persisted to `auth-state.json` via the management API.
- Roles: `viewer` (read-only), `admin` (basic config and operations), `org_admin` (tenant admin: bound to `org`, only manages this org's API keys/billing/reports/audit/tenant config, cannot modify global config or users), `superuser`.
- Fine-grained permissions (`auth.users[].permissions` or `permissions` in `POST /api/users`): `config:read`, `config:write`, `keys:manage`, `audit:read`, `billing:read`, `reports:manage`, `tenant:manage`, `users:manage`, `super:manage`, `cache:manage` (or `*`); layered on top of role default permissions. Users bound to an org / `org_admin` can never obtain the global permissions `config:write`, `users:manage`, `super:manage`; API key list/create/rotate/revoke, billing export, audit queries and tenant config are automatically isolated by org (`tenant:manage` only allows operating on this org's resources).
- MFA (TOTP, RFC 6238, SHA1/6 digits/30 seconds, ±1 step window with replay protection): `POST /api/auth/mfa/setup` gets the secret and `otpauth://` URI → `POST /api/auth/mfa/enable` submits a verification code to enable and returns 8 recovery codes once → thereafter `/api/auth/login` requires an additional `mfaCode` (6-digit dynamic code or one-time recovery code; missing returns 401 `code: mfa_required`); `POST /api/auth/mfa/disable` requires password + dynamic code/recovery code; admins can reset via `POST /api/users/{username}/mfa/reset`. When static encryption is enabled for MFA secrets, the ciphertext is stored in `auth-state.json`.

### Enforced MFA Policy `mfaPolicy`

```json
{ "mfaPolicy": { "enforce": true, "roles": ["admin", "superuser", "org_admin"] } }
```

- When `enforce: true`, if a logged-in identity's role (local user, built-in account) matches `roles` and MFA is not yet bound: login still returns a session, but the response carries `mfaEnrollmentRequired: true`, and until binding completes only `/api/auth/*` and the read-only `/api/config`, `/api/overview`, `/api/logs` are accessible; other management APIs return 403 `code: mfa_enrollment_required`.
- During enforcement, MFA cannot be disabled via `POST /api/auth/mfa/disable` or user updates; admins can still reset via `POST /api/users/{username}/mfa/reset` (after reset, the user is forced to bind again on next login).
- Applies only to local/built-in accounts; external identities such as OIDC/LDAP rely on the IdP's MFA policy. The static admin token (`AIRU_ADMIN_TOKEN`) and reverse proxy header SSO are not restricted by this policy.
- `mfaPolicy` is a superuser-level config: the server preserves the current policy when a regular admin saves config, and hides this field from admins in `/api/config`.

### Multi-Session Management and Session Metadata

- Sessions (local login, OIDC/LDAP login, signed session tokens) record metadata in `auth-state.json` such as `jti`, issue time, expiry time, client IP, User-Agent, `mfaEnrollRequired`; stateless signed tokens are registered on first authentication.
- `GET /api/auth/sessions`: lists the current user's sessions (`id/jti`, current-session marker, IP, User-Agent, time); `DELETE /api/auth/sessions/{id}` (or `POST /api/auth/sessions/{id}/revoke`) revokes the specified session; `POST /api/auth/sessions/revoke-others` revokes all sessions except the current one. Revocation is audited and broadcasts the JTI over the cluster channel (peer replicas sync invalidation when `cluster` / shared secret is configured).

### User Management API (requires `users:manage`)

- `GET /api/users`: lists users (including built-in, role, org, permissions, MFA/disabled status; does not return hashes/passwords/secrets)
- `POST /api/users`: creates a local user `{username,password,role,org?,permissions?,disabled?}`
- `PUT /api/users/{username}`: updates role/org/permissions/password/disabled status (built-in accounts can only be reset via MFA or change their own password)
- `DELETE /api/users/{username}`: deletes a local user (built-in accounts cannot be deleted)
- `POST /api/users/{username}/mfa/reset`: resets the target user's MFA

## Distributed Shared State `distributed`

In multi-replica deployments, move rate limits, quotas and spend budgets from replica-local state to Redis-shared state (pure stdlib RESP):

```json
{
  "distributed": {
    "enabled": true, "backend": "redis", "redisAddr": "127.0.0.1:6379",
    "redisAddrs": [], "redisCluster": false,
    "redisSentinelAddrs": [], "redisMasterName": "",
    "redisPassword": "", "redisDb": 1,
    "redisTls": false, "redisTlsCaFile": "", "redisTlsSkipVerify": false, "redisTlsServerName": "",
    "keyPrefix": "airu:", "timeoutMs": 1500, "failOpen": true, "leaseTtlSec": 3600
  }
}
```

| Field | Default | Description |
|---|---|---|
| `enabled` / `backend` | false / `redis` | Enable Redis shared state; `backend` is only `redis` |
| `redisAddr` / `redisAddrs` / `redisCluster` | `""` / `[]` / false | Single-node address / Cluster seed node list / enable Cluster redirects (`redisDb` must be 0) |
| `redisSentinelAddrs` / `redisMasterName` | `[]` / `""` | Sentinel master discovery (`redisMasterName` is required when non-empty; re-resolves automatically on master failure) |
| `redisPassword` / `redisDb` | `""` / 0 | Auth password (supports encryption at rest) / DB (must be 0 in Cluster mode) |
| `redisTls` / `redisTlsCaFile` / `redisTlsSkipVerify` / `redisTlsServerName` | false | TLS 1.2+ and custom CA/ServerName; `redisTlsSkipVerify=true` requires `redisTls=true`, for tests/trusted networks only |
| `keyPrefix` / `timeoutMs` / `failOpen` / `leaseTtlSec` | `airu:` / 1500 / true / 3600 | Key prefix, Redis timeout (100–30000 ms), whether to allow when Redis is unavailable, concurrency lease TTL (30–86400s) |

- When enabled, `rateLimit` RPM/TPM, per-key/global daily/monthly request and token quotas, and `concurrencyPerKey/concurrencyGlobal` are counted in Redis using atomic `INCRBY/SET NX EX` (concurrency is an approximate count with a lease TTL, automatically decaying after abnormal process exit); budgets (per-key cumulative/daily/monthly, team daily/monthly, org daily/monthly) are accumulated via Redis `INCRBYFLOAT` and shared across replicas, with spend computed from upstream-returned usage and per-item unit prices; org-level rate limits are likewise shared.
- **Shared metadata storage** (same Redis): usage ledger (monthly + 90-day hourly detail hashes), API key usage stats (`keystats:<keyId>`), session metadata and revocation (`auth:session/jti/usessions`), audit log (list + global hash chain + distributed lock), report index/session samples/per-node historical samples, control plane snapshot (`cluster:snapshot`). When Redis is unavailable, ledger/audit/reports/sessions fall back locally or fail-open, incrementing `airu_distributed_errors_total`; see [HA.md](HA.md).
- `redisPassword` supports encryption at rest; `failOpen: true` allows requests when Redis is unavailable (local state is not a fallback), `false` returns 503 `distributed_unavailable`. `leaseTtlSec` is the distributed concurrency count lease (default 3600s).
- Boundaries: dynamic connection pool queue/auto-scaling, scheduler runtime state, collector caches, and reports currently being recorded on each replica remain replica-local; config conflict merging is still last-write-wins; secure Redis itself with auth + TLS/trusted network (shared storage contains sensitive data such as audit/ledger/session IPs/config snapshots).

## Billing Ledger, Invoice Reconciliation and External Billing Integration `billing`

```json
{
  "billing": {
    "currency": "USD", "ledgerEnabled": true, "ledgerMaxMonths": 24, "taxRatePercent": 0, "invoicePrefix": "INV",
    "webhook": { "enabled": false, "url": "", "secret": "", "headers": {}, "timeoutMs": 3000, "autoPush": true }
  }
}
```

- **Per-item usage ledger**: every request with an identity (gateway API key or JWT) is also recorded to `<dataDir>/usage-ledger.json`: monthly aggregates (by month/key/model/team) and hourly details (by hour/key/model/team, retained 90 days, for hourly/daily/monthly queries), containing request count, prompt/completion/cached/audio tokens, image count, input/cached/audio/image itemized costs, and estimated request count (when upstream does not return usage). prompt tokens prefer the actual upstream usage, falling back to gateway estimates when missing. The ledger file is v2 format (`monthly` + `hourly`) and automatically compatible with reading legacy v1 ledgers; the monthly aggregate retention months is controlled by `ledgerMaxMonths` (1–120, default 24).
- **Usage detail query**: `GET /api/billing/usage?granularity=hour|day|month&from=&to=&org=&team=&model=&keyId=&format=json|csv` returns details bucketed by the selected granularity (hour/day buckets use the gateway process's local timezone boundaries, taking buckets that overlap the selected range; `from`/`to` support Unix ms, RFC3339, `YYYY-MM-DD`, `YYYY-MM`); permissions are the same as invoices, and tenant admins are automatically limited to their own org.
- **Invoices**: `GET /api/billing/invoice?month=YYYY-MM&format=json|csv|html` generates a monthly invoice draft (`subtotal` + `taxRatePercent` tax = `total`); `POST /api/billing/invoices/close` `{month, push?}` settles and archives to `<dataDir>/invoices/<id>.json` (idempotent, `alreadyClosed`); `GET /api/billing/invoices` lists settled invoices and months with data. Tenant admins (bound to `org`) can only view/settle their own org's invoices.
- **Actual usage reconciliation**: `POST /api/billing/reconcile` submits an external bill `{provider, month, items:[{keyId|keyName, model?, requests, promptTokens, completionTokens, cachedTokens, costUsd}]}` and returns per-key/model local vs actual differences (`diffRequests/diffTokens/diffCachedTokens/diffCostUsd`) and totals; the report is saved to `<dataDir>/billing-reconciliations.json` (retains the latest 50, query via `GET /api/billing/reconcile`).
- **External billing Webhook**: `billing.webhook` `POST`s the invoice JSON when an invoice is settled (`autoPush: true`) or on `POST /api/billing/sync` `{month}`; it automatically attaches `X-Airu-Event: invoice.closed|invoice.sync`, and when `secret` is configured attaches `X-Airu-Signature: sha256=<HMAC-SHA256(body)>`. `webhook.secret` and `headers` values support encryption at rest. Permissions: the above endpoints require `billing:read`.

## Environment Variables

| Environment Variable | Description |
|---|---|
| `AIRU_PORT` / `AIRU_HOST` | Listen port/address |
| `AIRU_DATA_DIR` / `AIRU_CONFIG` | Data directory / config file path |
| `AIRU_ADMIN_USER` / `AIRU_ADMIN_PASSWORD` | Admin login credentials (takes precedence over config auth) |
| `AIRU_SUPER_USER` / `AIRU_SUPER_PASSWORD` | Superuser login credentials |
| `AIRU_ADMIN_TOKEN` | Management API Bearer token for legacy clients (superuser) |
| `AIRU_SESSION_TTL_MS` | Session lifetime (default 24h, 60000–30d) |
| `AIRU_CLUSTER_SECRET` | Cluster control plane sync shared secret (required when cluster is enabled; experimental) |
| `AIRU_SUPERVISED` | Internal daemon marker |
| `AIRU_MASTER_KEY` | Encryption-at-rest `local` mode master key (32 bytes, base64 or 64-char hex, e.g. `openssl rand -base64 32`) |
| `AIRU_MASTER_KEY_PREVIOUS` | List of old master keys during rotation (comma/newline separated, only used for decrypting old ciphertext; rewritten with the current master key after `--rekey`) |
| `VAULT_ADDR` / `AIRU_VAULT_ADDR` | Vault address (used when `encryption.keySource=vault/vault-transit` and `vaultAddr` is not specified in config) |
| `AIRU_VAULT_TOKEN` / `VAULT_TOKEN` | Vault token (only read from environment variables) |
| `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` / `AWS_SESSION_TOKEN` | AWS KMS call credentials (`keySource=aws-kms`) |
| `AWS_REGION` / `AWS_DEFAULT_REGION` | AWS KMS region (used when config `awsRegion` is empty) |
