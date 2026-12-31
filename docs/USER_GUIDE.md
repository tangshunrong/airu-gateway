# User Guide

[English](USER_GUIDE.md) | [简体中文](zh/USER_GUIDE.md)

This guide is for everyone who operates Airu through the embedded console: platform operators, gateway administrators, organization/tenant administrators and support engineers. It covers the concepts you need, every console page, common workflows and troubleshooting. For installation, see the [Quick Start](QUICKSTART.md) and [Deployment Guide](DEPLOYMENT.md); for every configuration field, see the [Configuration Reference](CONFIGURATION.md).

![Dashboard](screenshots/dashboard.png)

## 1. Core concepts

| Concept | What it means in Airu |
|---|---|
| **Upstream** | A reachable OpenAI-compatible inference endpoint, for example a vLLM instance at `http://10.0.1.11:8000`. Upstreams are added on the **Upstreams** page. |
| **Model route** | The client-facing model name. A route maps the request body `model` field to one or more candidate upstreams and optional rewrite rules, policies and prices. |
| **Data source** | A Prometheus endpoint plus PromQL templates used to collect accelerator and vLLM fallback metrics. Optional; the gateway works without metrics. |
| **Listener port** | An additional port that exposes only selected models. Without dedicated listeners the main port (`--port`, default `8080`) serves all models and the console. |
| **Dynamic pool** | Per-upstream adaptive concurrency slots and FIFO queueing scaled by machine count. It protects inference engines from overload while smoothing bursts. |
| **API key** | A gateway-issued `airu_...` credential used by clients calling `/v1/*`, with optional model allowlists, quotas, budgets, expiry and per-key upstream credentials. |
| **Organization / team** | Billing and access boundaries. Keys and JWT identities can belong to an organization; teams group keys under an organization with daily/monthly budgets. |
| **Tenant** | An organization administrator's self-service scope. `org_admin` users manage only their own organization's models, upstreams, teams, budgets and rate limits. |

Request path in one line: **Client → listener port → policy checks (IP, API key/JWT, rate limits, org isolation) → model route → scheduler + dynamic pool → upstream**, with metrics, audit and usage recording around it.

## 2. Signing in, language and accounts

Open `http://<gateway-host>:8080/`. The console displays a read-only visitor view until you sign in.

- **First sign-in**: use the admin or superuser credentials you provided through environment variables/flags, or the one-time random passwords printed at startup and stored in `<dataDir>/INITIAL_CREDENTIALS.txt`. Delete that file after storing the passwords safely.
- **Language**: English is the default. Use the `中` / `EN` button in the top bar, or append `?lang=zh` / `?lang=en` to the URL. The preference is saved in the browser.
- **Theme**: use the moon/sun button in the top bar to switch light and dark appearance.
- **Change password**: top bar → **Change password**. New passwords need 8–128 characters with uppercase, lowercase, digit and special character, and no whitespace. Other sessions for the account are revoked.
- **Sessions**: top bar → **Sessions** lists active sessions (current and other devices) with creation/expiry time, IP and user agent. Revoke one session or sign out all other sessions.
- **MFA**: top bar → **MFA** to enable TOTP (Google Authenticator, Microsoft Authenticator, etc.), view one-time recovery codes, or disable MFA with password + code. Administrators can reset another user's MFA from **Users**.
- **Sign out**: top bar → **Sign out** returns to the visitor view.

### Roles and permissions

| Role | Typical use | Capabilities |
|---|---|---|
| **Viewer** / anonymous visitor | Read-only monitoring | Dashboard, logs, reports, models/upstreams overview, redacted configuration. No changes. |
| **Admin** | Day-to-day gateway operator | Routing, upstreams, data sources, API keys, scheduling, observability, security headers, integrations and other general settings. |
| **`org_admin`** | Tenant administrator | Bound to one organization; manages its API keys, usage/billing and **Tenant Config** (org models, upstreams, teams, budgets, rate limits). Cannot change global settings. |
| **Superuser** | Platform owner / break-glass | Everything, including rate limits & quotas, IP blocklists, low-priority IPs, VIP priority and MFA policy. |

