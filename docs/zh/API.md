# HTTP API

[English](../API.md) | 简体中文

## 推理接口（OpenAI 兼容）

| 方法 & 路径 | 说明 |
|---|---|
| `POST /v1/chat/completions`、`/v1/completions`、`/v1/embeddings`、`/v1/responses` 及其他 `/v1/*` | 按请求体 `model`（支持模型别名；启用 `modelDiscovery.autoRoute` 时可路由到探知但未声明的模型）路由到候选上游；透传请求与 SSE（`/v1/embeddings`、`/v1/responses` 等 OpenAI 兼容端点同样原样透传）；返回 `X-Gateway-Upstream-Id`、`X-Gateway-Model`、`X-Gateway-Trace-Id`、`X-Gateway-Attempt`、`X-Gateway-Cache`、`X-Gateway-Hedge`（对冲获胜时为 `true`）等排障响应头 |
| `POST /v1/messages`、`/v1/messages/count_tokens` | Anthropic Messages API 兼容（供 Claude SDK / Claude Code 使用）：把 Anthropic 请求（system、文本/图片/tool_use/tool_result 内容块、tools/tool_choice、stop_sequences、流式）转换为所选模型路由的上游 OpenAI `/v1/chat/completions`，并把 JSON/SSE 响应与错误转换回 Anthropic 格式；`count_tokens` 本地估算输入 Token（不调用上游）；支持 `x-api-key` 或 `Authorization: Bearer`，并沿用相同的选路、调度、`tokenSchedule`、限流、日志与计费规则 |
| `GET /v1/models` | 返回已启用模型及别名列表；按当前监听端口、调用身份所属组织（组织专属模型仅对同组织可见）及 API Key 模型权限过滤（忙时隐藏仅闲时可用模型）；启用 `modelDiscovery` 且 `exposeUnconfigured=true` 时合并上游 `/v1/models` 探知到的模型（`owned_by: "airu-discovered"`），不额外访问上游 |
| `GET /v1/models/{id}` | 返回单个模型信息（`id` 可为模型名/别名/发现模型，别名附带 `root` 字段指向规范模型名）；不存在、未在当前端口开放或不属于调用者组织返回 404；属于被忙时隐藏的仅闲时模型时同样返回 404 |
| `GET /healthz` | 健康检查（JSON，异常时 503） |
| `GET /metrics` | Prometheus 指标（路径/鉴权可由 `observability` 配置） |
| `OPTIONS` 预检 | 启用 `cors` 后按配置返回 204 与 CORS 响应头（无需 API Key） |

当 `apiKeys.requireForInference=true` 时，`/v1/*` 需要携带网关签发的 API Key。网关 API Key 默认不会转发到上游（`apiKeys.forwardClientKey=false`）；如需透传可显式开启：

```http
Authorization: Bearer airu_xxxxxxxx
```

或

```http
x-api-key: airu_xxxxxxxx
```

缺失返回 401 `missing_api_key`，无效/撤销/过期返回 401 `invalid_api_key`。

- 合法的网关 Key 在 `requireForInference=false` 时仍会被识别并应用模型白名单、配额覆盖、预算和用量统计；未知凭据则原样透传给上游。
- 网关 Key 默认不转发上游（`forwardClientKey=false`）。
- 模型别名：请求体 `model` 可以是 `models[].aliases` 中的别名，网关解析到规范模型并改写发往上游的 `model`（有 `upstreamModel` 时用该值，否则用规范模型名）。
- 响应缓存（`cache.enabled=true` 时对非流式 JSON 推理生效）：响应头 `X-Gateway-Cache: HIT|MISS|SEMANTIC`，相同非流式请求 singleflight 合并等待者额外带 `X-Gateway-Cache-Coalesced: true`；客户端发送 `Cache-Control: no-cache` 或 `no-store` 可绕过缓存；缓存按网关 Key / 凭据哈希 / IP 隔离租户。

