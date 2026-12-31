# Observability

[English](OBSERVABILITY.md) | [简体中文](zh/OBSERVABILITY.md)

## 1. Prometheus `/metrics`

Enabled by default: `observability.metricsEnabled=true`, path `/metrics` (configurable via `metricsPath`). `metricsRequireAuth` can be enabled to require an admin/token.

Main metrics:

| Metric | Type | Description |
|---|---|---|
| `airu_build_info{service,version}` | gauge | Build information |
| `airu_uptime_seconds` | gauge | Uptime |
| `airu_config_revision` | gauge | Current config revision |
| `airu_inference_active_requests/streams/tokens` | gauge | Live in-flight requests/streams/estimated tokens |
| `airu_inference_attempts_total` / `completed_total` / `success_total` / `errors_total` / `client_errors_total` / `client_aborts_total` / `retries_total` | gauge | Cumulative statistics (in-process) |
| `airu_inference_requests_total{model,upstream,status,stream}` | counter | Completed request counts by dimension |
| `airu_inference_request_duration_seconds_*` | histogram | Request duration distribution |
| `airu_inference_ttft_seconds_*` | histogram | Time-to-first-token latency distribution |
| `airu_upstream_enabled/overloaded/cooling{upstream}` | gauge | Instance state |
| `airu_upstream_load_score{upstream}` | gauge | Current scheduling load score |
| `airu_upstream_inflight_requests/tokens{upstream}` | gauge | In-flight requests/tokens |
| `airu_upstream_pool_active/limit/queued/machines{upstream}` | gauge | Dynamic pool state, queue depth, and machine count (queue depth participates in scheduling score) |
| `airu_upstream_prefix_cache_hit_rate{upstream}` | gauge | vLLM prefix cache hit rate (0–100, from direct `/metrics` or Prometheus `vllmPrefixCache` query) |
| `airu_model_concurrency_active/limit{model}` | gauge | Current in-flight requests per model / configured `maxConcurrency` cap (0=unlimited) |
| `airu_datasource_healthy{datasource}` | gauge | Data source health (appears once queried) |
| `airu_rate_limited_total{code,scope}` | counter | Rate-limit/quota/budget rejections (including `budget_exceeded`) |
| `airu_pool_failures_total{code,upstream}` | counter | Connection pool queue full/timeout |
| `airu_config_reloads_total{result}` | counter | Successful/failed config hot reloads (success/failure) |
| `airu_http_requests_total{method,path,status}` | counter | Management plane/dashboard/static asset HTTP requests (paths are grouped, e.g. `/api/*`) |
| `airu_http_request_duration_seconds_*` | histogram | Duration distribution of the above non-inference requests |
| `airu_go_goroutines` / `airu_go_memstats_*` / `airu_go_gc_*` | gauge/counter | Go runtime: goroutines, heap/system memory, GC count and pause time, last GC time |
| `airu_api_keys{state}` / `airu_api_keys_expiring_soon` | gauge | Number of valid/revoked/expired API keys and number expiring within 7 days |
| `airu_api_key_requests_total{key_id,name}` / `errors_total` / `tokens_total` / `cost_usd_total` | counter | Per-key usage statistics (requests, errors, tokens, estimated cost in USD) |
| `airu_api_key_active{key_id,name}` / `airu_api_key_expires_timestamp_seconds{key_id,name}` | gauge | Whether each key is valid and its expiry timestamp (0=never expires) |
| `airu_cache_hits_total` / `misses_total` / `entries` | counter/gauge | Response cache hits/misses/current entry count (produced when `cache.enabled=true`) |
| `airu_cache_semantic_hits_total` / `semantic_stores_total` / `semantic_errors_total` / `semantic_entries` | counter/gauge | Semantic cache hits/index writes/embedding errors/current semantic index entries |
| `airu_cache_invalidations_total` | counter | Number of cache invalidation operations by model/key/organization or full invalidation |
| `airu_cache_coalesced_total` | counter | Number of times identical non-streaming requests were coalesced via singleflight and directly reused the cache-fill result |
| `airu_guardrail_hits_total{guardrail,action}` | counter | Built-in guardrails and external hook results (pii_redaction / prompt_injection / block_pattern / hook_pre / hook_post × allow/block/rewrite/error/redacted/log) |
| `airu_audit_ship_total{result}` | counter | External audit log shipping results (`success` / `failure` / `dropped`) |
| `airu_api_key_daily_cost_usd` / `monthly_cost_usd` | gauge | Per-key estimated cost today/this month (USD) |
| `airu_jwt_jwks_keys` | gauge | Number of JWKS signing keys cached for inference JWT auth (produced when `jwtAuth.enabled=true`) |
| `airu_jwt_jwks_fetches_total{result}` | counter | Number of JWKS refresh attempts (`success` / `failure`) |
| `airu_jwt_jwks_last_success_timestamp_seconds` | gauge | Last successful JWKS refresh time (Unix seconds; on failure the old cache is kept and can be used to alert on rotation/reachability) |
| `airu_jwt_verifications_total{result}` | counter | Inference JWT verification results (`success` / `failure`, including results after forced refresh for an unknown kid) |
| `airu_discovered_models{upstream}` | gauge | Number of models discovered from each upstream's `/v1/models` (produced when `modelDiscovery.enabled=true`) |
| `airu_model_discovery_last_success_timestamp_seconds{upstream}` | gauge | Last successful model discovery time per upstream (Unix seconds) |
| `airu_distributed_errors_total` | counter | Number of multi-replica Redis shared-state operation errors (rate limits/quotas/budgets/organization rate limits/shared ledger/audit/API key statistics/sessions/reports/control-plane snapshots, etc.) |
| `airu_cluster_leader_enabled` | gauge | Whether Redis lease-based leader election is enabled (1/0) |
| `airu_cluster_leader` | gauge | Whether this replica currently holds the cluster leader lease (1=leader, emitted only when leader election is enabled) |
| `airu_cluster_leader_term` | counter | Leader term sequence number observed by this replica |