Fine-grained permissions can be granted per user or invitation: `config:read`, `config:write`, `keys:manage`, `audit:read`, `billing:read`, `reports:manage`, `users:manage`, `super:manage`, `cache:manage`, `tenant:manage`.

> **Security note:** anonymous visitors can browse the read-only console. Keep the console on a private network or protect it with OIDC/LDAP/header SSO or a reverse proxy. See [SECURITY.md](../SECURITY.md).

## 3. Console map and first-time setup

The sidebar groups pages by task:

| Group | Pages | Purpose |
|---|---|---|
| **Observe** | Dashboard, Live Logs, Peak Reports | Runtime health, request traces, peak-load reports |
| **Tools** | Playground | Call chat/embeddings/responses endpoints from the browser |
| **Route** | Models, Upstreams, Data Sources | Define where requests go and how traffic is balanced |
| **Access & Billing** | API Keys, Users, Organizations & Teams, Usage & Billing, Tenant Config (tenant admins) | Credentials, accounts, tenants and cost control |
| **Security** | Audit Log | Admin action history and hash-chain verification |
| **System** | Settings | Categorized configuration with live validation |

### Five-minute setup checklist

1. **Upstreams → New upstream**: enter an ID, name and base URL (without `/v1`), set weight and machine count, optionally attach accelerator monitoring, click **Test connection**, save.
2. **Models → New model**: enter the client-facing model name, select one or more upstreams, optionally configure aliases, upstream model name, prices and limits, save.
3. **Playground**: choose the model, send a message; confirm the response and inspect latency/errors.
4. **API Keys**: create a key, copy it once, then enable **Enforce API key**.
5. **Settings**: review the seven categories; use **Preview changes** before saving. Every save is validated, applied hot and audited.

## 4. Upstreams

The **Upstreams** page lists every inference endpoint with its base URL, models using it, monitoring state and live status.

Key fields in the upstream editor:

| Field | Notes |
|---|---|
| **ID / Name** | Stable identifier used by model routes and the API; name is for display. |
| **Base URL** | Real service address including scheme, host, port and optional path prefix. Do not append `/v1`. |
| **Weight** | Divisor in the load score; higher weight means the upstream receives more traffic. |
| **Machine count** | Physical machines behind the upstream for per-machine dynamic pool scaling. Empty/0 auto-detects unique hosts from accelerator targets (or 1). |
| **API Key / headers / query / OAuth / mTLS / custom CA** | Upstream authentication. Secrets are redacted in read-only views and preserved when left unchanged. |
| **monitor.vllmMode** | `off` (default), `direct` (`GET {URL}/metrics`), `prom`, or `auto` (direct first, Prometheus fallback). |
| **Accelerator association** | Prometheus data source, NPU instance target and chip IDs used by query templates. |
| **Limits and timeouts** | Per-upstream RPM/TPM/concurrency caps and request/idle timeouts; leave empty to use global settings. |
| **Organization / region / SLO** | Optional tenant ownership, region tier for failover and latency SLO target. |

Use **Test connection** before saving to check URL reachability and credentials. Deleting an upstream removes it from model routes; routes with no remaining candidates cannot serve requests.

## 5. Models and routing

A model route is the contract between clients and upstreams. The **Models** page shows each model's aliases, prices, queue limit, listener ports, candidate upstreams and live requests/TTFT.

![Models](screenshots/models.png)

Common fields:

- **Name**: value clients send in `"model"`.
- **Aliases**: alternative client-facing names. Aliases must be unique across all models and aliases; requests using an alias are billed/recorded under the canonical route.
- **Candidate upstreams**: one or more upstreams. Selection uses live metrics, weights, affinity, session stickiness and policy rules.
- **Upstream model**: model name sent upstream when it differs from the route name. **Per-upstream model override** wins when upstreams expose different names.
- **Fallback models**: ordered model routes to try when every candidate fails before the first response byte. Cycles are rejected.
- **Listener ports**: expose the model only on chosen ports (configured under Settings → Routing & Scheduling → Model listener ports). All unselected ports keep their own visibility rules.
- **Concurrency / timeout / idle timeout / queue limit**: per-model policy overrides (`maxConcurrency`, `requestTimeoutMs`, `idleTimeoutMs`, `maxQueue`). Zero means no queueing for `maxQueue`; empty inherits the global value.
- **Pricing**: input/output (and optional cached/audio/image) prices per 1M tokens or per image; drives cost stats, budgets and invoices.
- **Advanced**: organization ownership, regions, canary percentage with sticky key, cost-based routing, cache TTL, per-route parameter defaults/overrides/removals, route rules by header/API key/team.

