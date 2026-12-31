# 安全策略

[English](SECURITY.md) | 简体中文

## 报告漏洞

请**不要**为安全漏洞创建公开 Issue。请通过私下渠道向维护者报告，并附上：

- 受影响的版本 / commit
- 复现步骤或概念验证（PoC）
- 影响评估

我们会在确认收到后与您协商修复和披露时间表。

## 部署安全检查清单

- **公网暴露**：首次登录后立即修改初始/引导凭据；在没有 TLS 和网络限制的情况下，切勿将管理看板直接暴露到公网。
- **密钥**：优先通过环境变量或编排系统密钥（`AIRU_ADMIN_PASSWORD`、`AIRU_SUPER_PASSWORD`、`AIRU_CLUSTER_SECRET`、OAuth 客户端密钥）注入，避免把密钥提交到 `config.json`。启用 `encryption` 可对 `config.json` 与 `api-keys.json` 中的密钥做静态加密（本地 AES-256-GCM、Vault KV/Transit 或 AWS KMS）。
- **敏感数据文件**：`auth-state.json`、`api-keys.json`（包含网关 Key 哈希、用量统计及按 Key 配置的上游凭据映射）、`config.json`、`INITIAL_CREDENTIALS.txt`、`audit.jsonl`、`access.jsonl` 均属敏感文件；请限制数据目录权限（0700）并保护备份。
- **引导凭据文件**：妥善保存初始凭据后请删除 `INITIAL_CREDENTIALS.txt`。
- **API Key**：Key 仅在创建时显示一次，服务端只保存 SHA-256 哈希；泄露后请立即撤销或轮换（`POST /api/keys/{id}/rotate`）。向不受信任的客户端开放推理接口时，请设置 `apiKeys.requireForInference: true`。默认情况下网关签发的 Key 不会透传给上游（`apiKeys.forwardClientKey: false`）；仅当上游确实需要客户端凭据时才开启透传。每 Key 的 `upstreamCredentials` 保存在 `api-keys.json`（0600）；启用 `encryption.enabled` 时与配置密钥一样静态加密，否则为明文，请妥善保护该文件。
- **密码与登录**：密码使用 PBKDF2-HMAC-SHA256（600,000 次迭代）哈希存储；首次运行会生成随机凭据并写入 `INITIAL_CREDENTIALS.txt`（0600）。登录失败按 IP+账号（10 分钟内 5 次）和按 IP（10 分钟内 20 次）限流，锁定 5 分钟并返回 HTTP 429。
- **上游 TLS**：`tlsInsecureSkipVerify: true` 仅对该上游禁用证书校验；优先使用 `tlsCaFile`/mTLS。生产环境避免 `observability.tracing.insecure: true`，请配置 `tlsCaFile` 或使用系统信任链。
- **CORS**：默认关闭。启用 `cors` 时请将 `allowOrigins` 限制为受信任的浏览器源；通配符 `*` 不能与 `allowCredentials` 同时使用。
- **响应缓存**：默认关闭；缓存条目按网关 API Key / 客户端凭据哈希 / IP 隔离。对每次调用必须唯一或包含用户私密信息的响应，除非 TTL/Key 策略可接受，否则不要启用缓存。
- **限流 / 预算**：向封闭团队之外开放网关时，请配置 `rateLimit`、按 Key 的 `rateLimit` 覆盖与 `budgetUsd`；默认不限制。
- **指标 / 日志**：如果 `/metrics` 不应公开，请设置 `observability.metricsRequireAuth: true`。使用 `logging.level`/`accessLog`/`accessFile` 将访问日志分离并限制保留时间；日志包含客户端 IP、模型与上游 ID，但绝不包含提示词/响应内容或凭据。
- **静态加密**：启用 `encryption.enabled` 时，主密钥/Token 只能来自环境变量（`AIRU_MASTER_KEY`、`VAULT_ADDR`/`AIRU_VAULT_TOKEN`/`VAULT_TOKEN`、AWS 凭据）或 0600 密钥文件，绝不来自 `config.json`。密钥缺失或错误会导致启动失败；旧的 `config.json.bak` 可能仍含明文密钥，应予以删除。关闭加密或轮换/切换 `keySource` 时：先保留旧 `keySource` 与密钥可用，设 `enabled: false` 并重启——网关会进入仅解密模式（旧密文仍可加载，新保存写入明文）；保存配置并让 API Key 重新保存，待文件完全明文后再配置新密钥源并重新启用。`--backup` 归档本身不会额外加密，恢复加密文件仍需同一密钥源。
- **审计外发**：`observability.audit.ship` 将审计条目（操作者、客户端 IP、动作详情）异步发送到 Webhook 或 Syslog（RFC5424 UDP/TCP）目标；目标地址与 Header Token 属于敏感信息，请使用 TLS/受信任网络保护。外发为尽力而为并统计丢弃，`audit.jsonl` 仍是权威记录。
- **Tracing / 集群**：OTLP Collector 与集群 Peer 流量可能携带请求元数据/配置；请使用受信任网络与 TLS。集群快照包含配置密钥，仅做 HMAC 签名而不加密；集群模式为实验性，除非设置 `distributed.enabled`，否则限流/配额/连接池/报表均为副本本地状态。
- **身份体系（OIDC / LDAP / JWT / MFA）**：OIDC 登录使用授权码 + PKCE、签名 state/nonce 与经 JWKS 校验的 ID Token；请显式设置 `redirectUrl` 并使用 HTTPS Issuer。LDAP 优先使用 `ldaps://`/StartTLS，在不受信任网络上避免 `insecureSkipVerify`。`jwtAuth` 校验 iss/aud/exp/nbf 并启用算法白名单（拒绝 `alg=none`）；优先使用非对称 JWKS 而非 `hmacSecret`，并限制 `allowedGroups`/`allowedModels`。会话 Cookie 为 HttpOnly + SameSite=Lax（HTTPS 下加 Secure）。TOTP 密钥与恢复码哈希保存在 `auth-state.json`（启用加密时 MFA 密钥会封存）。组织绑定用户 / `org_admin` 不能修改全局配置或管理用户。
- **配置 API 脱敏**：`GET /api/config` 可被只读/匿名调用；其 viewer 视图会清空所有凭据字段（auth/本地用户密码、数据源 Token、上游 apiKey/headers/query/OAuth/AWS SigV4、OIDC/LDAP/JWT 密钥、计费 Webhook、Redis 密码、embedding/审核密钥、hooks/tracing/audit ship 请求头），并隐藏 `vip`/`lowPriorityIps`/`ipBlock`/`rateLimit`/`mfaPolicy`。管理员（受信任的配置编辑者）仍会收到真实凭据；如果不希望如此，请限制管理员访问并启用 TLS。
- **租户隔离与租户配置 API**：组织范围（`models[].org`、`upstreams[].org`、Key/团队/用户 `org`）在 `/v1/models`、路由、审计/账单过滤与 `organizations[].rateLimit` 中强制执行；配置校验拒绝跨组织上游/降级引用。`org_admin` / `tenant:manage` 通过 `/api/tenant/config` 只能修改强制归属本组织的资源；上游凭据/请求头在 GET 时脱敏，提交空值时由服务端保留原值。
- **MFA 策略与会话**：`mfaPolicy` 对配置的角色强制 TOTP 绑定；绑定前会话只能访问 `/api/auth/*` 与只读 config/overview/logs，且禁止关闭 MFA（超级用户重置 MFA 会重新触发绑定）。会话元数据（IP/User-Agent/jti）保存在 `auth-state.json`；`/api/auth/sessions` 仅列出自己的会话。无状态签名会话的撤销只有在配置了带共享密钥的 `cluster` 时才会传播到其他副本。`mfaPolicy` 仅覆盖本地/内置账号；OIDC/LDAP 的 MFA 由 IdP 负责。
- **模型发现**：探测会使用每个上游已配置的凭据/TLS 调用其 `/v1/models`；当 `exposeUnconfigured=true` 时，发现的模型名会通过 `/v1/models` 公开，且 `autoRoute` 可将未声明模型路由到已发现的上游。如果不希望公开上游模型清单，请关闭这些开关；组织隔离与 API Key 白名单仍然生效。
- **Hedging（同请求对冲）**：当主上游较慢时，会向额外健康上游发送重复的非流式请求；这会放大上游负载，且失败的对冲请求可能产生双份输入 Token 计费（网关仅按获胜响应计费）。仅在容量充足且 `delayMs`/`maxParallel` 有界时启用；当响应缓存、后置钩子或输出审核启用时会跳过对冲。
- **分布式 Redis 状态与共享元数据**：启用加密时 `distributed.redisPassword`/`cache.redisPassword` 会静态封存。Redis 还会保存共享用量账本、审计条目（全局哈希链）、API Key 统计、会话元数据（身份/组织/IP/UA/jti）、报表数据与集群控制面快照——请将 Redis 视为敏感数据：启用 `redisTls`（配合 CA/ServerName）、AUTH 与网络隔离；`redisTlsSkipVerify` 仅用于测试/受信任网络。支持 Sentinel 发现与 Cluster MOVED/ASK 重定向。需要 Redis 故障时保持 fail-closed 的限流请设置 `failOpen: false`。共享写入为尽力而为，Redis 失败时回退到本地文件。
- **缓存加密与失效**：`cache.encrypt=true` 需要 `encryption.enabled=true`，会对 cache.json 与 Redis 条目加密（内存仍为明文）。缓存失效支持 model/keyId/org 过滤；组织绑定身份只能失效本组织。
- **计费数据与 Webhook**：`usage-ledger.json`、`invoices/` 与 `billing-reconciliations.json` 包含每 Key 用量/成本数据；请保护数据目录。启用加密时 `billing.webhook.secret`/请求头会被静态封存；接收端请校验 `X-Airu-Signature: sha256=<HMAC>`。
- **OpenAPI / 文档**：切勿在示例配置、Issue 或截图中放入真实 API Key 或凭据。

## 支持的版本

安全修复将提供给 `main` 分支上的最新次版本。
