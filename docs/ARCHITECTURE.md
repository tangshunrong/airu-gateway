# Airu Architecture

[English](ARCHITECTURE.md) | [简体中文](zh/ARCHITECTURE.md)

![Airu architecture diagram](architecture.png)

> Vector source: [architecture.svg](architecture.svg); works in README and documentation previewers.

## 1. Overview

Airu is a single-process, pure Go inference gateway. The same process contains the data plane (proxy/scheduling/connection pool) and the control plane (config/dashboard/API keys/audit/observability/cluster sync), connected through in-memory configuration and runtime state.

```mermaid
flowchart TB
    subgraph Requests["Inference Request Data Plane"]
        REQ["/v1/* requests"] --> IPB["IP blocking"]
        IPB --> APK["API Key validation (optional)"]
        APK --> LIM["Rate limiting / quotas / VIP / low priority"]
        LIM --> RT["Model routing & port isolation"]
        RT --> AFF["Session affinity"]
        AFF --> SCH["Load-score scheduler"]
        SCH --> DYN["Dynamic connection pool"]
        DYN --> UP["Upstream instances (OpenAI-compatible: vLLM / SGLang / TGI / Ollama, etc.)"]
        UP --> MET["Metrics / Trace / logs / statistics"]
    end

    subgraph Control["Control Plane"]
        UI["Embedded dashboard"] --> API["/api/*"]
        API --> CFG["config.json (atomic save + rollback)"]
        API --> KEY["api-keys.json"]
        API --> AUD["audit.jsonl"]
        API --> AUTH["auth-state.json / in-memory session"]
        API --> CL["Cluster Sync"]
    end

    subgraph Collect["Metrics Collection"]
        DIRECT["Direct /metrics (vLLM and other engines, optional)"] --> COL["Collector"]
        PROM["Prometheus queries (accelerator / vLLM and other engine metrics, optional)"] --> COL
        COL --> RUN["Runtime Metrics"]
        RUN --> SCH
        RUN --> DYN
    end

    CFG -.hot reload.-> Control
```

## 2. Request Processing Flow

1. **Connection layer**: accept connections according to the primary port and `listeners` configuration; non-primary ports are isolated by model list; once `listeners` is configured, the primary port serves the management plane only.
2. **Ingress security**:
   - IP range blocking: a hit disconnects TCP immediately (no HTTP response is returned);
   - API Key: when `apiKeys.requireForInference=true`, validate `Authorization: Bearer` / `x-api-key`;
   - Guest/admin/superuser roles only affect the management API; inference endpoints pass client authentication through to the upstream by default.
3. **Request parsing**: parse the JSON request body, extract `model`, `stream`, `messages`/`prompt`, and estimate input tokens (preferring usage/text/image/tools rules).
4. **Governance**:
   - Ingress rate limiting/quotas (RPM/TPM/concurrency, daily/monthly quotas, per-request input/output token limits);
   - Per-model policy: `models[].maxConcurrency` gateway-level model concurrency cap (429 `model_concurrency_exceeded` when exceeded), `requestTimeoutMs` total request timeout (504 `model_timeout`), `idleTimeoutMs` upstream idle timeout override;
   - VIP token matching (bypasses limits without consuming regular quota; reserves slots in the dynamic pool);
   - Low-priority IP range matching (only affects dynamic pool queueing priority).
5. **Routing**:
   - Filter enabled instances and compute the load score (including engine metrics, accelerator metrics, dynamic pool pressure, and prefix cache hit rate); session affinity comes first (if the bound instance is available), prefix cache soft preference second (if enabled and the preferred instance is healthy);
   - Prefer candidates that are not overloaded; when all are overloaded/cooling, a fallback strategy avoids direct rejection where possible.
6. **Dynamic connection pool**:
   - After selecting an instance, request a slot; effective limit `min(adaptiveLimit, healthCap, max)`;
   - When the limit is reached, wait in a FIFO queue; if the queue is full/times out, return 503/504; if candidates remain and `maxAttempts` has not been reached, retry on another instance;
   - On client disconnect/cancellation, dequeue immediately and release the count.
7. **Upstream forwarding**:
   - Transparent OpenAI-compatible path passthrough (any OpenAI-compatible backend, not bound to a model or vendor), supporting `upstreamModel` rewriting, custom `headers` / `hostHeader` / `sni` / TLS options;
   - Read SSE chunk by chunk with flush, measuring time to first token;
   - Retry the next candidate automatically on retryable errors/status codes before the first byte is written; failed instances enter cooldown and have their adaptive limit lowered.
8. **Response and observability**:
   - Count completion/success/failure/TTFT/tokens;
   - Write logs (full timestamp + client IP);
   - Record Prometheus metrics, OTLP spans (optional), audit (management operations).

## 3. Load-Score Scheduling

```text
Score_i = ( W_kv   * KV_i
          + W_wait * min(waiting_i / (fullScale.waiting * machines_i), 1)
          + W_run  * min(running_i / (fullScale.running * machines_i), 1)
          + W_npu  * NPU_i
          + W_hbm  * HBM_i
          + W_temp * clamp((temp_i - tempWarn) / (npuTempThreshold - tempWarn), 0, 1)
          + W_inf  * min(inflightTokens_i / (inflightTokenCapacity * machines_i), 1)
          + W_q    * clamp((poolActive_i + poolQueued_i) / (poolLimit_i + poolQueued_i), 0, 1)
          + W_pref * (1 - prefixCacheHitRate_i)   /* only when engine hit-rate metrics exist */
          ) / weight_i
```