### 错误响应

OpenAI 风格：`{"error":{"message":"...","type":"...","param":null,"code":"..."}}`。

常见错误码：`model_not_found` 404、`model_disabled` 404、`model_not_allowed` 403（API Key 模型白名单或推理 JWT 模型声明无交集）、`model_offpeak_only` 403（忙时调用仅闲时模型，闲时允许）、`model_port_mismatch` 404、`port_not_configured` 404、`missing_model` 400、`request_too_large` 413、`pool_queue_full` 503、`pool_queue_timeout` 504、`rate_limit_*` / `*_quota_exceeded` / `budget_exceeded` / `daily_budget_exceeded` / `monthly_budget_exceeded` / `team_budget_exceeded` / `org_budget_exceeded` / `model_concurrency_exceeded` / `org_rpm_exceeded` / `org_tpm_exceeded` / `org_concurrency_exceeded` / `org_daily_request_quota_exceeded` / `org_daily_token_quota_exceeded` / `org_monthly_request_quota_exceeded` / `org_monthly_token_quota_exceeded` 429、`upstream_rate_limited` 429、`model_timeout` 504（模型 `requestTimeoutMs`）、`guardrail_*` / `hook_*` 400/403/451/503、`prompt_tokens_exceeded` / `max_output_tokens_exceeded` 400、`upstream_error` / `upstream_unreachable` / `upstream_timeout` 502/504。

## 鉴权与会话

| 方法 & 路径 | 鉴权 | 说明 |
|---|---|---|
| `POST /api/auth/login` | 无 | `{username,password,mfaCode?}` → `{token,username,role,roleLabel,org?,permissions?,expiresAt,ttlMs,via,mfaEnrollmentRequired?}`（本地账号、MFA TOTP/恢复码、LDAP 统一入口）；需要 MFA 时返回 401 `{code:"mfa_required",mfaRequired:true}`；命中 `mfaPolicy` 且未绑定 MFA 时 `mfaEnrollmentRequired:true`（绑定前只能访问 `/api/auth/*` 与只读 `/api/config`、`/api/overview`、`/api/logs`，其余 403 `code:"mfa_enrollment_required"`）；连续失败触发限流时返回 `429` + `Retry-After`；同时设置 HttpOnly `airu_session` Cookie |
| `GET /api/auth/oidc/login?redirect=/...` | 无 | 发起 OIDC 授权码 + PKCE 登录（302 到 IdP，需配置 `oidc.enabled`） |
| `GET /api/auth/oidc/callback` | 无 | OIDC 回调：换取并校验 id_token → 设置会话 Cookie → 302 跳转回 redirect |
| `POST /api/auth/logout` | 会话 | 注销当前会话（集群模式广播撤销），清除会话 Cookie |
| `GET /api/auth/session` | 可选 | 当前身份/角色/权限/组织/`oidcEnabled`/`ldapEnabled` |
| `POST /api/auth/change-password` | 账号密码会话 | `{oldPassword,newPassword}`；校验旧密码与四要素强度；成功后旧会话失效并返回新 token |
| `GET /api/auth/mfa/status` | 会话 | 当前账号 MFA 是否启用/待确认 |
| `POST /api/auth/mfa/setup` | 账号密码会话 | 生成待确认 TOTP 密钥，返回 `{secret,otpauthUrl,issuer,digits,period}` |
| `POST /api/auth/mfa/enable` | 账号密码会话 | `{code}` 校验后启用 MFA，一次性返回 `recoveryCodes`（8 个） |
| `POST /api/auth/mfa/disable` | 账号密码会话 | `{password,code}` 关闭 MFA；命中 `mfaPolicy` 的角色被策略禁止时返回 403 |
| `GET /api/auth/sessions` | 会话 | 列出当前用户会话 `{sessions:[{id,jti,current,createdAt,expiresAt,ip,userAgent,mfaEnrollRequired}], total}` |
| `DELETE /api/auth/sessions/{id}` 或 `POST /api/auth/sessions/{id}/revoke` | 会话 | 撤销指定会话（仅本人会话；撤销当前会话同时清除 Cookie） |
| `POST /api/auth/sessions/revoke-others` | 会话 | 撤销除当前会话外的所有会话（集群模式广播 JTI） |
| `GET/POST /api/users`、`PUT/DELETE /api/users/{username}` | `users:manage`（超级用户） | 本地多用户 CRUD（角色 viewer/admin/org_admin/superuser、组织、细粒度权限、禁用、重置密码） |
| `GET/POST /api/users/invites`, `DELETE /api/users/invites/{id}` | `users:manage` | 列出、创建或撤销一次性用户邀请（`{role, org?, permissions?, ttlHours?}`，默认 72 小时，范围 1-720 小时）；POST 仅返回一次明文 token（`auth-state.json` 只保存其 SHA-256 哈希） |
| `GET /api/auth/invite?token=`, `POST /api/auth/accept-invite` | 公开 | 查看邀请并接受邀请（`{token, username, password}`），按邀请中的角色/组织/权限创建本地账号；token 仅可使用一次 |
| `POST /api/users/{username}/mfa/reset` | `users:manage` | 管理员重置目标用户 MFA |

