# HTTP API

[English](API.md) | [简体中文](zh/API.md)

## Inference Endpoints (OpenAI-compatible)

| Method & Path | Description |
|---|---|
| `POST /v1/chat/completions`, `/v1/completions`, `/v1/embeddings`, `/v1/responses` and other `/v1/*` | Routes to candidate upstreams based on the request body `model` (supports model aliases; when `modelDiscovery.autoRoute` is enabled, can route to discovered but undeclared models); passes through requests and SSE as-is (`/v1/embeddings`, `/v1/responses` and other OpenAI-compatible endpoints are likewise passed through unchanged); returns troubleshooting response headers such as `X-Gateway-Upstream-Id`, `X-Gateway-Model`, `X-Gateway-Trace-Id`, `X-Gateway-Attempt`, `X-Gateway-Cache`, `X-Gateway-Hedge` (`true` when a hedge wins) |
| `POST /v1/messages`, `/v1/messages/count_tokens` | Anthropic Messages API compatibility for Claude SDK / Claude Code: translates Anthropic requests (system blocks, text/image/tool_use/tool_result blocks, tools/tool_choice, stop_sequences, streaming) to the selected model route’s OpenAI `/v1/chat/completions` upstream and translates JSON/SSE responses and errors back to Anthropic format; `count_tokens` returns a local input-token estimate without calling an upstream; accepts `x-api-key` or `Authorization: Bearer` and applies the same routing, scheduling, `tokenSchedule`, rate limits, logging and billing rules |
| `GET /v1/models` | Returns the list of enabled models and aliases; filtered by the current listening port and the organization of the calling identity (org-specific models are visible only to the same org), and by API key model access (off-peak-only models are hidden while the time schedule reports busy); when `modelDiscovery` is enabled and `exposeUnconfigured=true`, merges models discovered from upstream `/v1/models` (`owned_by: "airu-discovered"`) without making extra upstream calls |
| `GET /v1/models/{id}` | Returns information for a single model (`id` may be a model name/alias/discovered model; aliases carry a `root` field pointing to the canonical model name); returns 404 if it does not exist, is not exposed on the current port, does not belong to the caller's organization, or is an off-peak-only model hidden for the API key while busy |
| `GET /healthz` | Health check (JSON, 503 when unhealthy) |
| `GET /metrics` | Prometheus metrics (path/auth configurable via `observability`) |
| `OPTIONS` preflight | When `cors` is enabled, returns 204 and CORS response headers per config (no API Key required) |

When `apiKeys.requireForInference=true`, `/v1/*` requires an API Key issued by the gateway. Gateway API Keys are not forwarded to upstream by default (`apiKeys.forwardClientKey=false`); enable explicitly to pass them through:

```http
Authorization: Bearer airu_xxxxxxxx
```

or

```http
x-api-key: airu_xxxxxxxx
```

Missing returns 401 `missing_api_key`; invalid/revoked/expired returns 401 `invalid_api_key`.

- A valid gateway Key is still recognized when `requireForInference=false` and applies model allowlists, off-peak-only model restrictions (`offPeakModels` while the time schedule is busy), quota overrides, budgets, and usage statistics; unknown credentials are passed through to upstream unchanged.
- Gateway Keys are not forwarded to upstream by default (`forwardClientKey=false`).
- Model aliases: the request body `model` may be an alias in `models[].aliases`; the gateway resolves it to the canonical model and rewrites the `model` sent to upstream (uses `upstreamModel` when present, otherwise the canonical model name).
- Response cache (takes effect for non-streaming JSON inference when `cache.enabled=true`): response header `X-Gateway-Cache: HIT|MISS|SEMANTIC`; waiters of identical non-streaming requests coalesced via singleflight additionally get `X-Gateway-Cache-Coalesced: true`; clients sending `Cache-Control: no-cache` or `no-store` bypass the cache; cache tenant isolation is by gateway Key / credential hash / IP.

### Error Responses

OpenAI style: `{"error":{"message":"...","type":"...","param":null,"code":"..."}}`.