Prometheus scrape example:

```yaml
scrape_configs:
  - job_name: airu
    static_configs:
      - targets: ['airu:8080']
```

## 2. OpenTelemetry Trace (OTLP/HTTP JSON)

Configure `observability.tracing.enabled=true` and `otlpEndpoint` (e.g. `http://otel-collector:4318`; `/v1/traces` is appended automatically, or you can specify the full path directly).

- Supports inbound W3C `traceparent`, preserves the trace-id, generates a new server span-id and propagates a new `traceparent` upstream;
- Span attributes: `http.request.method`, `url.path`, `gen_ai.request.model`, `gateway.request_id`, `gateway.stream`, `gateway.upstream.id/name`, `http.response.status_code`, `gateway.attempt`, `gateway.error`;
- Sampling rate `sampleRate` (0–1); async batch export configurable via `batchSize` (default 128), `flushIntervalMs` (default 2000), `maxQueueSize` (default 512; when the queue is full, records are dropped and counted without blocking requests);
- Custom request headers `headers` (e.g. `Authorization: Bearer ...`), TLS config `tlsCaFile` / `insecure`, per-attempt timeout `timeoutMs`;
- Failures (network error / HTTP 429 / 5xx) are retried with exponential backoff per `retryMax` (default 3) and `retryBackoffMs` (default 200ms);
- No third-party SDK dependencies (OTLP JSON export implemented purely with the Go standard library).

## 3. Audit Log

Enabled by default and persisted to `<dataDir>/audit.jsonl` (JSON Lines, 0600; rotated to `.1` when exceeding `maxFileMb`; `maxEntries` retained in memory).

Each audit record contains `prevHash`/`hash` (SHA-256 hash chain, continuous across `.1` rotation files); `GET /api/audit/verify` verifies whether the chain has been tampered with, and the audit log page in the dashboard provides a "Verify hash chain" button.
Audit actions (`action`):