默认角色：`viewer`（未登录只读）、`admin`、`superuser`。会话默认 24h。`AIRU_ADMIN_TOKEN` 或 `--admin-token` 作为超级用户 Bearer Token 兼容。

## 配置与运行状态

| 方法 & 路径 | 鉴权 | 说明 |
|---|---|---|
| `GET /api/overview` | 公开 | 看板运行快照（模型/实例/指标/连接池/限流/报表/集群/JWT JWKS/模型发现/leader 选主/分布式共享状态等） |
| `GET /api/config` | 公开（按角色脱敏） | 配置 + presets + meta；访客/只读视图会清空所有凭据字段（`auth` 密码与本地用户密码、数据源 token/password、上游 apiKey/headers/query/OAuth/AWS SigV4、OIDC/LDAP/JWT 密钥、billing webhook、Redis 密码、语义缓存/审核密钥、hooks/tracing/audit ship headers）；`superuserOnly` 字段（vip/lowPriorityIps/ipBlock/rateLimit/mfaPolicy）对非超级用户隐藏 |
| `PUT /api/config` | 管理员 | `{config}` 校验 → 落盘 → 热生效；保留服务端 auth 块；admin 不能修改超级用户策略字段（403）；响应返回 `{ok, config, revision, message:"配置已保存并热生效"}` |
| `POST /api/datasources/test` | 管理员 | 测试数据源连通性 |
| `POST /api/upstreams/test` | 管理员 | 测试上游连通性（404/405 也视为可达） |
| `POST /api/models/discover` | `config:write` | 立即刷新模型自动探知（需 `modelDiscovery.enabled=true`），返回各上游发现结果快照 `{ok, discovery}`；审计 `model_discovery_refresh` |
| `GET/PUT /api/tenant/config` | `tenant:manage`（`org_admin` 默认） | 租户配置：GET 返回本组织模型/上游（apiKey/headers/query/OAuth/AWS SigV4 凭据已脱敏为空）/团队/组织信息；PUT 提交局部配置（通常直接回传 GET 视图），仅允许修改本组织资源并强制写入 `org`，拒绝冲突的全局/他组织 ID/模型名/别名；脱敏为空的上游 apiKey/headers/query/OAuth clientSecret+extraParams/AWS SigV4 凭据保留服务端原值；可更新本组织 `rateLimit` 与预算（`organization.dailyBudgetUsd` / `organization.monthlyBudgetUsd` 或顶层同名字段，须为非负数字）；审计 `tenant_config_update` |
| `GET /api/logs?limit=&level=&type=&model=&q=&sinceId=` | 公开 | 查询环形日志 |
| `GET /api/logs/stream` | 公开（`?token=`） | SSE 实时日志流 |
| `GET /api/reports/*` | 公开/管理员写操作 | 高峰报表状态、开始/停止、历史补生成、导出（CSV/JSON/HTML）、删除 |
| `GET /api/billing/export?format=csv\|json` | `billing:read` | 导出 API Key 用量/花费账单（CSV 或 JSON，含团队汇总）；租户管理员仅本组织 |
| `GET /api/billing/invoice?month=YYYY-MM&format=json\|csv\|html` | `billing:read` | 月度发票（开放草稿或已结算快照，含分项成本/税额/总计） |
| `GET /api/billing/invoices` | `billing:read` | 已结算发票列表 + 有账本数据的月份 |
| `POST /api/billing/invoices/close` | `billing:read` | `{month?, push?}` 结算并归档发票（幂等）；按配置自动推送 Webhook |
| `POST /api/billing/reconcile` / `GET /api/billing/reconcile` | `billing:read` | 提交外部账单进行逐 Key/模型差异对账；查询历史对账报告 |
| `POST /api/billing/sync` | `billing:read` | `{month?}` 将发票/用量推送到 `billing.webhook`（HMAC 签名） |
| `GET /api/billing/usage?granularity=hour\|day\|month&from=&to=&org=&team=&model=&keyId=&format=json\|csv` | `billing:read` | 按小时/日/月分桶的用量明细（小时明细保留 90 天；`from`/`to` 支持 Unix ms、RFC3339、`YYYY-MM-DD`、`YYYY-MM`；租户管理员自动限定本组织） |
| `POST /api/cache/invalidate` 或 `DELETE /api/cache?model=&keyId=&org=` | `cache:manage` | 按模型/Key/组织组合过滤（均可选，全空=全部；body 支持 `{model,keyId|key,org}`）失效响应缓存与语义索引，返回 `{ok,model,keyId,org,removed,semanticRemoved}`；绑定组织的身份强制只能失效本组织缓存 |
| `GET /debug/pprof/*` | 管理员/超级用户 | 仅 `observability.pprofEnabled=true` 时开启（goroutine/heap/allocs/block/mutex/threadcreate/CPU profile） |