**Model discovery**: when `modelDiscovery.enabled` is on, Airu periodically queries each upstream's `/v1/models`. Discovered models appear in `GET /v1/models` if `exposeUnconfigured` is enabled, and can be auto-routed when `autoRoute` is enabled. Click **Discover models now** for an immediate refresh; the result is audited.

The shared-upstream pattern is usually simplest: select the same upstream on several model routes (for example, different `--served-model-name` values on one vLLM server, or different paths). Use one upstream per model only when they are truly separate endpoints.

## 6. Data sources and metrics

Metrics are optional. Without them Airu still balances using local in-flight tokens; with them scheduling reacts to engine and hardware pressure.

- **Data source fields**: name, Prometheus URL, Basic/Bearer authentication, custom headers, optional custom Host header, hostname→IP mapping, TLS CA/skip verification, timeout and query templates.
- **Query templates**: accelerator utilization, HBM, temperature and optional vLLM fallback metrics (`{target}` is replaced by the upstream target; `{chips}` expands to a chip-label filter). Empty template = skip that metric.
- **Test connection** validates credentials and connectivity and reports latency.
- **vLLM direct metrics**: set `monitor.vllmMode` to `direct` or `auto` on the upstream to read `{URL}/metrics` directly; `prom` uses the configured Prometheus templates.
- **Prefix-cache metric**: optional `vllmPrefixCache` template feeds the prefix-cache penalty in the load score; the direct vLLM parser also reads standard prefix-cache counters.

If no metrics arrive, the dashboard shows **No monitoring · local estimate** and routing falls back to local in-flight tokens.

## 7. Playground

**Playground** sends real requests through the gateway from your browser; responses are real model output and are billed/recorded like any other call.

![Playground](screenshots/playground.png)

- **Chat**: model selector, optional API key (kept in page memory only), system prompt, temperature, max tokens, streaming toggle, conversation history saved locally in the browser (`localStorage`, never on the server).
- **Tool calling & multimodal**: paste an OpenAI `tools` JSON array and/or one image URL per line. Image URLs are attached to the next user message as `image_url` content parts. Tool calls returned by the model are rendered in the transcript.
- **Embeddings**: call `/v1/embeddings` with a text input, inspect dimensions, vector preview and raw JSON.
- **Responses**: call `/v1/responses` and inspect output text or raw JSON.
- **History**: name and save conversations locally, reload or delete them; clearing history only affects this browser.
- **Model listener ports**: when `listeners` are configured, Playground resolves the selected model's listener port automatically and sends browser requests through the console's same-origin port forward (`/api/playground/port/<port>/v1/...`). Listener model restrictions, API keys/JWT, rate limits, billing and metrics still apply; the resolved model port is shown under the model selector.

## 8. API keys, quotas and budgets

![Usage & billing](screenshots/billing.png)

The **API Keys** page issues and manages gateway credentials:

1. **Create API Key** → set name, optional note, expiry, model allowlist, daily/monthly budgets, custom quota overrides and optional per-key upstream credential mapping.
2. Copy the plaintext key shown once. Only a SHA-256 hash is persisted in `api-keys.json`.
3. **Edit** updates the key's name, note, team, expiry and model access lists without changing the secret, usage stats, quotas or upstream credential mapping.
4. Use **Rotate** to issue a new secret for the same key entry (old secret becomes invalid) or **Revoke** to disable it immediately.
5. Toggle **Enforce API key** to require a valid gateway key on `/v1/*`. Keys are not forwarded upstream unless **Forward gateway key to upstream** is enabled.
6. Keys expiring within seven days are highlighted in a banner; use rotation or a new key before expiry.