Common error codes: `model_not_found` 404, `model_disabled` 404, `model_not_allowed` 403 (API Key model allowlist or inference JWT model claims have no intersection), `model_offpeak_only` 403 (API key's off-peak-only model called while the time schedule is busy; allowed during off-peak), `model_port_mismatch` 404, `port_not_configured` 404, `missing_model` 400, `request_too_large` 413, `pool_queue_full` 503, `pool_queue_timeout` 504, `rate_limit_*` / `*_quota_exceeded` / `budget_exceeded` / `daily_budget_exceeded` / `monthly_budget_exceeded` / `team_budget_exceeded` / `org_budget_exceeded` / `model_concurrency_exceeded` / `org_rpm_exceeded` / `org_tpm_exceeded` / `org_concurrency_exceeded` / `org_daily_request_quota_exceeded` / `org_daily_token_quota_exceeded` / `org_monthly_request_quota_exceeded` / `org_monthly_token_quota_exceeded` 429, `upstream_rate_limited` 429, `model_timeout` 504 (model `requestTimeoutMs`), `guardrail_*` / `hook_*` 400/403/451/503, `prompt_tokens_exceeded` / `max_output_tokens_exceeded` 400, `upstream_error` / `upstream_unreachable` / `upstream_timeout` 502/504.

## Authentication and Sessions

| Method & Path | Auth | Description |
|---|---|---|
| `POST /api/auth/login` | None | `{username,password,mfaCode?}` → `{token,username,role,roleLabel,org?,permissions?,expiresAt,ttlMs,via,mfaEnrollmentRequired?}` (local account, MFA TOTP/recovery codes, unified LDAP entry point); when MFA is required, returns 401 `{code:"mfa_required",mfaRequired:true}`; when `mfaPolicy` applies and MFA is not bound, `mfaEnrollmentRequired:true` (before binding, only `/api/auth/*` and read-only `/api/config`, `/api/overview`, `/api/logs` are accessible; all others return 403 `code:"mfa_enrollment_required"`); consecutive failures triggering rate limiting return `429` + `Retry-After`; also sets the HttpOnly `airu_session` cookie |
| `GET /api/auth/oidc/login?redirect=/...` | None | Initiates OIDC authorization code + PKCE login (302 to IdP, requires `oidc.enabled` to be configured) |
| `GET /api/auth/oidc/callback` | None | OIDC callback: exchanges and validates id_token → sets session cookie → 302 redirect back to redirect |
| `POST /api/auth/logout` | Session | Logs out the current session (broadcast revocation in cluster mode), clears the session cookie |
| `GET /api/auth/session` | Optional | Current identity/role/permissions/organization/`oidcEnabled`/`ldapEnabled` |
| `POST /api/auth/change-password` | Password session | `{oldPassword,newPassword}`; validates the old password and four-factor strength; on success old sessions are invalidated and a new token is returned |
| `GET /api/auth/mfa/status` | Session | Whether the current account's MFA is enabled/pending confirmation |
| `POST /api/auth/mfa/setup` | Password session | Generates a pending-confirmation TOTP secret, returns `{secret,otpauthUrl,issuer,digits,period}` |
| `POST /api/auth/mfa/enable` | Password session | Validates `{code}` then enables MFA, returning `recoveryCodes` (8) once |
| `POST /api/auth/mfa/disable` | Password session | `{password,code}` disables MFA; returns 403 when the role matching `mfaPolicy` is forbidden by policy |
| `GET /api/auth/sessions` | Session | Lists the current user's sessions `{sessions:[{id,jti,current,createdAt,expiresAt,ip,userAgent,mfaEnrollRequired}], total}` |
| `DELETE /api/auth/sessions/{id}` or `POST /api/auth/sessions/{id}/revoke` | Session | Revokes the specified session (own sessions only; revoking the current session also clears the cookie) |
| `POST /api/auth/sessions/revoke-others` | Session | Revokes all sessions except the current one (broadcasts JTI in cluster mode) |
| `GET/POST /api/users`, `PUT/DELETE /api/users/{username}` | `users:manage` (superuser) | Local multi-user CRUD (roles viewer/admin/org_admin/superuser, organization, fine-grained permissions, disable, password reset) |
| `GET/POST /api/users/invites`, `DELETE /api/users/invites/{id}` | `users:manage` | List, create or revoke one-time user invitations (`{role, org?, permissions?, ttlHours?}`, default 72h, 1-720h); POST returns the plaintext token once (only its SHA-256 hash is stored in `auth-state.json`) |
| `GET /api/auth/invite?token=`, `POST /api/auth/accept-invite` | Public | Inspect an invitation and accept it (`{token, username, password}`) to create the local account with the invited role/org/permissions; the token is single-use |
| `POST /api/users/{username}/mfa/reset` | `users:manage` | Administrator resets the target user's MFA |

Default roles: `viewer` (read-only when not logged in), `admin`, `superuser`. Sessions default to 24h. `AIRU_ADMIN_TOKEN` or `--admin-token` is supported as a superuser Bearer Token.

## Configuration and Runtime State

| Method & Path | Auth | Description |
|---|---|---|
| `GET /api/overview` | Public | Dashboard runtime snapshot (models/instances/metrics/connection pools/rate limiting/reports/cluster/JWT JWKS/model discovery/leader election/distributed shared state, etc.) |
| `GET /api/config` | Public (redacted by role) | Config + presets + meta; guest/read-only views clear all credential fields (`auth` passwords and local user passwords, datasource tokens/passwords, upstream apiKey/headers/query/OAuth/AWS SigV4, OIDC/LDAP/JWT secrets, billing webhook, Redis password, semantic cache/moderation secrets, hooks/tracing/audit ship headers); `superuserOnly` fields (vip/lowPriorityIps/ipBlock/rateLimit/mfaPolicy) are hidden from non-superusers |
| `PUT /api/config` | Admin | `{config}` validated → written to disk → hot-applied; preserves the server-side auth block; admin cannot modify superuser policy fields (403); response returns `{ok, config, revision, message:"Configuration saved and hot-applied"}` |
| `POST /api/datasources/test` | Admin | Tests datasource connectivity |
| `POST /api/upstreams/test` | Admin | Tests upstream connectivity (404/405 is also treated as reachable) |
| `POST /api/models/discover` | `config:write` | Immediately refreshes automatic model discovery (requires `modelDiscovery.enabled=true`), returns a snapshot of each upstream's discovery results `{ok, discovery}`; audits `model_discovery_refresh` |
| `GET/PUT /api/tenant/config` | `tenant:manage` (`org_admin` by default) | Tenant config: GET returns this organization's models/upstreams (apiKey/headers/query/OAuth/AWS SigV4 credentials redacted to empty)/teams/organization info; PUT submits partial config (usually echoing the GET view directly), only allows modifying this organization's resources and forces writing `org`, rejects conflicting global/other-org IDs/model names/aliases; upstream apiKey/headers/query/OAuth clientSecret+extraParams/AWS SigV4 credentials that are redacted to empty keep their server-side original values; can update this organization's `rateLimit` and budgets (`organization.dailyBudgetUsd` / `organization.monthlyBudgetUsd` or top-level fields, non-negative numbers); audits `tenant_config_update` |
| `GET /api/logs?limit=&level=&type=&model=&q=&sinceId=` | Public | Queries the ring log |
| `GET /api/logs/stream` | Public (`?token=`) | SSE real-time log stream |
| `GET /api/reports/*` | Public / admin for write operations | Peak report status, start/stop, historical backfill, export (CSV/JSON/HTML), delete |
| `GET /api/billing/export?format=csv\|json` | `billing:read` | Exports API Key usage/cost billing (CSV or JSON, including team summaries); tenant admins see only their own organization |
| `GET /api/billing/invoice?month=YYYY-MM&format=json\|csv\|html` | `billing:read` | Monthly invoice (open draft or settled snapshot, including itemized costs/tax/total) |
| `GET /api/billing/invoices` | `billing:read` | List of settled invoices + months with ledger data |
| `POST /api/billing/invoices/close` | `billing:read` | `{month?, push?}` settles and archives an invoice (idempotent); automatically pushes Webhook per config |
| `POST /api/billing/reconcile` / `GET /api/billing/reconcile` | `billing:read` | Submits an external bill for per-Key/model discrepancy reconciliation; queries historical reconciliation reports |
| `POST /api/billing/sync` | `billing:read` | `{month?}` pushes invoices/usage to `billing.webhook` (HMAC signed) |
| `GET /api/billing/usage?granularity=hour\|day\|month&from=&to=&org=&team=&model=&keyId=&format=json\|csv` | `billing:read` | Usage details bucketed by hour/day/month (hourly details retained 90 days; `from`/`to` support Unix ms, RFC3339, `YYYY-MM-DD`, `YYYY-MM`; tenant admins are automatically scoped to their own organization) |
| `POST /api/cache/invalidate` or `DELETE /api/cache?model=&keyId=&org=` | `cache:manage` | Invalidates response cache and semantic index filtered by any combination of model/Key/organization (all optional, all empty = all; body supports `{model,keyId|key,org}`), returns `{ok,model,keyId,org,removed,semanticRemoved}`; identities bound to an organization are forced to only invalidate that organization's cache |
| `GET /debug/pprof/*` | Admin/superuser | Enabled only when `observability.pprofEnabled=true` (goroutine/heap/allocs/block/mutex/threadcreate/CPU profile) |

## API Key Management (Admin/Superuser)

| Method & Path | Description |
|---|---|
| `GET /api/keys` | Returns `{keys:[APIKeyRecord], stats:{active,revoked,expired,total}, requireForInference, forwardClientKey, expiryWarningDays:7, timeSchedule:{enabled,mode,timezone,windows,busy,state,now,evaluatedAt}}`; record fields: `id,name,prefix,last4,note,createdAt,createdBy,expiresAt,revokedAt,lastUsedAt,lastRotatedAt,models,offPeakModels,rateLimit,upstreamCredentialIds,requests,tokens,promptTokens,completionTokens,costUsd,errors,expiringSoon,active`; does not return hashes, plaintext keys, or upstream credential values |
| `POST /api/keys/settings` | Hot-updates `{requireForInference?, forwardClientKey?}`, returns the latest switch states |
| `POST /api/keys` | Request `{name, note?, team?, expiresAt?, models?, offPeakModels?, rateLimit?, upstreamCredentials?}` (`expiresAt` is a millisecond timestamp); `models` are all-day allowed models and `offPeakModels` are allowed only during off-peak hours (both empty = all models; if either is set the effective list is the union; overlap is rejected); `rateLimit` may contain `rpm,tpm,concurrency,dailyRequests,dailyTokens,monthlyRequests,monthlyTokens,budgetUsd,dailyBudgetUsd,monthlyBudgetUsd` (omitted inherits global, 0 = unlimited); `upstreamCredentials` looks like `{"llm-01":"tenant-secret"}` (maps tenant-specific upstream keys by upstream ID); returns `{key:"airu_...", record}`, plaintext is returned only once |
| `PUT /api/keys/{id}` | Updates `{name, note?, team?, expiresAt?, models?, offPeakModels?}` (replaces editable metadata and both model lists; `expiresAt:0` clears expiry; overlap rejected with 400); preserves hash, usage stats, `rateLimit`, `org` and `upstreamCredentials`; returns `{ok, record, message}` and audits `api_key_update` |
| `POST /api/keys/{id}/rotate` | Rotates the key: the old key is invalidated immediately; preserves name/model allowlist/quota overrides/upstream credential mapping/usage stats; returns the new `{key, record}` (plaintext returned only once) |
| `POST /api/keys/{id}/revoke` or `DELETE /api/keys/{id}` | Revokes the Key (immediately invalidated, record retained for audit) |

- Storage location: `<dataDir>/api-keys.json` (0600); hashes are SHA-256, and `lastUsedAt` and usage stats are atomically flushed to disk with 2-second debouncing (forced flush on shutdown). Because `upstreamCredentials` must be forwarded to upstream, they are stored encrypted on disk when static encryption is enabled, otherwise stored in plaintext with 0600; API/UI only return `upstreamCredentialIds`. `POST /api/keys` also supports `org` (organization); tenant admins (bound to `org`) are automatically limited to their own organization for list/create/rotate/revoke.
- Key ownership: the `team` field is used for team grouping and team budgets; `rateLimit.budgetUsd` / `dailyBudgetUsd` / `monthlyBudgetUsd` control cumulative, daily, and monthly spend budgets respectively (over limit returns 429 `budget_exceeded` / `daily_budget_exceeded` / `monthly_budget_exceeded` / `team_budget_exceeded`); estimated by per-model unit price, cache hits are not billed; `GET /api/billing/export?format=csv|json` exports per-Key/team/summary billing.

## Audit Log (Admin/Superuser, `audit:read`)

| Method & Path | Description |
|---|---|
| `GET /api/audit?limit=200&action=&actor=&since=&until=&org=` | Returns newest-first audit entries `{entries:[{id,time,actor,role,org?,ip,action,target,detail,ok,prevHash,hash}], total}`; each entry includes SHA-256 hash chain fields; tenant admins (bound to an organization) are forced to only return their own organization's entries, and the `org` query parameter has no effect for them; global admins can filter with `org=` |
| `GET /api/audit/verify` | Verifies the `audit.jsonl.1` + `audit.jsonl` hash chain, returns `{ok, verified, message}`; returns `ok:false` when tampering or a broken chain is detected |

Audit actions: `login` (including MFA/LDAP/OIDC), `logout`, `change_password`, `mfa_setup`, `mfa_enable`, `mfa_disable`, `session_revoke`, `session_revoke_others`, `user_create`, `user_update`, `user_delete`, `user_mfa_reset`, `config_update`, `tenant_config_update`, `model_discovery_refresh`, `api_key_create`, `api_key_update`, `api_key_revoke`, `api_key_rotate`, `cache_invalidate`, `invoice_close`, `billing_reconcile`, `billing_sync`, `datasource_test`, `upstream_test`, `report_start`, `report_stop`, `report_history`, `report_delete`, `cluster_sync`.

Persistence: `<dataDir>/audit.jsonl` (JSON Lines, rotated to `.1` per `observability.audit.maxFileMb`). In cluster mode, each replica's audit remains a local file and is not merged.

## Cluster Internal Endpoints (only when cluster is enabled)

All requests require HMAC headers: `X-Airu-Node`, `X-Airu-Timestamp`, `X-Airu-Signature` (HMAC-SHA256(secret, timestamp + "\n" + method + "\n" + path + "\n" + sha256(body))); timestamp skew >5 minutes is rejected.

| Method & Path | Description |
|---|---|
| `GET /internal/cluster/snapshot` | Returns the current control-plane snapshot `{nodeId,updatedAt,config,apiKeys,authState}` |
| `POST /internal/cluster/apply` | Receives a peer snapshot (last-write-wins, by updatedAt) |
| `POST /internal/cluster/revoke` | Broadcasts revocation of logged-out signed session jti |

## API Compatibility & Deprecation Policy

Airu treats the HTTP API as a versioned contract: [openapi.yaml](openapi.yaml) (OpenAPI 3.1) is the machine-readable source of truth, and this document ([English](API.md) / [简体中文](zh/API.md)) is the human-readable guide.

- **Config schema versioning**: `config.json` carries a schema `version` (currently `1`); see [CONFIG_MIGRATION.md](CONFIG_MIGRATION.md) and [config.schema.json](config.schema.json). Additive, backward-compatible fields do not bump the schema version: new fields always have safe defaults, normalization fills missing fields, and unknown fields are ignored. Breaking config changes (removed or renamed field, changed type or meaning) require a new schema version, a migration path in `CONFIG_MIGRATION.md`, and a deprecation warning for at least one minor release where feasible.
- **Additive changes do not bump the API version**: adding optional request fields, new response fields, new endpoints, new error codes or new metrics is backward compatible. Clients must ignore unknown JSON fields, rely on documented defaults when fields are absent, and branch on `code` / HTTP status rather than on human-readable `error` text.
- **Admin API deprecation window**: endpoints under `/api/*` and `/internal/cluster/*` that are deprecated stay functional for at least one minor release and no fewer than 90 days after the deprecation notice, whichever is longer. Deprecated endpoints are marked `deprecated: true` in `docs/openapi.yaml` and in both API guides; where feasible, responses also carry `Deprecation` and `Sunset` HTTP headers. Security-critical fixes may shorten this window, but are announced in [CHANGELOG.md](../CHANGELOG.md).
- **Experimental endpoints**: endpoints marked `x-airu-status: experimental` in `docs/openapi.yaml` (currently the `/internal/cluster/*` control-plane routes) are exempt from the deprecation window and may change or be removed in any minor release. Pin a release if you depend on them.
- **OpenAPI as contract**: any change to routes, methods, parameters, request/response fields or authentication requirements must update `docs/openapi.yaml` in the same change. CI validates the document with `openapi-spec-validator`, and `internal/app/openapi_docs_test.go` asserts that every expected route is documented.
- **Response error shape & machine-readable codes**: administration APIs (`/api/*`, `/internal/cluster/*`) return `{"ok":false,"error":"human readable message","code":"machine_code"}`; optional fields such as `errors` (validation details), `mfaRequired` or `retryAfter` may be present. The shared API error helper always attaches `code` (e.g. `validation_error`, `forbidden`, `unauthorized`, `not_found`, `conflict`, `method_not_allowed`, `rate_limited`, `not_enabled`, `timeout`, `bad_gateway`, `service_unavailable`); some legacy inline error responses may omit it, so clients should also branch on HTTP status. Inference endpoints (`/v1/*`) use the OpenAI shape `{"error":{"message":"...","type":"...","param":null,"code":"..."}}`. The `ok`/`error` structure, machine `code` values and HTTP statuses are stable; `error` message text is informative and may be reworded or localized.
- **Breaking changes**: intentional breaking changes to the HTTP API are announced in [CHANGELOG.md](../CHANGELOG.md) under the release where they take effect, with migration guidance. Where applicable, a new config schema version and an entry in [CONFIG_MIGRATION.md](CONFIG_MIGRATION.md) are added. Breaking changes are never released silently.