- `login` (including MFA / LDAP / OIDC) / `logout` / `change_password`
- `mfa_setup` / `mfa_enable` / `mfa_disable`
- `session_revoke` / `session_revoke_others` (multi-session management revocation)
- `user_create` / `user_update` / `user_delete` / `user_mfa_reset`
- `config_update` / `tenant_config_update` (tenant config API)
- `model_discovery_refresh` (manually triggered via `/api/models/discover`)
- `api_key_create` / `api_key_revoke` / `api_key_rotate`
- `cache_invalidate`
- `invoice_close` / `billing_reconcile` / `billing_sync`
- `datasource_test` / `upstream_test`
- `report_start` / `report_stop` / `report_history` / `report_delete`
- `cluster_sync` (if enabled)
- When `distributed` is enabled, audit logs are written to a Redis shared list (global hash chain; `GET /api/audit` and `/api/audit/verify` read the shared chain), while the local `audit.jsonl` remains as a replica backup
- Audit log file permissions are 0600, rotated to `.1`; old entries without hash fields are skipped compatibly during verification

Fields: `id`, `time` (milliseconds), `actor`, `role`, `org` (only in events with organization context), `ip`, `action`, `target`, `detail`, `ok`, `prevHash`, `hash`. Entries with `org` append the org field when computing the hash; old entries (without `org`) keep the compatible hash algorithm, so `GET /api/audit/verify` still passes.

Query: `GET /api/audit?limit=&action=&actor=&since=&until=&org=`, or log in to the dashboard's "Audit Log" page. Tenant administrators (`org_admin`) can only query entries for their own organization; the server enforces filtering by the belonging organization; global administrators can filter any organization via `org=`.

### 3.1 Audit Shipping (Webhook / Syslog)

Configure `observability.audit.ship` to asynchronously ship each new audit record to a SIEM / log platform:

```json
{
  "observability": {
    "audit": {
      "enabled": true,
      "ship": {
        "enabled": true,
        "type": "webhook",
        "url": "https://siem.example.com/ingest",
        "protocol": "udp",
        "timeoutMs": 2000,
        "headers": { "Authorization": "Bearer <token>" }
      }
    }
  }
}
```

- **Webhook** (`type: "webhook"`): `POST` the JSON of a single audit record (identical to each line of `audit.jsonl`, including `prevHash`/`hash`), `Content-Type: application/json`, optional `headers`; HTTP 2xx is considered success.
- **Syslog** (`type: "syslog"`): RFC5424 message `<134>1 <RFC3339 time> <hostname> airu - AUDIT - <audit record JSON>`; `url` supports `host:port` (UDP/TCP selected by `protocol`), `udp://host:port`, `tcp://host:port`; TCP is newline-terminated.
- **Async buffering**: internal queue capacity 1024; `Add` never blocks requests; when the queue is full, that outgoing record is dropped and `airu_audit_ship_total{result="dropped"}` is incremented; send success/failure (network error, timeout, or non-2xx) are counted as `success`/`failure` respectively; local writes to `audit.jsonl` are unaffected by shipping.
- **Graceful shutdown**: on process stop, the queue is drained best-effort (waiting at most ~3 seconds); records still failing are not retried (shipping is best-effort; archival is based on `audit.jsonl`).
- **Ordering**: each shipped message's `id` increments and carries the local hash chain fields; receivers can continue verifying integrity via `hash`/`prevHash`. Shipped content includes client IP, actor, and operation details, so use TLS/trusted networks and protect the Token in `ship.headers` (with static encryption enabled, it is stored on disk encrypted with the config).

## 4. Logs and Reports

- Real-time logs: ring buffer + SSE push, including full date/time, client IP, model, upstream, retry/rate-limit/connection-pool events;
- Console format selectable as `text` (human-readable) or `json` (one structured JSON per line), `logging.level` controls the minimum level (`debug` / `info` / `warn` / `error`);
- Access log separation: `logging.accessLog=false` stops writing route/done/retry access records to the main ring buffer/SSE; meanwhile `logging.accessFile` (a relative path under the data directory, e.g. `access.jsonl`) can additionally write access records to a separate JSONL file (0600, 50MB rotates to `.1`);
- Request logs do not record prompt/response text content, nor plaintext API keys;
- Peak reports: `/api/reports/*` and the embedded dashboard's "Peak Reports" page, supporting retroactive generation for historical ranges and CSV/JSON/standalone HTML export;
- The dashboard defaults to English and can switch to Simplified Chinese (top-right `中/EN` button or `?lang=zh`; `?lang=en` forces English; translation is applied client-side, so free-form backend error/audit text may still be Chinese);
- In cluster mode, each replica's audit and reports are local state and are not merged (experimental cluster limitation).