## API Key 管理（管理员/超级用户）

| 方法 & 路径 | 说明 |
|---|---|
| `GET /api/keys` | 返回 `{keys:[APIKeyRecord], stats:{active,revoked,expired,total}, requireForInference, forwardClientKey, expiryWarningDays:7, timeSchedule:{enabled,mode,timezone,windows,busy,state,now,evaluatedAt}}`；记录字段：`id,name,prefix,last4,note,createdAt,createdBy,expiresAt,revokedAt,lastUsedAt,lastRotatedAt,models,offPeakModels,rateLimit,upstreamCredentialIds,requests,tokens,promptTokens,completionTokens,costUsd,errors,expiringSoon,active`；不返回哈希、明文密钥和上游凭据值 |
| `POST /api/keys/settings` | 热更新 `{requireForInference?, forwardClientKey?}`，返回最新开关状态 |
| `POST /api/keys` | 请求 `{name, note?, team?, expiresAt?, models?, offPeakModels?, rateLimit?, upstreamCredentials?}`（`expiresAt` 为毫秒时间戳）；`models` 为全时段模型，`offPeakModels` 为仅闲时模型（两者都空=全部模型；任一非空时有效范围为并集；重叠会被拒绝）；`rateLimit` 可含 `rpm,tpm,concurrency,dailyRequests,dailyTokens,monthlyRequests,monthlyTokens,budgetUsd,dailyBudgetUsd,monthlyBudgetUsd`（省略继承全局，0=不限）；`upstreamCredentials` 形如 `{"llm-01":"tenant-secret"}`（按上游 ID 映射租户专属上游密钥）；返回 `{key:"airu_...", record}`，明文只返回一次 |
| `PUT /api/keys/{id}` | 更新 `{name, note?, team?, expiresAt?, models?, offPeakModels?}`（替换可编辑元数据与两个模型列表；`expiresAt:0` 清除过期时间；重叠返回 400）；保留哈希、使用统计、`rateLimit`、`org` 与 `upstreamCredentials`；返回 `{ok, record, message}` 并审计 `api_key_update` |
| `POST /api/keys/{id}/rotate` | 轮换密钥：旧密钥立即失效，保留名称/模型白名单/配额覆盖/上游凭据映射/使用统计，返回新的 `{key, record}`（明文仅返回一次） |
| `POST /api/keys/{id}/revoke` 或 `DELETE /api/keys/{id}` | 撤销 Key（立即失效，记录保留用于审计） |

