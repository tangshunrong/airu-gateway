# Airu

**Airu** (AI Routing Unit) — a lightweight LLM gateway for queue- and KV-aware routing, connection pooling, and per-token governance. Works with any OpenAI-compatible inference service: vLLM, SGLang, TGI, Ollama, llama.cpp, hosted APIs and more.

[简体中文](README.zh.md) | English

Airu sits in front of **OpenAI-compatible inference services** and turns real-time instance metrics into a closed routing, admission and backpressure loop: metrics-aware load balancing, adaptive concurrency and FIFO queueing, per-machine scaling, session affinity, API Key and per-token governance, observability, audit logging and multi-replica control-plane synchronization. **A single Go static binary, zero external dependencies, embedded admin console.**

[![Go](https://img.shields.io/badge/Go-1.23%2B-00ADD8.svg)](https://go.dev/)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)
[![Platform](https://img.shields.io/badge/platform-linux%20arm64%20%7C%20x86__64%20%7C%20windows-lightgrey.svg)](#build)

---

## Why Airu

Ordinary reverse proxies only choose between "round-robin / least-connections" and cannot see what is happening inside an inference instance. Airu feeds real-time signals from inference engines and accelerators (optional) into a closed **routing + admission + backpressure** loop — even if upstreams expose no metrics at all, it can still run as a pure OpenAI-compatible proxy + dynamic connection pool + rate-limiting/Key management gateway:

- **Knows whether each instance can accept a request right now**: reads `running`, `waiting`, KV Cache, accelerator utilization, HBM/VRAM, temperature and in-flight tokens;
- **Dynamic concurrency + queueing**: automatically tightens concurrency when an instance is unhealthy; excess requests are queued FIFO instead of immediately returning 503;
- **Automatic scaling by machine count**: concurrency/queue/queue-overload thresholds for 8-machine and 4-machine instances scale automatically with the machine count, no more one-size-fits-all;
- **Pausing admission on engine queue overload**: when the engine `waiting` metric (vLLM, etc.) exceeds "per-machine threshold × machine count", the instance is deemed overloaded; scheduling avoids it and concurrency drops to a safe level, recovering automatically once the metric falls back;
- **LLM-oriented traffic governance**: SSE streaming pass-through, retry before the first byte, session affinity, multiple models and listener ports, model name rewriting, VIP priority and guaranteed baseline capacity for normal traffic;
- **Out-of-the-box observability and security**: `/metrics`, OpenTelemetry OTLP Trace, audit logs, unified API Key management, three-level permissions;
- **Single binary, zero dependencies**: no Redis / MySQL / MQ / Kubernetes required (K8s optional); suitable for on-premise, bare-metal, edge and offline environments.

> Positioning: Airu focuses on **scheduling and backpressure for OpenAI-compatible inference services**. It is not tied to any model or vendor, nor is it a multi-vendor SaaS API aggregation platform; all API Key, quota and observability capabilities are designed around "keeping inference services stably running at full capacity".
> Metrics collection is an optional enhancement: direct vLLM `/metrics` scraping and the vLLM Prometheus template work out of the box; SGLang/TGI/Ollama/OpenAI-compatible backends can use only the proxy, rate limiting, dynamic pool, API Key and observability capabilities, or plug in their own metrics through custom PromQL templates.

---

## Console preview

![Dashboard](docs/screenshots/dashboard.png)

| Playground | Categorized settings |
|---|---|
| ![Playground](docs/screenshots/playground.png) | ![Settings](docs/screenshots/settings.png) |

![Usage & billing](docs/screenshots/billing.png)

Animated tour: `docs/screenshots/tour.gif`. Try it locally with `./scripts/demo.sh` or Docker Compose — see [Local Demo](docs/DEMO.md).

---

## Architecture

![Airu architecture](docs/architecture.png)

> Static architecture diagram: `docs/architecture.png` (vector source: [docs/architecture.svg](docs/architecture.svg)). Below is the Mermaid source version (renderers that support Mermaid can display it directly):

```mermaid
flowchart LR
    subgraph Clients["Clients / SDK / Business systems"]
        C1["OpenAI SDK / curl"]
        C2["Internal apps / Agents / Multi-turn chat"]
    end

    subgraph Gateway["Airu single binary (Go)"]
        direction TB
        L1["Multiple listener ports /v1/*<br/>per-model port isolation"]
        L2["Admin API & embedded dashboard<br/>/api/* · /metrics · /healthz"]
        AUTH["Auth & RBAC<br/>viewer read-only / admin / superuser<br/>signed sessions (cluster mode)"]
        KEYS["API Key management<br/>SHA-256 hash · expiry · revocation"]
        POL["Ingress policy<br/>rate limits RPM/TPM/concurrency/daily & monthly quotas<br/>IP block · low-priority IP · VIP"]
        AFF["SSE pass-through / session affinity<br/>retry on failure before first byte"]
        SCHED["Metrics-aware scheduler<br/>load score (KV/waiting/running/NPU/HBM/Temp/Tokens)"]
        POOL["Dynamic connection pool<br/>scaled by machine count · adaptive concurrency · FIFO queue<br/>pause admission on vLLM waiting overload"]
        OBS["Observability<br/>/metrics · OTLP Trace · audit JSONL"]
        SYNC["Cluster control-plane sync<br/>HMAC-signed peer-to-peer replication"]
    end

    subgraph Collect["Metrics collection layer"]
        DIR["Direct /metrics scraping (vLLM and other engines, optional)"]
        PROM["Prometheus<br/>custom PromQL templates (accelerator / engine metrics)"]
        COL["Collector<br/>1s scrape · load normalization · machine-count parsing"]
    end

    subgraph Upstreams["Inference instances (each instance may span multiple machines)"]
        U1["OpenAI-compatible instance A<br/>8 machines · 8 concurrency each → 64"]
        U2["OpenAI-compatible instance B<br/>4 machines · 8 concurrency each → 32"]
        U3["OpenAI-compatible instance C<br/>single machine"]
    end

    subgraph Peers["Other Airu replicas in the same cluster"]
        P1["Airu replica 2"]
    end

    C1 --> L1
    C2 --> L1
    L1 --> AUTH --> KEYS --> POL --> AFF --> SCHED --> POOL --> U1
    POOL --> U2
    POOL --> U3
    U1 -. "engine metrics (optional)" .-> DIR
    U2 -. "engine metrics (optional)" .-> DIR
    U3 -. "engine metrics (optional)" .-> DIR
    DIR --> COL
    PROM --> COL
    COL -- "load score / health / waiting" --> SCHED
    COL -- "healthCap / pressure" --> POOL
    L2 --> OBS
    L2 --> SYNC
    SYNC <-- "HMAC state sync" --> P1
```

### Request lifecycle (simplified)

```text
Client ──► Listener(/v1/*) ──► IP block ──► API Key ──► Auth/RateLimit
                                                          │
                                                          ▼
                                   Metrics-aware Scheduler (load score + affinity)
                                                          │
                                                          ▼
                          Dynamic Pool (per-instance, per-machine scaled, FIFO queue)
                                                          │
                                                          ▼
                  OpenAI-compatible upstream (vLLM/SGLang/TGI/Ollama/API) ──► SSE / JSON response
                                                          │
                                     metrics + OTLP span + audit (admin actions)
```

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for more detail on the data plane/control plane, scheduling formulas, the dynamic connection pool state machine and the cluster sync protocol.

---

## Key features

### 1. Metrics-aware intelligent scheduling and dynamic backpressure

- Composite load score (when metrics collection is enabled): a weighted calculation over `KV Cache`, engine `waiting`, `running`, accelerator utilization, HBM/VRAM, temperature and in-flight tokens; for pure OpenAI-compatible backends without metrics, it automatically falls back to the gateway's local in-flight tokens / round-robin;
- Overloaded/cooling-down instances are avoided automatically; failures before the first byte are retried automatically on the next candidate instance;
- Dynamic connection pool: effective concurrency per instance = `min(adaptiveLimit, healthCap, max)`; the higher the pressure, the lower the limit;
- Adaptive failure handling: concurrency is scaled down by a factor on upstream failure/timeout and recovers in time-based steps;
- FIFO queueing + `queueTimeoutMs` + `maxQueue`; per-model override via `models[].maxQueue`;
- **Per-machine scaling** (enabled by default): concurrency/queue/overload thresholds, the vLLM `waiting` / `running` full-scale values and in-flight token capacity all scale automatically as per-machine value × instance machine count; the machine count comes from `upstreams[].machineCount` or the number of distinct hosts in `monitor.npuTarget`;
- When vLLM `waiting` exceeds `scheduler.thresholds.waiting × machine count`, admission is held (concurrency drops to `overloadConcurrency × machine count`) and recovers automatically once it falls back;
- **Inference-aware scheduling enhancements**: gateway dynamic-pool queue depth is included in the load score (`weights.queue`), engine prefix-cache hit rate is included in the load score (`weights.prefixCache`), and optional soft prefix-cache affinity routing (preferentially reuses the cached instance by prompt-prefix hash; yields automatically under overload/cool-down; `scheduler.prefixCache`); per-model `maxConcurrency` / `requestTimeoutMs` / `idleTimeoutMs` policies;
- VIP priority + guaranteed baseline capacity for normal traffic; low-priority IPs queue behind others; safe throughput is retained under overload/cool-down.

### 2. LLM traffic governance

- Multi-model ↔ multi-upstream-instance routing: multiple replicas of the same model, multiple models on the same instance, model aliases (`aliases` resolution + upstream model name rewriting via `upstreamModel`);
- OpenAI-compatible endpoints: `/v1/chat/completions`, `/v1/completions`, `/v1/embeddings`, `/v1/responses` and generic pass-through for other `/v1/*` endpoints; local responses for `/v1/models` and `/v1/models/{id}`;
- Anthropic Messages API compatibility: `POST /v1/messages` and `/v1/messages/count_tokens` accept Claude SDK / Claude Code requests (`x-api-key` or Bearer), translate system blocks, text/image/tool_use/tool_result content, tools/tool_choice, stop sequences and streaming SSE events to/from OpenAI-compatible `/v1/chat/completions` upstreams, and return Anthropic-shaped responses/errors; `GET /v1/models` also returns Anthropic format when `anthropic-version` is sent;
- Per-model listener ports (`listeners`); the main port can be reserved for the admin plane only;
- Chunk-by-chunk SSE pass-through, time-to-first-token (TTFT) statistics, immediate upstream cancellation on client disconnect;
- Session affinity (request header / request body field / content fingerprint, LRU + TTL), with automatic fallback and rebinding on overload/cool-down;
- Rate limits and quotas: RPM, TPM, concurrency, per-request input/output token caps, daily/monthly request and token quotas (persisted to disk);
- **Per-Key policies**: model allowlist, per-Key quota overrides, lifetime spend budget (`budgetUsd`, estimated from model unit prices), usage/token/spend statistics, key rotation (old Key invalidated immediately);
- **Optional in-memory response cache** (`cache`, disabled by default): exact-match cache for non-streaming JSON, tenant isolation, TTL + LRU; cache hits do not incur upstream cost;
- **Optional CORS** (`cors`, disabled by default): for direct browser calls;
- Upstream compatibility: custom `apiKeyHeader/apiKeyPrefix` for static keys, Azure-style `query` parameters (e.g. `api-version`), OAuth2 `client_credentials` (token caching), AWS SigV4 signing, mTLS client certificates / custom CA, per-gateway-Key mapping of multi-tenant upstream credentials;
- **Fallback and request policies**: `models[].fallbackModels` cross-model fallback chain (switches in order if the primary model fails before the first byte); `defaultParams/overrideParams/removeParams` parameter defaults / forced overrides / removal; `routeRules` route to a specified upstream subset by Header / API Key name, ID or team;
- **Guardrails and external policy hooks**: built-in PII redaction (email/phone/ID number/card number), prompt-injection detection, custom block regexes, prompt length cap; `hooks.preRequest/postResponse` external HTTP policy callbacks (allow/block/rewrite, fail-open/closed), for integrating external moderation/authentication/content policies;
- **Cache extensions**: canonical JSON cache keys + `ignoreFields`, optional SSE stream caching, disk persistence (`cache.json`), shared Redis cache (RESP `GET/SET PX`); cache hits are not billed;
- **Teams, budgets and billing**: API Key `team` grouping, team daily/monthly budgets, per-Key lifetime/daily/monthly budgets, billing CSV/JSON export;
- IP range blocking (silent disconnect), low-priority IP ranges; VIP tokens are admitted first and do not consume normal quota.

### 3. Unified API Key management

- The gateway issues `airu_...` API Keys; the server stores only the SHA-256 hash and its prefix/suffix;
- Supports name, notes, expiry and revocation; the Key plaintext is returned only once at creation;
- With `apiKeys.requireForInference: true`, `/v1/*` must carry a valid Key (`Authorization: Bearer` or `x-api-key`);
- Gateway-issued Keys are **not forwarded to upstreams by default** (to avoid leaking secrets into upstream logs); if an upstream really needs the client credential passed through, set `apiKeys.forwardClientKey: true`;
- **Busy/off-peak model access**: define recurring weekly busy/off-peak windows (`timeSchedule`, with timezone, explicit busy or off-peak mode and overnight windows), then give each Key **all-day models** (`models`) and **off-peak-only models** (`offPeakModels`). Off-peak-only models return 403 `model_offpeak_only` and are hidden from `/v1/models` while busy, and become available during off-peak; Keys with only off-peak models are also supported;
- The dashboard has a built-in **API Keys** page: create/edit/rotate/revoke Keys, set all-day/off-peak model lists, view usage statistics/spend/expiring-soon reminders and the current busy/off-peak state, and toggle "enforce validation" and "forward client Key to API upstream" with one click; corresponding endpoints: `GET/POST /api/keys`, `PUT /api/keys/{id}`, `POST /api/keys/settings`, `POST /api/keys/{id}/rotate`, `POST /api/keys/{id}/revoke`, `DELETE /api/keys/{id}`.

### 4. Out-of-the-box observability

- **Prometheus `/metrics`**: inference request count/latency/TTFT histograms, upstream health/load score/in-flight/connection pool, rate-limit rejections, pool failures, config version/hot-reload count, admin-plane HTTP requests, Go runtime (goroutines/memory/GC), per-Key usage and spend, cache hits, API Keys nearing expiry, etc.;
- **OpenTelemetry Trace**: generates/forwards W3C `traceparent` and exports inference request spans over OTLP/HTTP JSON (standard-library implementation, no SDK dependency); supports custom headers, custom CA / skip verification, timeout, batch size, flush interval, queue limit and failure backoff retries;
- Optional `observability.pprofEnabled` exposes goroutine/heap/CPU profiles that require admin authentication; audit logs carry a SHA-256 hash chain verified via `GET /api/audit/verify`, and support external shipping (`observability.audit.ship`: Webhook or Syslog RFC5424 UDP/TCP, asynchronously buffered so requests are not blocked, `airu_audit_ship_total{result}` metric); default security response headers (CSP / nosniff / X-Frame-Options / Referrer-Policy / Permissions-Policy);
- **Encryption at rest**: optional `encryption` performs field-level encryption on sensitive fields in `config.json` and `api-keys.json` (local AES-256-GCM / Vault KV / Vault Transit / AWS KMS, implemented with the standard library only); the master key is read only from an environment variable or a 0600 key file, with multi-key decryption for old key rings and one-command rotation via `--rekey`; configuration supports `${ENV:NAME}` / `${FILE:path}` secret references; startup fails closed if keys are missing or wrong;
- **Identity and multi-tenancy**: native OIDC (authorization code + PKCE + JWKS verification), LDAP/AD, JWT authentication for inference endpoints (`jwtAuth`, scheduled JWKS refresh / forced refresh on rotation and metrics), TOTP MFA + recovery codes, mandatory MFA policy `mfaPolicy`, multi-session management with remote revocation, local multi-user support with fine-grained permissions (`config:read/write`, `keys:manage`, `audit:read`, `billing:read`, `reports:manage`, `tenant:manage`, `users:manage`, `super:manage`, `cache:manage`), organization/team/org-level budgets and rate limits, tenant isolation for models/upstreams/routes/audit, and the tenant configuration API `/api/tenant/config`;
- **Distributed state and routing intelligence**: `distributed` uses Redis to share rate limits/quotas/budgets across replicas (configurable fail-open/closed; standalone / Sentinel / Cluster / TLS), and also shares the usage ledger, audit chain, API Key statistics, session metadata, reports and control-plane snapshots, with built-in Redis lease-based leader election; sticky canary splitting (by user/tenant/Key/team/org/IP/Header, with per-request randomness retained), semantic/complexity cost routing `costRouting`, latency/cost-aware scheduling with automatic latency-SLO weights, error-rate outlier ejection, same-request hedging `hedging` (non-streaming), cross-region failover `regions`, and per-upstream independent RPM/TPM/concurrency limits and timeouts;
- **Cache and content safety**: semantic cache (local hashed vectors or OpenAI-compatible embedding APIs, with multi-provider embedding failover and rerank reordering), singleflight coalescing for identical non-streaming requests to prevent cache stampedes, per-model TTL (`models[].cacheTtlMs`), encryption at rest for disk/Redis cache (`cache.encrypt`), cache invalidation by model/Key/org, Redis cache with Sentinel/Cluster/TLS support, caching disabled by default for heterogeneous upstream models, pluggable external moderation provider `guardrails.moderation`;
- **Automatic model discovery**: `modelDiscovery` periodically probes upstream `/v1/models`, automatically merges them into `/v1/models` and can automatically route undeclared models (keeping org isolation; supports manual refresh via `POST /api/models/discover` and Prometheus metrics);
- **Billing and reconciliation**: itemized cached/audio/image pricing, monthly aggregates + 90-day hourly usage ledger, `/api/billing/usage` queries by hour/day/month (JSON/CSV), JSON/CSV/HTML invoices and settlement archiving, external statement reconciliation, HMAC-signed billing webhook;
- **Audit log**: operations such as login / password change / config changes / API Key create·rotate·revoke / datasource and upstream tests / report start·stop·historical generation·deletion / cluster sync are written to `<dataDir>/audit.jsonl` (auto-rotated) and can be queried on the dashboard's **Audit Log** page;
- Real-time logs (full timestamp + client IP + model + upstream + retry/pool/rate-limit events); the console supports `text` / `json` formats and log-level filtering; access logs can be separated into `access.jsonl` (`logging.accessLog=false` + `logging.accessFile`, 50MB rotation);
- Peak-load reports: manual start/stop, backfill generation for historical ranges, CSV/JSON/standalone HTML export;
- The dashboard defaults to English and supports switching to Simplified Chinese (the `中/EN` button or `?lang=zh`; `?lang=en` forces English): all pages, forms/modals, settings cards, validation messages and toasts, empty states, the login page, and common live logs for routing/retry/done/system/config/model discovery/circuit breaker/connection pool are translated client-side (free-form server/upstream error messages may remain Chinese).
- **Console layout & operational pages**: grouped sidebar navigation (Observe / Playground / Routing / Access & Billing / Security / System); an online **Playground** for streaming/non-streaming `/v1/chat/completions` tests; **Usage & Billing** (hourly/daily/monthly usage queries + CSV export, invoices with JSON/CSV/HTML export, close/archive, webhook sync, external reconciliation); **Tenant Config** for org-bound admins (own models/upstreams JSON editor, organization budgets and rate limits); response-cache invalidation modal and model-discovery refresh action; settings split into 7 categories with advanced editors for identity providers (OIDC/LDAP/JWT/proxy SSO), persistence encryption/security headers/CORS, tracing & audit shipping, hooks/guardrails/moderation, billing webhook, cluster sync/leader election and teams; accessibility improvements (skip link, landmarks, modal focus trap/restore, labeled controls).

### 5. Security and multi-user

- Three permission levels: viewer read-only (dashboard/logs/reports/redacted config), admin (basic configuration), superuser (advanced policies such as rate limiting/blocking/VIP);
- Optional trusted reverse-proxy header SSO (`sso`, working with oauth2-proxy/Authentik/Authelia to provide OIDC/LDAP/MFA); only sources in `trustedProxies` are trusted;
- If no password is configured on first start, **a strong random admin/superuser password is generated automatically**, hashed with PBKDF2-HMAC-SHA256 (600,000 iterations) and stored in `auth-state.json`, printed only once and written to `INITIAL_CREDENTIALS.txt` (0600); change it immediately after your first login and delete that file;
- Four-element password policy (length 8–128, upper and lowercase letters + digits + special characters, whitespace/control characters forbidden); change password online after login;
- Login brute-force protection: 5 failures for the same IP + account within 10 minutes, or 20 failures from the same IP, trigger a temporary 5-minute lockout and return `429` + `Retry-After`;
- Atomic config saves + `.bak` backups + rollback on validation failure; all sensitive configuration (datasource/upstream credentials, `auth` passwords) is redacted by role.

### 6. Multi-replica / HA control plane (optional, experimental)

> Cluster control-plane sync is marked **experimental**: with `distributed.enabled` (Redis), rate limits/quotas/budgets, the usage ledger, audit hash chain, API key stats, session metadata, report data and the control-plane snapshot are shared across replicas; dynamic connection pool counters, scheduler state, the collector metrics cache, session affinity, the prefix-cache table, the in-memory response cache and active report sampling remain replica-local. Control-plane snapshot merging is still last-write-wins, and peer snapshots are HMAC-signed but not encrypted, so use them only on a private network or over TLS. Single-node production deployments do not need to enable it.

- `cluster.enabled: true` + a shared `AIRU_CLUSTER_SECRET`: replicas synchronize **config, API Keys and auth-state** through HMAC-SHA256-signed internal endpoints;
- In cluster mode, login sessions become **HMAC stateless signed tokens**: any replica can verify them, old tokens are invalidated automatically after a password change, and logout revocations are broadcast to all replicas;
- Inference traffic is naturally active-active; control-plane changes are last-write-wins, pulled periodically from peers;
- See [docs/HA.md](docs/HA.md) for details (including TLS/private-network deployment recommendations and notes on each replica's local counters).

### 7. Minimal delivery and deployment

- **Go 1.23+, pure standard library**, single static binary, cross-compiles for Linux ARM64 / x86_64 / Windows;
- Embedded single-page admin console (HTML/CSS/JS embedded in the binary; no Node build/runtime dependency);
- A single `config.json`; no external database/cache/message queue required;
- Ships with Dockerfile, docker-compose, systemd unit, Helm Chart, and GitHub Actions CI (multi-architecture Docker builds and container smoke tests, Helm lint/template, golangci-lint, govulncheck, release signing and SBOM);
- Built-in `airu --healthcheck` health probe (for container `HEALTHCHECK` / Kubernetes / scripts; probes `/healthz`); `--backup/--restore` for data directory backup and restore;
- **Local demo & docs site**: one-command local demo (`./scripts/demo.sh` or `docker compose -f deploy/demo/docker-compose.yml up --build`) with a stdlib mock LLM upstream (`cmd/mockllm`), pre-populated models/pricing/cache/teams and demo credentials ([docs/DEMO.md](docs/DEMO.md)); static documentation site generator `cmd/docsite` with client-side search (`go run ./cmd/docsite -out site`) and a GitHub Pages workflow;
- **Lightweight, high-performance, low overhead**: optional features (Tracing / cache / CORS / mandatory API Keys) are disabled or lazy by default; when there are no requests, only the watchdog/collector/reports run on their configured periods; proxy-layer latency under local loopback mock load testing is sub-millisecond; see [docs/BENCHMARK.md](docs/BENCHMARK.md).

---

## Quick start

> New here? The [Quick Start guide](docs/QUICKSTART.md) walks through the demo, connecting your first upstream, sending requests and enabling API keys. For the full console tour, see the [User Guide](docs/USER_GUIDE.md).

### Build

```bash
# Requires Go 1.23+
go build -o airu .
./airu --version
```

Cross-compilation examples:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o dist/airu-linux-arm64 .
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o dist/airu-linux-amd64 .
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o dist/airu.exe .
```

### Run (minimal configuration)

```bash
mkdir -p ./data
cp configs/minimal.json ./data/config.json
./airu --config ./data/config.json --data-dir ./data --port 8080
```

If no password is configured on first start via `AIRU_ADMIN_PASSWORD` / `AIRU_SUPER_PASSWORD` / `--admin-password` / `config.json auth`, the log prints a randomly generated admin and superuser password once and writes them to `<dataDir>/INITIAL_CREDENTIALS.txt`.

```bash
# Call the inference API (make sure the upstream address in configs/minimal.json is reachable)
curl http://127.0.0.1:8080/v1/models
curl http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"chat-model","messages":[{"role":"user","content":"hello"}]}'

# Open the console
open http://127.0.0.1:8080/     # or visit in a browser
```

See [configs/airu.example.json](configs/airu.example.json) for the full example configuration.

### Enable API Key enforcement

1. Log in to the console → **API Keys** → **Create API Key**, and save the plaintext `airu_...`;
2. Set `"apiKeys": { "requireForInference": true }` in the configuration (via configuration import or PUT `/api/config`);
3. Clients calling `/v1/*` must send `Authorization: Bearer airu_...` or `x-api-key: airu_...`.

### Enable observability

```json
"observability": {
  "metricsEnabled": true,
  "metricsPath": "/metrics",
  "metricsRequireAuth": false,
  "tracing": {
    "enabled": true,
    "otlpEndpoint": "http://otel-collector:4318",
    "sampleRate": 1.0,
    "serviceName": "airu"
  },
  "audit": { "enabled": true, "maxEntries": 5000, "maxFileMb": 20 }
}
```

```bash
curl http://127.0.0.1:8080/metrics
```

---

## Deployment options

| Method | Description | Docs |
|---|---|---|
| Binary + systemd | Recommended for bare metal / VMs / intranet ARM64 servers; supports the built-in `--daemon` mode | [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) |
| Docker | Multi-stage build producing a static image, runs as non-root | [Dockerfile](Dockerfile) · [docker-compose.yml](docker-compose.yml) |
| Kubernetes / Helm | Deployment + Service + ConfigMap + ServiceMonitor | [deploy/helm/airu](deploy/helm/airu) |

---

## Configuration at a glance

```json
{
  "scheduler": {
    "weights": { "kvCache": 1.0, "waiting": 1.0, "running": 0.4, "npuUtil": 0.5, "npuHbm": 0.4, "npuTemp": 0.3, "inflight": 1.0 },
    "fullScale": { "waiting": 4, "running": 32 },
    "thresholds": { "kvCache": 90, "waiting": 2, "npuUtil": 95, "npuHbm": 95, "npuTemp": 90 }
  },
  "dynamicPool": {
    "enabled": true, "perMachine": true,
    "minConcurrency": 4, "maxConcurrency": 0, "initialConcurrency": 0, "overloadConcurrency": 1,
    "decreaseFactor": 0.5, "recoveryIntervalMs": 2000, "recoveryStep": 0,
    "queueTimeoutMs": 30000, "maxQueue": 2000, "metricPressure": true, "pressureStart": 0.6
  },
  "upstreams": [
    { "id": "llm-01", "name": "LLM Node 01", "baseUrl": "http://127.0.0.1:8000",
      "monitor": { "npuEnabled": true, "npuSourceId": "prom-main", "npuTarget": "127.0.0.1:9100", "npuChips": "0,1", "vllmMode": "off" } }
  ],
  "models": [
    { "name": "chat-model", "upstreams": ["llm-01"] }
  ]
}
```

See [docs/CONFIGURATION.md](docs/CONFIGURATION.md) for the full field reference.

---

## Documentation

**Start here**

- [Quick Start](docs/QUICKSTART.md): build, run, first request, API keys and troubleshooting
- [User Guide](docs/USER_GUIDE.md): console tour, roles, routing, tenants, billing and daily operations
- [Local Demo](docs/DEMO.md): try the console in one minute with mock upstreams

**Reference and operations**

- [Architecture](docs/ARCHITECTURE.md) · [Configuration Reference](docs/CONFIGURATION.md) · [JSON Schema](docs/config.schema.json) · [Config Compatibility & Migration](docs/CONFIG_MIGRATION.md)
- [HTTP API](docs/API.md) · [OpenAPI 3.1 specification](docs/openapi.yaml)
- [Deployment Guide](docs/DEPLOYMENT.md) · [Multi-replica and HA Cluster (experimental)](docs/HA.md) · [Observability](docs/OBSERVABILITY.md) · [Load Testing & Performance](docs/BENCHMARK.md)
- [Grafana dashboard](deploy/grafana/airu-dashboard.json) · [Prometheus alert rules](deploy/prometheus/airu-alerts.yml)

**Project and community**

- [Security Policy](SECURITY.md) ([简体中文](SECURITY.zh.md)) · [Support](SUPPORT.md) · [Contributing Guide](CONTRIBUTING.md) · [Changelog](CHANGELOG.md)
- Simplified Chinese documentation: [README.zh.md](README.zh.md) · [docs/zh/](docs/zh/)
- Static documentation site: run `make docs-site` (or `go run ./cmd/docsite -out site`) to build a searchable local site; the GitHub Pages workflow publishes it on push.

---

## Testing and quality

```bash
go vet ./...
go test ./... -count=1
go test ./... -race -count=1   # requires a platform that supports -race
```

Test coverage: config normalization/validation/hot reload and rollback, scheduling algorithms and per-machine scaling, dynamic connection pool/queueing/priority/model-level queueing, vLLM waiting threshold admission hold, proxy forwarding/SSE/retry/session affinity, rate limits/quotas/budgets, IP blocking/low priority/VIP, roles/permissions/invites/MFA/sessions, OIDC/LDAP/JWT auth, API key lifecycle/enforcement/allowlist/quota overrides/rotation/usage persistence, cache/semantic cache/guardrails/moderation/hooks, billing ledger/invoices/reconciliation/webhook, audit hash chain and external shipping, Redis distributed state/cluster sync/leader election, HA/report sharing, encryption at rest with local/Vault/KMS key sources, model discovery, OpenAPI document coverage, docs site generation, and fuzz seeds for config/password/token parsing. Load testing tool: `cmd/loadtest`; mock upstream: `cmd/mockllm`. `TestBrowserUISmokeGo` launches a real headless browser to render the embedded dashboard and settings pages, runs the built-in accessibility audit and asserts English/Chinese UI copy when Chrome/Chromium/Edge is present locally (skip with `AIRU_SKIP_BROWSER_TEST=1`; specify the browser path with `AIRU_CHROME`).

---

## Project structure

```text
airu/
├── main.go                     # CLI entry: server / --daemon worker / --healthcheck / version, help
├── cmd/
│   ├── loadtest/               # Built-in load generator
│   ├── mockllm/                # Stdlib mock OpenAI-compatible upstream (demo/tests)
│   └── docsite/                # Dependency-free static docs site + client-side search
├── internal/
│   ├── config/                 # Config structs, defaults, normalization, validation, atomic saves; machine-count parsing
│   ├── scheduler/              # Metrics-aware load score and candidate selection
│   ├── prom/                   # Prometheus client, PromQL templates, vLLM /metrics parsing (optional metrics adapters)
│   ├── logger/                 # Ring-buffer logs, stdout color/timestamps, SSE log stream
│   ├── stats/                  # Concurrency/QPS/TTFT quantiles/model stats
│   ├── jwtauth/                # OIDC discovery/JWKS/JWT validation for inference auth
│   ├── secretbox/              # Local AES-256-GCM, Vault Transit and AWS KMS encryption at rest
│   ├── util/                   # IP/CIDR rules, URLs, common utilities
│   └── app/
│       ├── gateway.go          # Lifecycle, listener ports, config hot reload, internal routing
│       ├── proxy.go            # OpenAI-compatible proxy, SSE, retries, dynamic pool calls
│       ├── dynamicPool.go      # Dynamic connection pool, FIFO queue, priority, per-machine scaling
│       ├── collector.go        # Direct + Prometheus metrics collection and aggregation
│       ├── scheduler adapters/affinity/rate limits/quota/reports/watchdog
│       ├── auth*.go / apikeys.go / audit.go / metrics.go / tracing.go / cluster.go / loginGuard.go
│       ├── billing/ledger/invoice/reconcile, identity providers (OIDC/LDAP/JWT/MFA), model discovery, guardrails, cache, hooks
│       └── assets/             # Embedded admin console (index.html / app.css / js/*.js modular sources, concatenated at startup into /assets/app.js)
├── configs/                    # Minimal and full example configurations
├── deploy/                     # systemd / Helm / Grafana / Prometheus / demo Compose
├── docs/                       # Quick start, user guide, architecture, configuration, API, observability, HA, deployment (EN + zh)
├── scripts/                    # Local demo launcher
├── Dockerfile / docker-compose.yml / Makefile
└── .github/workflows/          # CI / Release / Docs site
```

---

## License

Apache License 2.0 — see [LICENSE](LICENSE) for details.