Per-key controls: model access lists (see below), lifetime/daily/monthly budgets (429 `budget_exceeded`, `daily_budget_exceeded`, `monthly_budget_exceeded`), RPM/TPM/concurrency overrides, organization and team assignment, usage/cost statistics and last-used time. Enabled budget limits work with distributed Redis counters when multiple replicas share state.

### All-day vs off-peak-only models

Each API key has two model lists:

- **All-day models** (`models`): callable at any time.
- **Off-peak-only models** (`offPeakModels`): callable only while the gateway considers the current time **off-peak**. While **busy**, requests return 403 `model_offpeak_only`, and these models are hidden from `/v1/models` and `/v1/models/{id}` for that key.

Rules:

- Both lists empty = all models available at all times (the default for existing and new keys).
- Once either list is set, only the union of both lists is allowed; any other model returns 403 `model_not_allowed`.
- Setting only off-peak-only models means the key has no all-day models: during busy hours it can call nothing, during off-peak it can call the listed models.
- A model cannot appear in both lists; overlapping lists are rejected.
- Existing keys that only have the legacy allowlist continue to work as all-day models.
- The busy/off-peak state shown on the API Keys page is evaluated on the server (not the browser clock). Use **Configure schedule** on that page to jump to the schedule editor.

### Busy/off-peak schedule (Time schedule)

Configure it in **Settings → Traffic & Limits → Time schedule (busy / off-peak)**:

- **Enable time schedule**: when off, every time is treated as off-peak, so off-peak-only models are not restricted.
- **Definition mode**: choose whether the window list defines **busy** periods (everything else is off-peak) or **off-peak** periods (everything else is busy).
- **Time zone**: `Local` (server timezone), `UTC`, a fixed offset such as `+08:00` / `UTC+8`, or an IANA name such as `Asia/Shanghai` when the host has timezone data.
- **Windows**: add one or more weekly recurring windows, choose weekdays (`Mon`–`Sun`) and start/end times. A window whose end is earlier than its start crosses midnight and also covers the next day until the end time (for example Fri 22:00–06:00 covers Sat 00:00–06:00). Start and end cannot be equal. At least one window is required when enabled.
- Save with **Save & apply hot**; the header pill shows the current server-evaluated state (busy/off-peak/disabled). The same status is returned as `timeSchedule` by `GET /api/overview` and `GET /api/keys`.

### Per-model token time access (`tokenSchedule`)

In addition to the per-key model lists above, each model route can restrict which **gateway API keys (tokens)** may call it, and which may call it only during off-peak hours. Edit **Models → Edit → Advanced → all-day tokens / off-peak-only tokens**:

- **All-day tokens** (`tokenSchedule.allDayTokens`): tokens allowed to call this model at any time.
- **Off-peak-only tokens** (`tokenSchedule.offPeakTokens`): tokens allowed to call this model only while the global time schedule reports **off-peak**; busy requests return 403 `model_offpeak_only`.
- Entries match a gateway-issued API Key by **Key ID** or **Key name** (not the secret; never store plaintext API keys here).
- If both lists are empty, the model is unrestricted (default). If either list is non-empty, only listed tokens may call the model: unlisted tokens and anonymous requests receive 403 `model_not_allowed`; `/v1/models` and `/v1/models/{id}` apply the same visibility filter.
- A token cannot appear in both lists (max 1000 entries per list, 128 characters each). Per-key `models`/`offPeakModels` rules still apply as well — both sides must allow the request. The same `tokenSchedule` applies to OpenAI-compatible endpoints and `/v1/messages`.
- Changes are saved with the model and applied hot.

### Anthropic Messages API (Claude SDK / Claude Code)

Airu can expose Anthropic-compatible **`POST /v1/messages`** while keeping vLLM/OpenAI-compatible upstreams unchanged. The gateway translates Anthropic requests to OpenAI `/v1/chat/completions` and translates JSON or streaming SSE responses back (including `tool_use` / `tool_result`, `system` blocks, images, `stop_sequences`, and tool streaming via `input_json_delta`). `POST /v1/messages/count_tokens` returns a local estimated `input_tokens` without calling an upstream; Anthropic SDK model listing works via `GET /v1/models` with an `anthropic-version` header.