- 存储位置：`<dataDir>/api-keys.json`（0600）；哈希为 SHA-256，`lastUsedAt` 和用量统计按 2 秒防抖原子落盘（停止时强制刷新）。`upstreamCredentials` 因需转发给上游，启用静态加密时密文落盘、否则以 0600 明文保存；API/UI 仅返回 `upstreamCredentialIds`。`POST /api/keys` 另支持 `org`（组织），租户管理员（绑定 `org`）的列表/创建/轮换/撤销自动限定本组织。
- Key 归属：`team` 字段用于团队分组与团队预算；`rateLimit.budgetUsd` / `dailyBudgetUsd` / `monthlyBudgetUsd` 分别控制累计、每日、每月花费预算（超限 429 `budget_exceeded` / `daily_budget_exceeded` / `monthly_budget_exceeded` / `team_budget_exceeded`）；按模型单价估算，缓存命中不计费；`GET /api/billing/export?format=csv|json` 导出每 Key/团队/汇总账单。

## 审计日志（管理员/超级用户，`audit:read`）

| 方法 & 路径 | 说明 |
|---|---|
| `GET /api/audit?limit=200&action=&actor=&since=&until=&org=` | 返回最新在前的审计条目 `{entries:[{id,time,actor,role,org?,ip,action,target,detail,ok,prevHash,hash}], total}`；每条含 SHA-256 哈希链字段；租户管理员（绑定组织）强制只返回本组织条目，`org` 查询参数对其无效；全局管理员可用 `org=` 过滤 |
| `GET /api/audit/verify` | 校验 `audit.jsonl.1` + `audit.jsonl` 哈希链，返回 `{ok, verified, message}`；检测到篡改/断链返回 `ok:false` |

审计动作：`login`（含 MFA/LDAP/OIDC）、`logout`、`change_password`、`mfa_setup`、`mfa_enable`、`mfa_disable`、`session_revoke`、`session_revoke_others`、`user_create`、`user_update`、`user_delete`、`user_mfa_reset`、`config_update`、`tenant_config_update`、`model_discovery_refresh`、`api_key_create`、`api_key_revoke`、`api_key_rotate`、`cache_invalidate`、`invoice_close`、`billing_reconcile`、`billing_sync`、`datasource_test`、`upstream_test`、`report_start`、`report_stop`、`report_history`、`report_delete`、`cluster_sync`。

持久化：`<dataDir>/audit.jsonl`（JSON Lines，按 `observability.audit.maxFileMb` 轮转到 `.1`）。集群模式下各副本审计仍为本地文件，不合并。

## 集群内部接口（仅 cluster 启用时）

所有请求需 HMAC 请求头：`X-Airu-Node`、`X-Airu-Timestamp`、`X-Airu-Signature`（HMAC-SHA256(secret, timestamp + "\n" + method + "\n" + path + "\n" + sha256(body))），时间戳偏差 >5 分钟拒绝。