- A lower score is preferred; weights and saturation values can be configured/hot-reloaded via `scheduler`; the embedded dashboard previews the formula in real time.
- When an instance's metric is missing, the pool average is used, avoiding "no data = 0 score" attracting all traffic; when KV is missing for all instances, the gateway's in-flight token estimate is used; when the prefix cache hit rate is missing, that term is 0 (no penalty).
- Long context (`longContextThreshold`) forces routing to the instance with the lowest effective KV Cache.
- vLLM `waiting` exceeding `thresholds.waiting × machines_i` is judged overloaded (hard isolation), and also suspends dynamic pool admission.
- **Queue-depth awareness**: each routing decision reads the dynamic connection pool's `(active, queued, limit)`; the fuller the pool or the longer the queue, the higher the pressure term, so new requests prefer idle instances instead of queueing behind saturated ones.
- **Prefix cache affinity** (`scheduler.prefixCache.enabled`, disabled by default): computes a SHA-256 of the prompt prefix (system/instructions/tools + the first `prefixChars` characters of message content) and maps it to the most recently selected healthy instance; on a hit, that instance's load score is reduced by `prefixCache.weight` (soft preference). Overloaded/cooling instances are never pinned, and hard session affinity still takes precedence; prefixes shorter than `minChars` do not generate a mapping.

## 4. Dynamic Connection Pool

State machine (one per upstream instance, in-process):

```text
active < limit & no VIP queued ──► admit immediately (take active)
active >= limit or priority restriction ──► enqueue in FIFO (subject to maxQueue / queueTimeoutMs / machine scaling)
queue release / 200ms periodic re-evaluation ──► admit in order VIP > normal > low-priority IP
client disconnect / timeout ──► dequeue immediately, release reserved count
```

- `healthCap`: shrinks linearly under real-time metric pressure; metric overload/cooldown → `overloadConcurrency × machines`.
- `adaptiveLimit`: lowered on failure by `decreaseFactor`; recovers by `recoveryIntervalMs/recoveryStep`.
- **Per-machine dimension**: when `perMachine=true`, the concurrency/queue limits, `initialConcurrency`, `recoveryStep`, `maxQueue`, and model `maxQueue` are all multiplied by the machine count; machine count resolution order: `upstreams[].machineCount` → unique host count from `monitor.npuTarget` → 1.
- **Queue priority**: VIP may occupy up to the reserved slots while normal requests are queued; normal capacity is guaranteed; low-priority IPs are admitted only when no normal/VIP requests are queued and `active < eff`; each priority queue is separately bounded by `maxQueue`.
- **Model-level queue cap**: `models[].maxQueue` overrides the wait count for that model in the current queue; `0` means the model does not queue.

## 5. Metrics Collection

- **Direct engine connection (optional)**: periodically requests `{baseUrl}/metrics` to parse running/waiting/KV metrics (compatible with colon/underscore separators and old/new names).
- **Prometheus queries**: 6 customizable PromQL templates (`npuUtil/npuHbm/npuTemp/vllmRunning/vllmWaiting/vllmKvCache`), supporting `{target}` / `{chips}` / `{model}` placeholders, multi-target/IP-range expansion, Basic/Bearer auth, custom Host header, hosts mapping, TLS skip verification, and SNI.
- Built-in generic accelerator example templates: accelerator metrics use neutral example names `accelerator_*`, replace them according to your actual monitoring system (any Prometheus exporter); engine metrics are compatible with common vLLM naming and may be left blank when not used.
- Multi-target aggregation: NPU utilization averaged, HBM/temperature take the maximum; vLLM running/waiting summed, KV uses an average/max strategy.
- Machine count auto-resolution: unique hosts (ignoring ports) after expanding `npuTarget`, or an explicit `machineCount` value.

## 6. Observability and Audit

- **`/metrics`**: Prometheus text format, covering request volume/duration/TTFT, instance health/load score/connection pool, rate limiting and queue failure counts, etc.
- **OTLP Trace**: parses inbound W3C `traceparent`, generates a server span, propagates a new `traceparent` upstream, and exports asynchronously in batches via OTLP/HTTP JSON; export failures do not affect the request path.
- **Audit log**: JSONL persistence + in-memory ring, recording login/password change/config update/API key/cluster sync; supports API queries and dashboard page viewing.
- **Runtime reports**: background continuous sampling of statistics points, supporting manual/historical-range/automatic peak-period report generation and export to CSV/JSON/standalone HTML.

## 7. Config Hot Reload

`PUT /api/config` → normalize and validate → pre-bind newly added listening ports → atomic disk write + `.bak` → hot apply; if any step fails, the current running configuration and ports remain unchanged. Administrators cannot modify superuser-only policies (`vip`, `lowPriorityIps`, `ipBlock`, `rateLimit`); the `auth` password block is hidden from the API and server-side values are automatically preserved on save.

## 8. Control-Plane Cluster (HA, experimental)

- Shared secret `AIRU_CLUSTER_SECRET`; after startup, periodically pull snapshots from peers; local changes (config/API keys/password change) are pushed immediately.
- Snapshot contents: full normalized config, API key store (including hashes), `auth-state` (hashes); requests are signed with HMAC-SHA256 + timestamps to prevent replay, merged last-write-wins.
- In cluster mode, login sessions are HMAC stateless signed tokens containing an account fingerprint; after a password change the fingerprint changes and invalidates all old tokens; logout broadcasts a jti revocation.
- Inference traffic is active-active; each replica independently maintains its own dynamic pool and rate-limit counters (see the boundary notes in docs/HA.md).