- Authentication accepts either `x-api-key: <gateway key>` or `Authorization: Bearer <gateway key>`. Routing, listener ports, model aliases, scheduling, retries/fallback, dynamic pool, `tokenSchedule`, rate limits, caching, logging and billing all apply exactly as for `/v1/chat/completions`.
- Point Claude Code / Anthropic clients at the gateway URL (use a model listener port if the main port is admin-only) and use a configured model route name or alias as the model:
  ```bash
  export ANTHROPIC_BASE_URL=http://127.0.0.1:8080
  export ANTHROPIC_AUTH_TOKEN=airu_your_gateway_key
  ```
- Manual request example:
  ```bash
  curl http://127.0.0.1:8080/v1/messages \
    -H "x-api-key: airu_your_gateway_key" \
    -H "anthropic-version: 2023-06-01" \
    -H "content-type: application/json" \
    -d '{"model":"deepseek-v3","max_tokens":256,"messages":[{"role":"user","content":"hello"}]}'
  ```
- Errors are returned in Anthropic format (`{"type":"error","error":{"type":"...","message":"..."}}`). Streaming responses use standard Anthropic events (`message_start`, `content_block_start`, `content_block_delta`, `content_block_stop`, `message_delta`, `message_stop`). For streaming requests Airu adds OpenAI `stream_options.include_usage=true` so upstream token usage can populate `usage`; if an upstream rejects that field, remove it with the model’s `removeParams` list.

## 9. Users, invitations and identity

The **Users** page (requires `users:manage`) manages local accounts:

- **New user**: username, role (`viewer`, `admin`, `org_admin`, `superuser`), optional organization, extra fine-grained permissions and initial password.
- **Edit**: change role, organization, permissions, enable/disable or reset password.
- **Invite user**: choose role, organization (required for `org_admin`), optional extra permissions and expiry (1–720 hours, default 72). Copy the one-time link (`https://<gateway>/?invite=<token>`); the recipient opens it, chooses a username and password, and is signed in automatically. Invitations are stored only as SHA-256 hashes and can be revoked under **Pending invitations** before acceptance.
- **Reset MFA**: clears a user's TOTP enrollment so they can enroll again.

Identity providers are configured in **Settings → Security & Identity** (admin or superuser):

- **OpenID Connect (browser login)**: authorization code + PKCE, issuer, client credentials, scopes, group/org claims and role mapping.
- **LDAP / Active Directory**: service bind, user search, group/org mapping and StartTLS/LDAPS.
- **Inference JWT auth**: protect `/v1/*` with JWTs validated via JWKS or HMAC, with model/team/org claim mapping.
- **Reverse-proxy header SSO**: trust identity headers only from configured CIDR ranges.
- **Local multi-user & MFA policy**: MFA is mandatory for configured roles; users must enroll before using the console.

See [Configuration Reference](CONFIGURATION.md) for every claim and group setting.

## 10. Organizations, teams and tenant self-service

- **Organizations & Teams** (admin): manage organizations (daily/monthly budgets and the full organization rate-limit set), and teams (organization ownership, daily/monthly budgets).
- **Tenant Config** (organization-bound `org_admin` accounts): self-service page for one organization. It provides structured tables and dialogs for the organization's models, upstreams and teams, plus organization budgets and rate limits. Only resources forced to the organization are editable; conflicting names/IDs are rejected; credential fields are redacted on read and preserved when saved blank.
- **Isolation rules**: `/v1/models`, routing and discovered models respect organization membership; keys inherit their team's organization when applicable; organization budgets and limits aggregate across keys/JWT identities in the organization.

## 11. Settings: scheduling, traffic and policies

![Settings](screenshots/settings.png)

Settings are split into seven tabs sharing one form:

| Tab | What you configure |
|---|---|
| **Routing & Scheduling** | Model listener ports, session affinity, scheduler weights/full-scale values, prefix-cache routing, overload thresholds, long-context threshold, retries, collector intervals |
| **Traffic & Limits** | Proxy connection/body/timeout limits, time schedule (busy/off-peak windows), dynamic pool, rate limits and quotas, IP blocking, low-priority IPs, VIP priority, peak report recorder |
| **Observability** | Metrics/pprof, OTLP tracing, audit log and external audit shipping |
| **Security & Identity** | OIDC, LDAP, JWT auth, header SSO, encryption at rest, security headers, CORS |
| **Integrations & Billing** | Policy hooks, guardrails/moderation, billing webhook |
| **Storage & Cluster** | Response cache and semantic cache (including Redis and embedding providers), multi-replica cluster sync and leader election, distributed Redis/Sentinel/Cluster/TLS |
| **Organizations & Teams** | Link to the dedicated Organizations & Teams page |

Workflow:

- **Live validation** checks numeric ranges, structured key-value headers, embedding provider rows and JSON fields as you edit; an error names the field and blocks saving.
- **Preview changes** expands a readable diff against the saved configuration, masking secrets.
- **Save & apply hot** validates server-side, atomically persists the config and applies it without restarting or interrupting streams. A toast and top-bar pill show the new config revision.
- **Import config / Export config** move the full JSON configuration; **Discard unsaved changes** resets the form to the saved revision.

Key behaviors to know:

- **Dynamic pool**: in per-machine mode (default), concurrency and queue numbers are per machine and multiplied by each upstream's machine count. Requests wait in FIFO queues when the adaptive limit is reached; failures reduce the adaptive limit and it recovers over time. Per-model queue limits override the global value.
- **Session affinity and prefix-cache routing**: keeps multi-turn requests on the same upstream to improve KV/prefix-cache hit rates. Affinity falls back to normal scoring when an upstream is overloaded, cooling down or disabled.
- **Rate limits & quotas**: RPM, TPM, concurrency, daily/monthly request and token limits keyed by configurable headers (falling back to client IP). Rejections return 429 or 400 with `Retry-After` and `X-RateLimit-*` headers.
- **IP blocking** silently disconnects matching clients; **low-priority IPs** queue behind normal traffic; **VIP** bypasses normal limits and can use reserved pool slots.
- **Guardrails and hooks**: PII redaction, prompt-injection checks, custom block regexes, max prompt length and external pre/post HTTP policy hooks. Moderation providers are optional and support fail-open or fail-closed behavior.
- **Cache**: exact-match (and optional semantic) response cache with per-model TTL, singleflight coalescing and filtered invalidation. Dashboard → **Invalidate cache** opens the invalidation dialog; API callers can filter by model, key or organization.

## 12. Observability and daily operations

- **Dashboard**: in-flight requests, streams, tokens, throughput, TTFT, success rate, gateway resources, watchdog, rate-limit rejections, peak recording status and per-upstream load cards with weighted score components.
- **Live Logs**: real-time SSE log stream with level/type/model filters, free-text search, pause/resume and clear view.
- **Peak Reports**: start/stop manual recordings (auto-stop after a configured duration), configure automatic peak windows, generate history reports for any retained range, delete old recordings and export HTML/CSV/JSON or print to PDF.
- **Audit Log**: admin actions with actor, role, IP, target, result and an organization filter. **Verify hash chain** checks the tamper-evident SHA-256 chain; entries also include user invitations, session revocations, tenant updates, model discovery and billing actions.
- **Metrics, tracing and alerts**: `/metrics` for Prometheus, optional OTLP/HTTP traces and audit shipping. See [Observability](OBSERVABILITY.md), the Grafana dashboard under `deploy/grafana/` and alert rules under `deploy/prometheus/`.

## 13. Usage, billing, invoices and reconciliation

**Usage & Billing** has three tabs:

1. **Usage**: select hourly, daily or monthly granularity, optional time range, organization, team, model and API key ID filters. Review requests, prompt/completion/cached tokens, images, cost (USD) and estimated requests per bucket; export the same query as CSV.
2. **Invoices**: choose a billing month, review itemized lines and totals, then **Close & archive** to freeze an immutable snapshot (idempotent). Export an invoice as JSON, CSV or HTML. **Push webhook** sends the invoice to the configured `billing.webhook` endpoint and reports the last push result.
3. **Reconcile & Sync**: submit an external statement as JSON items (key ID/name, model, requests, prompt/completion tokens, cost) for a provider and month; view computed differences against the local ledger and browse report history.