| 方法 & 路径 | 说明 |
|---|---|
| `GET /internal/cluster/snapshot` | 返回当前控制面快照 `{nodeId,updatedAt,config,apiKeys,authState}` |
| `POST /internal/cluster/apply` | 接收 peer 快照（last-write-wins，按 updatedAt） |
| `POST /internal/cluster/revoke` | 广播撤销已登出的签名会话 jti |

## API 兼容性与弃用策略

Airu 将 HTTP API 视为版本化契约：[openapi.yaml](../openapi.yaml)（OpenAPI 3.1）是机器可读的唯一事实来源，本文档（[English](../API.md) / [简体中文](API.md)）是面向人的使用指南。

- **配置模式版本化**：`config.json` 带有模式 `version`（当前为 `1`）；详见 [CONFIG_MIGRATION.md](CONFIG_MIGRATION.md) 与 [config.schema.json](../config.schema.json)。向后兼容的增量字段不会递增模式版本：新字段始终带有安全默认值，规范化逻辑补齐缺失字段，未知字段被忽略。破坏性配置变更（删除或重命名字段、改变类型或含义）需要递增模式版本、在 `CONFIG_MIGRATION.md` 中提供迁移路径，并在可行时给出至少一个次版本的弃用警告。
- **增量变更不递增 API 版本**：新增可选请求字段、响应字段、端点、错误码或指标均视为向后兼容。客户端必须忽略未知 JSON 字段、在字段缺失时使用文档默认值，并依据 `code`/HTTP 状态码而非人类可读的 `error` 文本进行判断。
- **管理 API 弃用窗口**：`/api/*` 与 `/internal/cluster/*` 下被弃用的端点自弃用公告起至少继续可用一个次版本且不少于 90 天（以较长者为准）。被弃用端点会在 `docs/openapi.yaml` 与中英文 API 文档中标记 `deprecated: true`；在可行时响应还会携带 `Deprecation` 与 `Sunset` HTTP 头。安全类紧急修复可缩短该窗口，但会在 [CHANGELOG.md](../../CHANGELOG.md) 中公告。
- **实验性端点**：在 `docs/openapi.yaml` 中标记 `x-airu-status: experimental` 的端点（当前为 `/internal/cluster/*` 控制面路由）不受弃用窗口约束，可能在任何次版本中变更或移除。如需依赖请固定版本。
- **以 OpenAPI 为契约**：任何路由、方法、参数、请求/响应字段或鉴权要求的变更都必须在同一次变更中更新 `docs/openapi.yaml`。CI 使用 `openapi-spec-validator` 校验该文档，`internal/app/openapi_docs_test.go` 断言所有预期路由均已记录。
- **错误响应结构与机器码**：管理 API（`/api/*`、`/internal/cluster/*`）返回 `{"ok":false,"error":"人类可读说明","code":"机器码"}`，可能附带 `errors`（校验明细）、`mfaRequired` 或 `retryAfter` 等字段。统一 API 错误辅助函数始终附加 `code`（如 `validation_error`、`forbidden`、`unauthorized`、`not_found`、`conflict`、`method_not_allowed`、`rate_limited`、`not_enabled`、`timeout`、`bad_gateway`、`service_unavailable`）；少量历史内联错误响应可能省略该字段，客户端应同时基于 HTTP 状态码判断。推理端点（`/v1/*`）使用 OpenAI 结构 `{"error":{"message":"...","type":"...","param":null,"code":"..."}}`。`ok`/`error` 结构、机器可读 `code` 与 HTTP 状态码为稳定契约；`error` 文本仅供参考，可能被改写或本地化。
- **破坏性变更**：HTTP API 的任何有意破坏性变更都会在 [CHANGELOG.md](../../CHANGELOG.md) 中对应版本下公告并附迁移说明；必要时递增配置模式版本并在 [CONFIG_MIGRATION.md](CONFIG_MIGRATION.md) 中新增迁移条目。破坏性变更绝不静默发布。