Usage comes from the persistent ledger (`usage-ledger.json`). Hourly details are kept for 90 days; monthly aggregates follow `ledgerMaxMonths`. Per-key and team/organization budgets are enforced at request time.

## 14. Accessibility and data handling

- All interactive controls have accessible names; modals trap focus and restore it on close; a skip link jumps to the main content.
- Run the built-in accessibility audit with `?a11y=1` (for example `http://127.0.0.1:8080/?a11y=1#/settings`), or call `window.AiruA11yAudit()` in the browser console. The audit result is also exposed via `data-a11y-audit` for automation.
- Prompts and responses are not stored by reports or the gateway by default. Playground conversation history stays in browser `localStorage`; API keys entered in Playground stay in page memory. Access logs, audit logs and response caches follow their configured retention and encryption settings.

## 15. CLI and data directory cheat sheet

| Command | Purpose |
|---|---|
| `airu --check-config --config config.json` | Validate a configuration file without starting the server |
| `airu --healthcheck --host 127.0.0.1 --port 8080` | Probe `/healthz`; exit code 0 when healthy |
| `airu --reset-password admin\|superuser --data-dir ./data` | Reset a built-in account password offline (printed once) |
| `airu --backup backup.gz --data-dir ./data` | Create a compressed backup of the data directory |
| `airu --restore backup.gz --data-dir ./data --force` | Restore a backup (overwrites a non-empty target with `--force`) |
| `airu --rekey --config config.json --data-dir ./data` | Re-encrypt sealed secrets with the current master key |
| `airu --daemon` | Run with the built-in process watchdog |

The data directory contains `config.json` (plus `.bak`), `auth-state.json`, `api-keys.json`, `quota-state.json`, `audit.jsonl`, `usage-ledger.json`, `reports/`, `supervisor.json` and `cluster-meta.json`. Back it up before upgrades; see [Deployment Guide](DEPLOYMENT.md) for upgrade and persistence details.

## 16. Troubleshooting and FAQ

| Symptom | What to check |
|---|---|
| Requests return `model_not_found` | Model is disabled, the name/alias is misspelled, the listener port does not expose it, or the caller's organization does not match the model's organization. |
| `model_not_allowed` | API key allowlist or JWT model claims do not include the model. |
| `upstream_unreachable` / `502` | Base URL, DNS, firewall, TLS/CA and upstream credentials. Test from the Upstreams page. |
| High latency or `pool_queue_timeout` / `503 pool_queue_full` | Check running/waiting/KV metrics, dynamic pool limits, queue timeout, model-level `maxConcurrency`/timeouts, and whether an upstream is cooling down. |
| `upstream_rate_limited` | The selected upstream hit its RPM/TPM/concurrency limit; add capacity, raise limits or adjust weights. |
| `request_too_large` | Increase `proxy.maxBodyBytes` or reduce request size. |
| `rate_limit_*_exceeded` / `*_quota_exceeded` | The key, team, organization or global window/daily/monthly quota is exhausted; inspect `X-RateLimit-Scope` and Usage & Billing. |
| Configuration save fails | Read the field error, run `--check-config`, or validate with [JSON Schema](config.schema.json); superuser-only fields reject edits by admins. |
| Login problems | Confirm env/config credentials, check login lockout (429 with `Retry-After`), or reset with `--reset-password`. |
| Console shows old UI after upgrade | Hard-refresh the browser; assets are embedded in the binary. |
| Need to roll back a config | Restore `config.json.bak` or the last backup, then restart. |

Related references: [Configuration Reference](CONFIGURATION.md), [HTTP API](API.md), [HA Cluster](HA.md), [Deployment Guide](DEPLOYMENT.md), [Security Policy](../SECURITY.md), [Observability](OBSERVABILITY.md).
