# 配置参考

[English](../CONFIGURATION.md) | 简体中文

Airu 使用单个 JSON 配置文件（默认 `<dataDir>/config.json`）。除 `cluster` 等需重启的少数项外，所有字段均可通过 `PUT /api/config` 或内嵌看板热更新（原子落盘 + `.bak` 备份 + 校验失败回滚）。

- 完整示例：[configs/airu.example.json](../../configs/airu.example.json)、[configs/minimal.json](../../configs/minimal.json)
- JSON Schema（draft 2020-12）：[docs/config.schema.json](../config.schema.json)
- 字段名 `npu*`、`vllm*` 为历史命名，实际与厂商无关：`npu*` 表示通用加速卡指标（默认查询 `accelerator_*` 模板，可自定义 PromQL）；`vllmMode` 默认 `off`，仅在显式设为 `auto/direct/prom` 时启用 vLLM 引擎指标适配。

## 顶层结构

| 字段 | 说明 |
|---|---|
| `version` | 配置版本，目前为 `1`（向后兼容的字段新增不升版本，见 [CONFIG_MIGRATION.md](CONFIG_MIGRATION.md)） |
| `auth`（可选） | 默认登录账号/密码（`adminUser/adminPassword/superUser/superPassword`）；HTTP 接口下发时密码字段脱敏，保存时服务端保留真实值；含明文密码时启动会打印安全警告 |
| `scheduler` | 调度权重、满值、过载阈值、重试与冷却 |
| `collector` | 直连 `/metrics` 与 Prometheus 采集间隔/超时/过期时间 |
| `proxy` | 请求体上限、连接/空闲超时、每实例最大连接数 |
| `logging` | 环形日志、控制台格式/级别、访问日志分离 |
| `watchdog` | 进程内存/事件循环延迟看门狗 |
| `affinity` | SSE / 多轮会话亲和 |
| `dynamicPool` | 动态连接池（按机器维度缩放、排队、过载暂缓放行） |
| `rateLimit` | RPM/TPM/并发/日限额/月限额/单请求 Token 上限 |
| `report` | 高峰报表采样与保留策略 |
| `ipBlock` | IP 段屏蔽（静默断开） |
| `lowPriorityIps` | 低优先级 IP 段（排队靠后） |
| `vip` | VIP token 优先放行与普通容量保底 |
| `observability` | `/metrics`、OTLP Trace、审计日志及外部外发（Webhook / Syslog） |
| `apiKeys` | 网关 API Key 推理校验与上游转发开关 |
| `timeSchedule` | API Key 仅闲时模型的每周忙闲时设置（`enabled`、`timezone`、`mode`、`windows`），见下文 |
| `cluster` | 多副本控制面 Peer 同步、Redis 租约选主（leader election） |
| `cors` | 可选 CORS 中间件（默认关闭） |
| `cache` | 可选响应缓存（内存 / 磁盘持久化 / Redis 共享 / SSE 流式缓存，默认关闭） |
| `hooks` | 外部 HTTP 策略钩子（请求前 allow/block/rewrite、非流式响应后检查/改写） |
| `guardrails` | 内置护栏（PII 脱敏、提示词注入检测、自定义拦截正则、提示词长度上限） |
| `teams` | 团队/项目及其日/月预算（配合 API Key 的 `team` 字段与账单导出） |
| `securityHeaders` | 浏览器安全响应头（CSP / X-Frame-Options / Referrer-Policy 等，默认开启） |
| `sso` | 受信任反向代理 Header SSO（配合 oauth2-proxy/Authentik 等实现 OIDC/LDAP/MFA） |
| `oidc` | 原生 OIDC 授权码 + PKCE 登录（JWKS/id_token 校验、组映射角色、组织声明） |
| `ldap` | LDAP/AD 登录（服务账号绑定 + 用户搜索 + 用户绑定、组映射、StartTLS/LDAPS） |
| `jwtAuth` | 推理接口 `/v1/*` 的无状态 JWT/OIDC Bearer 校验（JWKS 或 HMAC，模型/团队/组织声明；`jwksRefreshSec` 控制 JWKS 定时刷新，30–86400，默认 300） |
| `distributed` | 多副本 Redis 共享限流/配额/预算状态（`backend: redis`，失败 open/closed 可配） |
| `billing` | 用量账本、月度发票结算（JSON/CSV/HTML）、外部对账与计费 Webhook |
| `organizations` | 组织层级（团队归属组织、组织日/月预算、组织级限流、租户管理员隔离） |
| `encryption` | 可选静态字段加密（本地 AES-256-GCM 主密钥环 / Vault KV / Vault Transit / AWS KMS） |
| `modelDiscovery` | 自动探知上游 `/v1/models`：周期探测、`/v1/models` 暴露发现模型、可选自动路由，见下文 |
| `mfaPolicy` | 强制 MFA 策略：`{enforce, roles:[...]}`，命中角色未绑定 MFA 时登录后只允许访问认证与只读概览并引导绑定，见身份体系 |
| `listeners` | 模型调用监听端口列表 |
| `datasources` | Prometheus / 指标数据源 |
| `upstreams` | OpenAI 兼容推理服务实例（vLLM / SGLang / TGI / Ollama / 云端 OpenAI 兼容 API 等） |
| `models` | 模型路由 |

## 调度 `scheduler`

| 字段 | 默认 | 说明 |
|---|---|---|
| `weights.kvCache/waiting/running/npuUtil/npuHbm/npuTemp/inflight` | 1.0 / 1.0 / 0.4 / 0.5 / 0.4 / 0.3 / 1.0 | 各分项权重（0–100） |
| `weights.queue` | 0.8 | 网关动态连接池压力权重：`(active + queued) / (当前并发上限 + queued)`；并发槽位已满或排队越长负载分越高，新请求优先转向空闲实例 |
| `weights.prefixCache` | 0.15 | 引擎前缀缓存命中率权重：`(1 - 命中率/100)` 计入负载分；无该指标时不惩罚 |
| `fullScale.waiting/running` | 4 / 32 | **每台机器**满值（评估实例时 × 机器数） |
| `thresholds.kvCache/npuUtil/npuHbm/npuTemp` | 90 / 95 / 95 / 90 | 百分比/温度过载阈值（% / ℃） |
| `thresholds.waiting` | 2 | **每台机器**引擎 waiting 过载阈值（整数，实际阈值 = 值 × 机器数）；无引擎 waiting 指标的后端该阈值不生效 |
| `tempWarn` | 80 | 温度惩罚起始线（℃） |
| `inflightTokenCapacity` | 131072 | **每台机器**在途 Token 归一化容量（× 机器数） |
| `longContextThreshold` | 16000 | 长上下文强制路由到最低 KV 的阈值（Token，0=关闭） |
| `maxAttempts` | 2 | 最大尝试次数（含首次，1–8） |
| `retryOnStatuses` | [502,503,504] | 首字节前自动重试状态码（400–599） |
| `failureCooldownMs` | 3000 | 失败冷却时间（ms） |
| `prefixCache` | 关闭 | 软前缀缓存亲和配置，见下表 |
| `smartRouting` | 关闭 | 延迟/成本/SLO 感知评分与错误率离群摘除，见下表 |
| `hedging` | 关闭 | 同请求对冲：非流式请求首候选超过 `delayMs` 未完成时并行请求下一候选，先成功者返回，见下表 |

### 前缀缓存亲和 `scheduler.prefixCache`

默认关闭，开启后按提示词前缀哈希记住最近选中的健康实例，再次命中相同前缀时在选路时给予负载分减免（软偏好，不是硬绑定）：

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | false | 是否启用前缀缓存亲和路由 |
| `weight` | 0.5 | 亲和加分权重（0–10）：命中前缀的首选实例负载分减该值后再比较 |
| `ttlMs` | 600000 | 前缀映射 TTL（1000–86400000 ms） |
| `maxEntries` | 20000 | 前缀映射最大条目数（LRU，100–1000000） |
| `prefixChars` | 1024 | 取 system/instructions/tools + 消息内容前 N 个字符计算 SHA-256（32–32768） |
| `minChars` | 128 | 提示词前缀短于该值时不启用前缀亲和，避免短提示把流量粘到单个实例（16–32768，不能大于 `prefixChars`） |

约束：仅对未过载、未冷却的候选实例加分；硬会话亲和（`affinity`）仍优先于前缀亲和；首选实例过载/冷却/全池过载时自动让位。「前缀缓存命中率」指标（`prefixCacheHit`，0–100）优先从直连 vLLM `/metrics` 解析 `vllm:gpu_prefix_cache_hit_rate` / `vllm:prefix_cache_hit_rate`（比例）或 `prefix_cache_queries`/`prefix_cache_hits` 计数器，也可通过数据源 `queries.vllmPrefixCache` 查询；仅当调度权重 `weights.prefixCache > 0` 且指标新鲜时参与打分。

## 采集器 `collector`

| 字段 | 默认 | 说明 |
|---|---|---|
| `directIntervalMs` / `directTimeoutMs` | 1000 / 2000 | 直连引擎 `/metrics` 采集间隔与超时（ms） |
| `promIntervalMs` / `promQueryTimeoutMs` | 2500 / 3000 | Prometheus 指标采集间隔与单查询超时（ms） |
| `staleAfterMs` | 10000 | 指标过期时间；过期后调度按缺失处理 |

## 代理 `proxy`

| 字段 | 默认 | 说明 |
|---|---|---|
| `maxBodyBytes` | 16777216（16MB） | 单请求体上限，超出返回 413 `request_too_large` |
| `connectTimeoutMs` | 3000 | 上游 TCP 连接超时（ms） |
| `upstreamIdleTimeoutMs` | 600000 | 上游响应空闲超时（ms，0=不超时） |
| `maxSocketsPerHost` | 500 | 每实例最大连接数（动态池 `maxConcurrency: 0` 时跟随此值） |

## 日志 `logging`

| 字段 | 默认 | 说明 |
|---|---|---|
| `ringSize` | 3000 | 内存环形日志条数（100–100000） |
| `stdout` | true | 是否输出到控制台 |
| `flushIntervalMs` | 200 | SSE 实时日志批量推送间隔（ms） |
| `maxStreamClients` | 20 | 日志 SSE 最大并发客户端数（1–200） |
| `format` | `text` | 控制台格式：`text`（人类可读，带本地时间/IP 前缀）或 `json`（每行一条 JSON，含 `id/ts/level/type/text/...` 结构化字段） |
| `level` | `info` | 进入环形缓冲区/控制台/SSE 的最低级别：`debug` / `info` / `warn` / `error` |
| `accessLog` | true | 是否将路由/完成/重试（route/done/retry）访问记录输出到主日志（环形缓冲、控制台、SSE） |
| `accessFile` | `""` | 可选，数据目录下的相对文件名（如 `access.jsonl`）；访问记录额外以 JSONL 追加写入，超过 50MB 轮转为 `.1`。需要纯净分离时设 `accessLog: false` + `accessFile: "access.jsonl"` |

## 看门狗 `watchdog`

| 字段 | 默认 | 说明 |
|---|---|---|
| `intervalMs` | 2000 | 健康检查间隔（ms） |
| `maxRssMb` | 2048 | 进程 RSS 告警/重启上限（MB，0=关闭） |
| `eventLoopLagWarnMs` | 1500 | 调度循环延迟告警阈值（ms） |
| `unhealthyThreshold` | 3 | 连续异常多少次判定不健康 |

## 会话亲和 `affinity`

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | true | 是否启用会话亲和（同一会话优先落到同一实例） |
| `ttlMs` | 1800000 | 亲和映射 TTL（ms） |
| `maxEntries` | 20000 | 亲和表最大条目数 |
| `headers` | `x-session-id`, `x-conversation-id`, `x-chat-id`, `x-session-affinity` | 提取会话 ID 的请求头（按顺序） |
| `bodyFields` | `session_id`, `conversation_id`, `chat_id`, `sessionId`, `conversationId`, `chatId`, `thread_id`, `threadId`, `metadata.session_id`, `metadata.conversation_id` | 提取会话 ID 的请求体字段（支持 `metadata.x` 点路径） |
| `contentHash` | true | 无显式会话 ID 时按 model + system + 首条用户消息内容指纹生成亲和键 |
| `streamOnly` | false | 为 true 时仅流式请求启用亲和 |

## 动态连接池 `dynamicPool`

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | true | 是否启用在途并发限制与排队 |
| `perMachine` | true | 按机器维度：下列并发/排队值为每台机器值，实际 × 实例机器数 |
| `minConcurrency` | 4 | 单机并发下限 |
| `maxConcurrency` | 0 | 单机并发上限；0 = 跟随 `proxy.maxSocketsPerHost`（不乘机器数） |
| `initialConcurrency` | 0 | 单机初始上限；0 = 从最大开始 |
| `overloadConcurrency` | 1 | 单机过载/冷却并发上限（0 = 完全暂停放行），不能大于 `minConcurrency` |
| `decreaseFactor` | 0.5 | 失败下调系数（0.1–0.99） |
| `recoveryIntervalMs` | 2000 | 恢复间隔（ms） |
| `recoveryStep` | 0 | 单机恢复步长；0 = 自动取有效最大上限 10% |
| `queueTimeoutMs` | 30000 | 排队超时（0=不超时），超时返回 504 `pool_queue_timeout` |
| `maxQueue` | 2000 | 单机每个优先级队列最大排队数（× 机器数）；0 = 不排队 |
| `metricPressure` | true | 是否按指标压力线性收缩 |
| `pressureStart` | 0.6 | 压力起始比例（0–0.95） |

**按机器数缩放**：机器数解析顺序：`upstreams[].machineCount` → `monitor.npuTarget` 去重主机数 → 1。例：单机 30 并发在 8 台实例 = 240、4 台实例 = 120。

**过载暂缓放行**：引擎 `waiting > thresholds.waiting × 机器数` → 判过载，动态池并发降到 `overloadConcurrency × 机器数`，超出的请求进入队列；waiting 回落后恢复。无引擎指标时该机制不生效。

## 限流 `rateLimit`

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | true | 总开关；下方上限为 0 时不限制 |
| `keyHeaders` | `authorization`, `x-api-key`, `x-user-id` | 用于识别调用方 Key 的请求头（按顺序匹配，大小写不敏感） |
| `keyFallbackToIp` | true | 请求头均缺失时按客户端 IP 计数 |
| `windowMs` | 60000 | RPM/TPM 滑动窗口（ms，1000–3600000） |
| `rpmPerKey` / `rpmGlobal` | 0 / 0 | 每 Key / 全局每窗口请求数上限 |
| `tpmPerKey` / `tpmGlobal` | 0 / 0 | 每 Key / 全局每窗口 Token 上限 |
| `concurrencyPerKey` / `concurrencyGlobal` | 0 / 0 | 每 Key / 全局并发上限 |
| `maxPromptTokens` / `maxOutputTokens` | 0 / 0 | 单请求输入 Token 估算上限 / 请求声明的 `max_tokens` 上限（超限返回 400） |
| `dailyRequestsPerKey` / `dailyRequestsGlobal` | 0 / 0 | 每日请求限额（跨天重置） |
| `dailyTokensPerKey` / `dailyTokensGlobal` | 0 / 0 | 每日 Token 限额 |
| `monthlyRequestsPerKey` / `monthlyRequestsGlobal` | 0 / 0 | 每月请求限额 |
| `monthlyTokensPerKey` / `monthlyTokensGlobal` | 0 / 0 | 每月 Token 限额 |

日/月配额持久化在 `<dataDir>/quota-state.json`；VIP 可跳过限流/限额（见 `vip`）。

## 高峰报表 `report`

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | true | 是否启用高峰记录与报表 |
| `sampleIntervalMs` | 5000 | 采样间隔（ms，1000–60000） |
| `historyHours` | 24 | 分钟级历史保留时长（小时，1–168），用于补生成历史报告 |
| `maxSessions` | 20 | 最多保留报表会话数（5–200） |
| `maxSessionHours` | 12 | 单次记录最长时长（小时，1–72） |
| `autoPeakEnabled` | false | 是否按时段自动开始/停止记录 |
| `autoPeakWindows` | [] | 自动高峰时段数组，格式 `"HH:MM-HH:MM"`（支持跨午夜） |

## IP 屏蔽 `ipBlock` / 低优先级 `lowPriorityIps`

| 字段 | 默认 | 说明 |
|---|---|---|
| `ipBlock.enabled` | true | 是否启用 IP 屏蔽 |
| `ipBlock.rules` | [] | 规则数组（最多 1000 条），支持单个 IP、CIDR、`a.b.c.1-20`/`a.b.c.1-a.b.c.20` 范围；命中后直接断开连接，不返回 HTTP 响应 |
| `lowPriorityIps.enabled` | true | 是否启用低优先级 IP 段 |
| `lowPriorityIps.rules` | [] | 同上格式（最多 1000 条）；命中 IP 的请求排到普通/VIP 之后，VIP 请求不受降级 |

## VIP `vip`

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | true | 是否启用 VIP 优先放行 |
| `tokens` | [] | VIP token 列表（最多 10000 个），匹配 `Authorization: Bearer` / `x-api-key` 等请求头 |
| `bypassRateLimit` | true | VIP 请求跳过 RPM/TPM/并发/日/月限额且不占普通用户额度 |
| `bypassTokenCaps` | true | VIP 请求跳过单请求输入/输出 Token 上限 |
| `poolPriority` | true | VIP 请求在动态连接池排队时优先放行 |
| `poolReserve` | 2 | 每实例为 VIP 预留的并发槽位（0–1000）；无 VIP 时全部容量归普通用户 |

## 数据源 `datasources`

| 字段 | 默认 | 说明 |
|---|---|---|
| `id` / `name` / `url` | — | 标识、显示名与 Prometheus 基础 URL |
| `timeoutMs` | 3000 | 查询超时（ms） |
| `auth` | `none` | 认证方式：`none` / `bearer` / `basic` |
| `token` / `username` / `password` | `""` | Bearer Token 或 Basic 凭据（HTTP 配置接口会按角色脱敏） |
| `insecure` | false | 是否跳过 Prometheus TLS 证书校验 |
| `hostHeader` / `hosts` | `""` / `{}` | 自定义 Host 头 / 域名→IP 映射（`{"prom.example.com":"10.0.0.5"}`） |
| `chipLabel` | `""` | 加速卡号标签名（由监控系统决定，如 `id` / `gpu` / `chip`；节点级指标留空） |
| `queries.npuUtil/npuHbm/npuTemp/vllmRunning/vllmWaiting/vllmKvCache/vllmPrefixCache` | 内置通用模板 | PromQL 模板，支持 `{target}`/`{chips}`；留空不采集该项。默认加速卡示例指标为 `accelerator_*`，请按实际 exporter 替换；引擎指标（含可选前缀缓存命中率 `vllmPrefixCache`）为可选适配 |

### 智能路由 `scheduler.smartRouting`

| 字段 | 默认 | 说明 |
|---|---|---|
| `latencyWeight` | 0 | 延迟感知权重（0–100，0=关闭）：按各实例历史平均请求耗时 / 候选最大耗时归一化后计入负载分（成功请求耗时滑动累计） |
| `costWeight` | 0 | 成本感知权重（0–100，0=关闭）：按 `upstreams[].inputCostPer1M/outputCostPer1M` 估算请求成本（输入用预估 prompt tokens，输出按 256 tokens 估算），相对最大成本归一化后计入负载分 |
| `outlierEnabled` | false | 是否启用基于错误率的离群实例摘除；启用后不再在单次失败时立即按 `failureCooldownMs` 冷却，而由滑动窗口判定 |
| `outlierWindow` | 20 | 滑动窗口请求数（2–1000） |
| `outlierMinRequests` | 5 | 窗口内最少样本数后才判定（1–1000） |
| `outlierErrorRate` | 50 | 错误率达到该百分比（1–100）即冷却该实例 |
| `outlierCooldownMs` | 30000 | 离群摘除冷却时间（100–3600000 ms） |
| `sloWeight` | 0 | 延迟 SLO 惩罚权重（0–100，0=关闭）：对配置了 `latencySloMs` 且平均耗时超标的实例，按 `sloWeight × clamp(avg/SLO - 1, 0, 1)` 扣分 |
| `sloAutoWeight` | false | 延迟 SLO 自动权重：样本数 ≥ `sloMinSamples` 后按 `1/(avg/SLO)` 动态缩放实例权重（限制在 0.25–2 倍），无需手工调权 |
| `sloMinSamples` | 5 | 1–10000；计算 SLO 自动权重/惩罚前所需的最少耗时样本数 |

### 同请求对冲 `scheduler.hedging`

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | false | 是否启用对冲 |
| `delayMs` | 500 | 1–60000；主请求发出后延迟多少毫秒启动对冲请求 |
| `maxParallel` | 2 | 2–4；同一请求最多并行的候选数 |

仅对非流式请求生效；响应缓存键非空（缓存命中路径）、启用 `hooks.postResponse` 或输出侧 moderation 时自动跳过。候选按调度评分排序，主候选发出后每隔 `delayMs` 启动一个对冲候选；首个成功（`kind=done` 且非上游错误）的结果返回，其余请求取消并释放连接、并发与限流槽位；获胜响应带 `X-Gateway-Hedge: true`。

## 服务实例 `upstreams`

| 字段 | 默认 | 说明 |
|---|---|---|
| `id` / `name` / `baseUrl` | — | 标识（`[A-Za-z0-9_-]{1,64}`）、名称、OpenAI 兼容基础地址 |
| `enabled` / `weight` | true / 1 | 启停与调度权重（0.1–10） |
| `apiKey` | `""` | 静态上游密钥（按 `apiKeyHeader` / `apiKeyPrefix` 发送）；留空时透传客户端凭据（网关签发的 Key 默认剥离，见 `apiKeys.forwardClientKey`） |
| `apiKeyHeader` / `apiKeyPrefix` | `Authorization` / `"Bearer "` | 凭据请求头与前缀；设置 `apiKeyPrefix: ""` 可发送裸密钥（如 `x-api-key`） |
| `headers` | `{}` | 自定义上游请求头（空值忽略） |
| `query` | `{}` | 追加到每个上游请求的查询参数（最多 32 个），如 `{"api-version":"2024-10-21"}`（Azure OpenAI 兼容） |
| `hostHeader` / `sni` | `""` | 上游 Host/VHost 头与 TLS SNI |
| `tlsInsecureSkipVerify` / `tlsMaxVersion` | false / `""` | 仅对特定自签上游关闭证书校验 / 限制 TLS `1.2` 或 `1.3`；其它上游保持严格校验 |
| `tlsCaFile` | `""` | 自定义 CA PEM 文件（严格校验该上游证书） |
| `tlsClientCertFile` / `tlsClientKeyFile` | `""` | mTLS 客户端证书/私钥文件，必须成对配置；配置校验会加载验证 |
| `oauth` | 关闭 | OAuth2 `client_credentials` 配置，见下表；启用后默认以 `Authorization: Bearer <access_token>` 发往上游并缓存令牌 |
| `awsSigV4` | 关闭 | AWS Signature Version 4 签名（`region/service/accessKey/secretKey/sessionToken`）；启用后覆盖静态/OAuth/租户 Authorization |
| `machineCount` | 0 | 可选机器数（1–1000）；0 = 自动按 `monitor.npuTarget` 去重主机数 → 1 |
| `inputCostPer1M` / `outputCostPer1M` | 0 | 该实例的上游成本（USD/1M tokens），用于 `scheduler.smartRouting.costWeight` 成本感知选路 |
| `maxRpm` / `maxTpm` / `maxConcurrency` | 0 | 每上游独立限流（0=不限）：每分钟请求/Token 与在途并发；触发时跳过该实例换下一个候选，全部候选被限流返回 429 `upstream_rate_limited` |
| `requestTimeoutMs` / `idleTimeoutMs` | 0 | 每上游独立超时（ms）：单次尝试总超时 / 上游空闲超时；优先级 实例 > 模型 > 全局 |
| `org` | `""` | 所属组织（租户隔离）：非空时仅该组织租户的模型/Key/请求可使用，其他组织模型引用该实例会在配置校验时报错 |
| `region` | `""` | 跨区域故障切换标签（≤64 字符，不能含空白）；配合模型 `regions` 实现按区域分层的 failover |
| `latencySloMs` | 0 | 该实例的延迟目标（ms，0=不启用 SLO）；用于 `smartRouting.sloWeight/sloAutoWeight` |
| `monitor.npuEnabled/npuSourceId/npuTarget/npuChips` | false/空 | 加速卡指标关联；`npuTarget` 支持多值/IP 段 |
| `monitor.vllmMode` | `off` | `off` / `auto` / `direct` / `prom`；非 vLLM 后端保持 `off` |
| `monitor.vllmMatchMode/vllmSourceId/vllmTarget/metricsUrl` | `instance`/空 | 可选 vLLM 引擎指标匹配方式（`instance`/`model`）与地址 |

### 上游 OAuth `upstreams[].oauth`

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | false | 是否启用 OAuth2 令牌获取 |
| `tokenUrl` | — | 令牌端点（http/https） |
| `clientId` / `clientSecret` | — | 客户端凭据；`clientSecret` 非空时使用 HTTP Basic 认证，否则以 `client_id` 表单字段发送（公共客户端） |
| `scope` / `audience` | `""` | 表单中的 `scope` / `audience` |
| `extraParams` | `{}` | 额外表单参数 |
| `expirySkewSec` | 60 | 提前多少秒刷新令牌（0–3600） |

**上游凭据优先级**：API Key 映射的上游凭据（多租户，`api-keys.json`）→ `oauth` 令牌 → 静态 `apiKey` → 透传客户端凭据（`apiKeys.forwardClientKey` 控制网关 Key 是否保留）。`headers` 中同名头在最后应用。

## 模型路由 `models`

| 字段 | 默认 | 说明 |
|---|---|---|
| `name` / `enabled` / `upstreams` / `upstreamModel` / `note` | — / true | 模型名、启停、候选实例 ID 列表、统一上游模型名改写、备注 |
| `upstreamModels` | {} | 可选，按实例 ID 覆盖上游模型名（如 `{"u1":"qwen-7b","u2":"qwen-14b"}`）；同一路由下不同实例提供的模型名不同时使用。请求转发前按优先级改写请求体 `model`：`upstreamModels[实例ID]` > `upstreamModel` > 路由 `name`。键必须是该模型 `upstreams` 中的实例，模型名最长 256 字符且不能含控制字符 |
| `maxQueue` | 沿用全局 | 可选，模型在单实例当前优先级队列中的排队上限（0=不排队；`perMachine` 时 × 机器数） |
| `maxConcurrency` | 不限 | 可选，模型在整个网关内的最大在途请求数（跨全部上游，0/省略 = 不限）；达到上限返回 429 `model_concurrency_exceeded` |
| `requestTimeoutMs` | 不限 | 可选，单请求总超时（毫秒，覆盖动态池排队 + 上游重试 + 流式输出；0/省略 = 不限）；超时返回 504 `model_timeout` |
| `idleTimeoutMs` | 沿用全局 | 可选，覆盖 `proxy.upstreamIdleTimeoutMs`（0/省略 = 沿用全局；否则 1000–3600000），用于该模型的上游响应空闲超时 |
| `fallbackModels` | [] | 可选，降级模型链（顺序）；主模型在首字节写出前全部失败时切换到下一个模型/其上游；禁止自引用/循环，最多 16 层；降级成功响应计入请求模型统计，但按实际降级模型单价估算花费 |
| `cacheTtlMs` | 0 | 可选，该模型的响应缓存 TTL 覆盖（100–86400000 ms；0/省略沿用 `cache.ttlMs`） |
| `defaultParams` | {} | 可选，请求 JSON 顶层默认参数：字段不存在时补充（不能包含 `model`/`stream`） |
| `overrideParams` | {} | 可选，请求 JSON 顶层强制覆盖参数（如强制 `max_tokens` 上限；不能包含 `model`/`stream`） |
| `removeParams` | [] | 可选，转发前从请求 JSON 顶层移除的字段名列表 |
| `routeRules` | [] | 可选，按请求头 / 网关 Key 属性把候选实例限制到子集：`[{header,value,apiKeyName,apiKeyId,team,upstreams}]`，条件之间 AND，首条匹配生效，`upstreams` 必须是该模型 `upstreams` 的子集 |
| `org` | `""` | 所属组织；非空时仅该组织租户在 `/v1/models` 可见并可路由该模型，其他组织请求视为未知模型 |
| `regions` | [] | 跨区域故障切换顺序（如 `["east","west"]`，最多 16 个）；上游按其 `region` 归入对应层，候选先按层顺序再按调度评分；未列出的区域排最后 |
| `costRouting` | 关闭 | 语义/复杂度成本路由：`{enabled, simpleMaxPromptTokens(默认512), complexKeywords:[...], simpleUpstreams:[...], complexUpstreams:[...]}`；请求估算 prompt tokens 超过阈值、含图片/工具调用或提示词命中复杂关键词时优先 `complexUpstreams`，否则优先 `simpleUpstreams`；未配置子集的场景仍走全部候选 |
| `canary` | 关闭 | 百分比金丝雀分流：`{enabled, percent(0-100), upstreams:[实例ID], stickyBy, header}`；`stickyBy` 默认 `user`（按用户/租户粘性，同一主体始终进入同一分支），可选 `request`（按 traceId 随机，每请求重新分桶）、`api_key`、`team`、`org`、`client_ip`、`header`（需配置 `header` 名）；落入 `percent` 比例的请求只走 canary 子集，其余只走非 canary 子集（子集为空时回退全部候选） |
| `weightedRouting` | 关闭 | 严格加权流量分配：`{enabled, weights:{实例ID: 正整数 1-1000000}}`；启用时必须为 `upstreams` 中的每个实例配置权重，请求按平滑加权轮询分配，每个完整权重周期内严格符合设定比例（如 70/30：每 100 个请求精确 70/30 且交替平滑发送）。选路忽略负载分、会话亲和与前缀缓存；仍先应用 `routeRules` / `canary` / `costRouting` 的候选子集。冷却中的实例会暂时跳过并在可用实例间按剩余权重重新归一化；请求失败仍会重试其他候选/降级模型；加权路由下不启用对冲。可在模型弹窗或 JSON 中配置，保存后热生效 |
| `tokenSchedule` | 关闭 | 模型级 Token 时段访问控制：`{allDayTokens:[API Key ID 或名称...], offPeakTokens:[...]}`。条目按网关签发的 API Key 的 Key ID 或名称匹配。任一列表非空时，仅列出的 Token 可访问该模型：全时段 Token 任意时间可调用；仅闲时 Token 只在全局 `timeSchedule` 判定为闲时可调用（忙时返回 403 `model_offpeak_only`）；未列出的 Token 与匿名请求返回 403 `model_not_allowed`。同一 Token 不能同时出现在两个列表（每个列表最多 1000 项，每项最长 128 字符）。两个列表都为空 = 不限制。适用于 `/v1/chat/completions`、`/v1/messages` 及 `/v1/models` 可见性；与 API Key 自身的 `models`/`offPeakModels` 同时生效（均需允许）。可在模型弹窗或 JSON 中配置，保存后热生效 |
| `cachedInputPricePer1M` | 同 input 单价 | 缓存命中输入 Token 单价（USD/1M）；省略 = 与 `inputPricePer1M` 相同；`0` = 缓存命中免费 |
| `audioInputPricePer1M` / `audioOutputPricePer1M` | 0 | 音频输入/输出 Token 单价（USD/1M，0=回退到普通输入/输出单价） |
| `imagePrice` | 0 | 每张图片固定单价（USD/张，按请求中的 image 内容块数量计费） |

## 模型自动探知 `modelDiscovery`

默认关闭。开启后网关周期性探测每个上游的 `GET /v1/models`，把上游实际提供的模型合并到网关 `/v1/models` 响应，并可自动路由未在 `models` 中声明的模型：

```json
{
  "modelDiscovery": {
    "enabled": true, "intervalMs": 60000, "timeoutMs": 3000,
    "autoRoute": true, "exposeUnconfigured": true
  }
}
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | false | 是否启用周期探测 |
| `intervalMs` | 60000 | 探测间隔（1000–86400000 ms，小于 1000 自动钳制为 1000） |
| `timeoutMs` | 3000 | 单次探测超时（100–60000 ms） |
| `autoRoute` | true | 自动路由：请求的模型未在 `models` 中声明但被某上游探知时，按发现的健康上游自动创建临时路由 |
| `exposeUnconfigured` | true | 是否把未在 `models` 声明的发现模型合并进 `/v1/models` 与 `/v1/models/{id}`（`owned_by: airu-discovered`） |

- 探测复用上游的凭据（静态 API Key / headers / query / TLS 设置）访问 `{baseUrl}/v1/models`；不依赖 OAuth 令牌刷新。
- 显式声明的模型及别名优先于发现模型；显式路由配置了 `org` 时，发现模型不会绕过组织隔离（其他组织的上游不会暴露给当前租户）。
- 手动立即刷新：`POST /api/models/discover`（需要 `config:write`），返回各上游发现结果快照；审计动作 `model_discovery_refresh`。
- 观测：`airu_discovered_models{upstream}` 与 `airu_model_discovery_last_success_timestamp_seconds{upstream}`。

## 监听端口 `listeners`

| 字段 | 默认 | 说明 |
|---|---|---|
| `port` / `host` | — / `""` | 模型调用监听端口（0–65535，支持热增删）与绑定地址 |
| `models` | [] | 该端口开放的模型名数组；空 = 开放全部模型。`listeners` 非空时主端口仅看板/管理/健康检查 |

## 可观测性 `observability`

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

| 字段 | 默认 | 说明 |
|---|---|---|
| `metricsEnabled` / `metricsPath` / `metricsRequireAuth` | true / `/metrics` / false | Prometheus 指标开关、路径（以 `/` 开头）与是否需要管理员访问 |
| `tracing.enabled` / `otlpEndpoint` / `sampleRate` / `serviceName` | false / `""` / 1.0 / `airu` | OTLP/HTTP JSON 导出开关、collector 地址（自动追加 `/v1/traces`）、采样率（0–1）、服务名 |
| `tracing.headers` | `{}` | 发往 collector 的额外请求头（如 `Authorization`） |
| `tracing.insecure` / `tlsCaFile` | false / `""` | 跳过 collector TLS 校验 / 自定义 CA PEM 文件 |
| `tracing.timeoutMs` | 5000 | 单次导出超时（100–60000ms） |
| `tracing.batchSize` / `flushIntervalMs` | 128 / 2000 | 批量条数（1–2048）与刷新间隔（100–60000ms） |
| `tracing.maxQueueSize` | 512 | 异步队列上限（1–100000），队列满时丢弃并计数，不阻塞请求 |
| `tracing.retryMax` / `retryBackoffMs` | 3 / 200 | 失败（网络错误 / 429 / 5xx）重试次数（0–10）与指数退避基数（10–10000ms） |
| `audit.enabled` / `maxEntries` / `maxFileMb` | true / 5000 / 20 | 审计日志开关、内存环条数与 `audit.jsonl` 单文件大小上限 |
| `audit.ship.enabled` / `type` / `url` | false / `webhook` / `""` | 异步审计外发开关、目标类型（`webhook` 或 `syslog`）与地址：Webhook 为 `http(s)://` URL；Syslog 为 `host:port`、`udp://host:port` 或 `tcp://host:port` |
| `audit.ship.protocol` / `timeoutMs` | `udp` / 2000 | Syslog 传输协议（`udp`/`tcp`，`url` 带 `udp://`/`tcp://` 前缀时以 URL 为准）；单条发送超时（100–30000ms） |
| `audit.ship.headers` | `{}` | Webhook 额外请求头（如 `Authorization`）；启用静态加密时随配置密文落盘 |
| `pprofEnabled` | false | 开启需管理员/超级用户认证的 `/debug/pprof/` 性能剖析端点（goroutine/heap/allocs/block/mutex/threadcreate/CPU profile） |

## API Key 与集群 `apiKeys` / `cluster`

```json
{
  "apiKeys": { "requireForInference": false, "forwardClientKey": false },
  "cluster": { "enabled": false, "nodeId": "", "peers": ["http://gw2:8080"], "syncIntervalMs": 5000, "leaderElection": true, "leaderTtlSec": 15 }
}
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `apiKeys.requireForInference` | `false` | 为 `true` 时 `/v1/*` 必须携带网关签发的有效 API Key |
| `apiKeys.forwardClientKey` | `false` | 是否把网关签发的客户端 API Key 透传给上游；默认剥离 `Authorization` / `x-api-key` / `api-key` 中的网关 Key，避免上游日志泄漏密钥 |
| `cluster.enabled` | `false` | 启用多副本控制面同步；配合 `distributed` 时控制面快照同时写入 Redis 共享存储并对账 |
| `cluster.nodeId/peers/syncIntervalMs` | 自动 / `[]` / `5000` | 节点标识、peer 列表、拉取周期（毫秒，1000–600000） |
| `cluster.leaderElection` / `leaderTtlSec` | true / 15 | 启用 Redis 租约选主（需 `distributed.enabled=true`）；租约 TTL 5–300 秒（超出自动钳制），leader 状态见 `overview.leader` 与 `airu_cluster_leader*` 指标 |

集群共享密钥不写入配置，使用环境变量 `AIRU_CLUSTER_SECRET`（不要写入仓库）。`apiKeys` 可在看板 API Keys 页面或 `POST /api/keys/settings` 热更新；`cluster` 需改配置文件重启。

## 忙闲时 `timeSchedule`

定义每周循环的忙时/闲时时段，供带**仅闲时可用模型**的 API Key 使用。默认关闭；关闭时所有时间都视为闲时，仅闲时模型不受限制。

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

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | `false` | 启用忙闲时判断。为 `false` 时所有时间按闲时处理（仅闲时模型允许访问）。 |
| `timezone` | `Local` | `Local`（服务器本地时区）、`UTC`、固定偏移（如 `+08:00` / `UTC+8` / `GMT-05:30`），或主机具备时区数据时的 IANA 名称（如 `Asia/Shanghai`）。固定偏移不依赖系统时区数据库。 |
| `mode` | `busy` | `busy`：`windows` 定义忙时，其余时间为闲时；`offPeak`：`windows` 定义闲时，其余时间为忙时。 |
| `windows` | `[]` | 最多 50 个每周循环时段；`enabled=true` 时至少需要一个时段。 |
| `windows[].days` | — | 非空星期数组：`mon`、`tue`、`wed`、`thu`、`fri`、`sat`、`sun`（输入也接受 `monday` 等全称并规范化）。 |
| `windows[].start` / `end` | — | 本地时间 `HH:MM`（00:00–23:59）；开始与结束相同会被拒绝。若 `end` 早于 `start` 表示跨午夜，并覆盖次日的 00:00–`end`（例如周五 22:00–06:00 同时覆盖周六 00:00–06:00）。 |

保存配置后忙闲时立即热生效。当前求值状态（`busy`、`state`、`now`）通过 `GET /api/overview` 与 `GET /api/keys` 的 `timeSchedule` 字段返回，并在推理请求与 `/v1/models` 过滤中执行。

同一忙闲时状态也用于模型级 `tokenSchedule`（见上方 `models[].tokenSchedule`）：忙时 `offPeakTokens` 中的 Token 请求返回 403 `model_offpeak_only`。

### 每 Key 模型白名单 / 仅闲时模型 / 配额覆盖 / 上游凭据

通过 `POST /api/keys` 创建 API Key（或通过 `PUT /api/keys/{id}` 编辑元数据与模型列表）时可附加（存储于 `<dataDir>/api-keys.json`，API 列表不返回明文上游凭据）：

```json
{
  "name": "tenant-a",
  "models": ["chat-model"],
  "offPeakModels": ["batch-model"],
  "rateLimit": { "rpm": 60, "dailyTokens": 1000000 },
  "upstreamCredentials": { "llm-01": "tenant-upstream-secret" }
}
```

- `models`：全时段可用模型。`models` 与 `offPeakModels` 都为空时表示全部模型全时段可用；任一列表非空时，有效允许范围为 `models` ∪ `offPeakModels`（因此只填 `offPeakModels` 表示没有全时段模型）。其余模型返回 403 `model_not_allowed`。
- `offPeakModels`：仅闲时可用模型。忙时调用这些模型返回 403 `model_offpeak_only`，且该 Key 的 `/v1/models`、`/v1/models/{id}` 不会返回这些模型；同一个模型不能同时出现在两个列表中。
- `rateLimit`：可用字段 `rpm` / `tpm` / `concurrency` / `dailyRequests` / `dailyTokens` / `monthlyRequests` / `monthlyTokens`；省略继承全局 `rateLimit.*PerKey`，`0` 表示该 Key 不限此项。配置了任一覆盖后，即使全局限流未启用也会对该 Key 生效。
- `upstreamCredentials`：按上游 ID 映射租户专属上游密钥，优先级最高（覆盖静态 `apiKey` 与 `oauth`）。
- `PUT /api/keys/{id}` 可更新 `name`、`note`、`team`、`expiresAt`、`models` 与 `offPeakModels`；哈希、使用统计、`rateLimit`、`org` 与 `upstreamCredentials` 保持不变。

在 `requireForInference=false` 时，合法网关 API Key 仍会被识别并应用以上策略/统计，未知的客户端凭据则原样透传。

### 登录安全

- 首次启动未配置密码时自动生成随机强密码并写入 `<dataDir>/INITIAL_CREDENTIALS.txt`（0600），仅打印一次；
- 密码使用 PBKDF2-HMAC-SHA256（600,000 次迭代，`auth-state.json`）；
- 登录失败锁定：同 IP + 用户名 10 分钟内 5 次，或同 IP 10 分钟内 20 次，锁定 5 分钟，HTTP 返回 `429` 与 `Retry-After`。

## 响应缓存 `cache`

默认关闭（关闭时零开销）。开启后对非流式 JSON 推理响应做 LRU+TTL 精确/规范化匹配缓存；`cache.stream=true` 时也缓存 SSE 响应（首次请求边转发边捕获，命中时整段回放）。

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | false | 缓存总开关 |
| `ttlMs` / `maxEntries` / `maxBodyBytes` | 60000 / 1000 / 1MB | 过期时间、内存条目上限、单条响应体上限 |
| `stream` | false | 是否缓存 `text/event-stream` SSE 响应 |
| `normalize` | true | 规范化请求 JSON（键排序/空白归一）生成缓存键 |
| `ignoreFields` | [] | 生成缓存键时忽略的请求顶层字段（如 `user`、`stream_options`） |
| `persist` / `diskMaxMb` | false / 32 | 落盘到 `<dataDir>/cache.json`（0600）以便重启/共享盘复用，按访问时间淘汰超出容量部分 |
| `redisAddr` / `redisAddrs` / `redisCluster` | `""` / `[]` / false | 可选 Redis 共享缓存；Cluster 模式支持 `MOVED`/`ASK` 重定向（要求 `redisDb=0`） |
| `redisSentinelAddrs` / `redisMasterName` | `[]` / `""` | Sentinel 主节点自动发现（需配置 master 名） |
| `redisTls` / `redisTlsCaFile` / `redisTlsSkipVerify` / `redisTlsServerName` | false / `""` / false / `""` | Redis TLS（TLS 1.2+）：自定义 CA、跳过校验（仅测试/受信网络）、ServerName |
| `redisPassword` / `redisDb` / `redisKeyPrefix` | `""` / 0 / `airu:cache:` | Redis 密码（支持静态加密落盘）、DB、键前缀；Redis 不可用时回退内存并计数 `redisErrors` |
| `encrypt` | false | 缓存静态加密：磁盘 `cache.json` 整体与 Redis 条目使用 `encryption` 主密钥加密（需 `encryption.enabled=true`）；内存缓存保持明文 |
| `allowHeterogeneousModels` | false | 是否允许同一路由下不同上游模型名共享缓存（默认跳过） |

缓存键包含规范模型名与租户（网关 Key ID / 客户端凭据哈希 / 客户端 IP），避免跨租户命中；客户端发送 `Cache-Control: no-cache` 或 `no-store` 绕过缓存；上游返回 `no-store` 不缓存；缓存命中不计上游费用，响应头 `X-Gateway-Cache: HIT|MISS`（语义命中为 `SEMANTIC`）。
- **按模型 TTL**：`models[].cacheTtlMs`（100–86400000 ms，0/省略=沿用 `cache.ttlMs`）覆盖该模型的缓存过期时间；语义索引 TTL 不超过对应缓存条目过期时间。
- **相同请求 singleflight（防击穿）**：非流式请求精确缓存未命中时，相同缓存键的并发请求只会有一个回源（leader）填充缓存，其余等待后在响应带回 `X-Gateway-Cache: HIT` 与 `X-Gateway-Cache-Coalesced: true`（无需重复回源；leader 失败/未缓存时等待者继续按正常流程回源），计数 `airu_cache_coalesced_total`。流式请求不做合并。
- **批量失效**：`DELETE /api/cache?model=&keyId=&org=` 或 `POST /api/cache/invalidate` body `{"model","keyId","org"}`（字段均可选，全空=清空全部；`keyId` 兼容 `key`）；对内存/磁盘/Redis 精确条目及语义索引按模型/Key/组织过滤失效；绑定组织的身份强制只能失效本组织缓存。

**上游实际模型隔离与失效**：缓存条目记录 `model`/`upstreamId`/`upstreamModel`。同一路由的多个实例映射到不同真实模型名（`upstreamModels` 有多个不同值）时默认**跳过响应缓存**，防止把模型 A 的响应返回给可能路由到模型 B 的请求；确需共享时显式设置 `cache.allowHeterogeneousModels: true`。管理员可调用 `DELETE /api/cache?model=<路由名>`（或 `POST /api/cache/invalidate` body `{"model":"..."}`，留空清空全部；需要 `cache:manage`）按模型失效内存/磁盘缓存与语义索引（Redis 后端对本地已知键执行 DEL）。

### 语义缓存 `cache.semantic`

在精确缓存未命中后，按提示词嵌入向量余弦相似度命中历史响应（仅非流式或 `cache.stream=true`）：

```json
{ "cache": { "enabled": true, "semantic": {
  "enabled": true, "mode": "local", "similarityThreshold": 0.9, "maxEntries": 200, "ttlMs": 0,
  "embeddingUrl": "", "embeddingModel": "", "embeddingApiKey": "", "embeddingTimeoutMs": 3000,
  "embeddingProviders": [],
  "rerank": { "enabled": false, "url": "", "model": "", "apiKey": "", "headers": {}, "timeoutMs": 3000, "topK": 5, "minScore": 0, "candidateThreshold": 0 }
} } }
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` / `mode` | false / `local` | 语义缓存开关与向量模式：`local` 本地确定性哈希特征向量（词/字符 n-gram，零依赖离线可用）；`http` 调用 OpenAI 兼容 `/v1/embeddings` 接口 |
| `similarityThreshold` | 0.9 | 余弦相似度阈值（0–1） |
| `maxEntries` / `ttlMs` | 200 / 0 | 语义索引最大条目与 TTL（0 = 沿用 `cache.ttlMs`） |
| `embeddingUrl` / `embeddingModel` / `embeddingApiKey` | `""` | `mode=http` 时的嵌入接口地址、模型名与 Bearer 密钥（静态加密开启时 `embeddingApiKey` 密文落盘） |
| `embeddingTimeoutMs` | 3000 | 嵌入请求超时（100–30000 ms）；失败只跳过语义缓存并计数，不影响请求 |
| `embeddingProviders` | [] | 多 embedding 提供方有序容错列表（最多 8 个）：`{mode:"local"\|"http", url, model, apiKey, timeoutMs}`；非空时优先于传统单提供方字段，按顺序尝试直到成功，全部失败才跳过语义缓存并计数 |
| `rerank` | 关闭 | 候选重排：`{enabled, url, model, apiKey, headers, timeoutMs(100-30000), topK(1-50), minScore(0-1), candidateThreshold(0-1)}`。启用后先用相似度 `candidateThreshold`（0=自动取 `similarityThreshold-0.15`，下限 0.05）筛出最多 `topK` 个带原始 prompt 的候选，调用 OpenAI/Jina/Cohere 兼容 rerank 接口（`POST {query, documents, top_n, model?}`，解析 `results[].relevance_score/score`、`data[].score` 或 `scores[]`），选最高分且 ≥ `minScore` 的候选；rerank 调用失败时回退余弦相似度并仍要求达到 `similarityThreshold` |

## 外部策略钩子 `hooks` 与内置护栏 `guardrails`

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

- **外部钩子**：`preRequest` 在路由/限流前收到 `{phase:"pre_request", request_id, model, stream, client_ip, headers(脱敏), api_key_id/name, team, body}`，返回 `{action:"allow"|"block"|"rewrite", status?, code?, message?, body?}`；`block` 直接返回错误（默认 403），`rewrite` 用返回的 JSON 请求体替换（不能切换模型）。`postResponse` 仅对非流式 JSON 2xx 响应生效（SSE 跳过），payload 含 `upstream_id/name/status/body`，可 `block`（替换为错误响应）或 `rewrite` 响应体。`failureMode: open` 调用失败放行，`closed` 返回 503 `hook_*_unavailable`；`headers` 可配置鉴权头，注意 URL/headers 属于敏感配置。
- **内置护栏**：`pii` 对请求 JSON 字符串字段按类型正则脱敏（跳过 `model`/`stream`），命中计入 `airu_guardrail_hits_total`；`promptInjection` 内置常见提示词注入模式 + `extraPatterns`，`action=block` 返回 400 `guardrail_prompt_injection`，`log` 仅记录；`blockPatterns` 命中返回 400 `guardrail_blocked`；`maxPromptChars>0` 超长返回 400 `guardrail_prompt_too_long`。仅处理 JSON 请求。
- **可插拔内容安全审核 `guardrails.moderation`**：调用外部审核提供方（OpenAI 兼容 `POST /moderations` 或返回 `{flagged, categories}` 的简单 JSON；`apiKey` 作为 Bearer，`headers` 可追加鉴权头），`checkInput` 检查提示词，`checkOutput` 在非流式响应写出前检查模型输出（输出命中返回 400 `moderation_output_blocked`）。`action: block` 拦截（输入 400 `moderation_blocked`），`log` 仅记录；`failureMode: open` 审核服务异常时放行并记录，`closed` 返回 503 `moderation_unavailable`。命中计入 `airu_guardrail_hits_total{guardrail="moderation"}`。`moderation.enabled` 可独立于 `guardrails.enabled` 工作。

## 团队 `teams` 与计费/预算

```json
{
  "organizations": [ { "name": "acme", "dailyBudgetUsd": 100, "monthlyBudgetUsd": 2000,
    "rateLimit": { "rpm": 600, "tpm": 2000000, "concurrency": 32, "dailyRequests": 0, "dailyTokens": 0, "monthlyRequests": 0, "monthlyTokens": 0 } } ],
  "teams": [ { "name": "team-a", "org": "acme", "dailyBudgetUsd": 10, "monthlyBudgetUsd": 200 } ]
}
```

API Key 可通过 `team` 字段归属团队（`POST /api/keys` 支持 `team`/`org`、`rateLimit.dailyBudgetUsd`、`rateLimit.monthlyBudgetUsd`、`rateLimit.budgetUsd`）；创建时若未填 `org` 会自动按团队配置推导。预算在转发前检查，超限返回 429：`budget_exceeded`（累计）、`daily_budget_exceeded`、`monthly_budget_exceeded`、`team_budget_exceeded`（团队日/月）、`org_budget_exceeded`（组织日/月）。花费按模型分项单价计算（输入/输出/缓存输入/音频输入/音频输出/图片），响应带 `usage.prompt_tokens_details.cached_tokens/audio_tokens` 与 `completion_tokens_details.audio_tokens` 时按实际 Token 及分项计费；缓存命中响应不计费；`GET /api/billing/export?format=csv|json`（需要 `billing:read`，租户管理员仅导出本组织）导出每 Key/团队/汇总账单。

### 租户隔离与租户配置 API

- 模型路由 `models[].org`、上游 `upstreams[].org`、API Key / 团队 / 用户的 `org` 共同形成租户边界：`/v1/models` 与推理路由按请求身份的组织过滤；模型只能引用同组织（或未归属组织）的上游，跨组织引用在配置校验阶段拒绝；未归属组织的模型/上游为全局资源，对所有组织可见。
- 组织级限流：`organizations[].rateLimit` 支持 `rpm/tpm/concurrency/dailyRequests/dailyTokens/monthlyRequests/monthlyTokens`（0=不限）；转发前按组织原子计数/预报，超限返回 429。启用 `distributed` 时通过 Redis 跨副本共享。
- 租户配置 API（需要 `tenant:manage`，`org_admin` 默认拥有）：`GET /api/tenant/config` 返回本组织可见的模型、上游（apiKey、headers、query、OAuth clientSecret/extraParams、AWS SigV4 凭据全部脱敏为空）、团队与组织信息；`PUT /api/tenant/config` 仅允许修改本组织资源，服务端强制写入 `org` 并拒绝占用全局或其他组织的上游 ID / 模型名 / 别名；再次提交脱敏为空的凭据字段时保留原值；可合并本组织 `rateLimit`；修改走与全局配置相同的校验/原子落盘流程，审计动作 `tenant_config_update`。
- 审计按组织隔离：`org_admin` 调用 `GET /api/audit` 时服务端强制只返回本组织条目（忽略 `org` 查询参数）；全局管理员可用 `?org=` 过滤。审计哈希链对带 `org` 的条目追加组织字段，旧条目哈希保持兼容。

## 安全响应头 `securityHeaders` 与 SSO `sso`

- `securityHeaders` 默认开启：`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`、`Permissions-Policy` 与 `csp`（默认允许自身资源与内联样式/脚本以兼容内嵌控制台，可按需收紧）。可配置 `enabled:false` 关闭或逐项覆写。
- `sso` 用于前置 oauth2-proxy / Authentik / Authelia / 企业 SSO 代理：仅当 TCP 对端 IP 命中 `trustedProxies` 时才信任 `headerUser`/`headerGroups`（默认 `X-Auth-Request-User` / `X-Auth-Request-Groups`）；组名匹配 `superuserGroups` → 超级用户，匹配 `adminGroups` → 管理员，否则 `defaultRole`（`viewer`/`admin`）。`sso.enabled=true` 必须配置至少一个 `trustedProxies`（IP 或 CIDR），否则校验失败。OIDC/LDAP/MFA 由前置代理提供，Airu 不直接保存 SSO 用户表。

## 静态加密 `encryption`

可选：对 `config.json` 与 `api-keys.json` 中的敏感字段做**字段级静态加密**（默认关闭，明文配置行为不变）。开启后，加密字段在内存与转发时自动解密，落盘（`PUT /api/config`、配置热更新保存、API Key 保存）时自动加密为带前缀的密文：

- `enc:v1:...`：本地 AES-256-GCM（`keySource=local` 或 `vault` 拉取主密钥后本地加密；每次加密随机 nonce）
- `enc:vault:...`：Vault Transit 远端加解密（`keySource=vault-transit`，配置里只保存 Vault 返回的密文）
- `enc:awskms:...`：AWS KMS 对称加解密（`keySource=aws-kms`，通过标准库 SigV4 调用 `TrentService.Encrypt/Decrypt`）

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

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` | false | 静态加密开关；`true` 时启动必须能加载主密钥，否则启动失败（fail-closed） |
| `keySource` | `local` | `local`（本地 AES-256-GCM）/ `vault`（启动时从 Vault KV v2 拉取 32 字节主密钥，再用本地 AES）/ `vault-transit`（远端 Transit 加解密）/ `aws-kms`（AWS KMS 对称加解密） |
| `keyFile` | `""` | `local` 主密钥文件路径（内容为 32 字节密钥的 base64/hex，支持 `env:变量名` 从环境变量读取）；环境变量 `AIRU_MASTER_KEY` 优先于该字段 |
| `vaultAddr` / `vaultSecretPath` / `vaultKeyField` | `""` / `secret/data/airu` / `masterKey` | Vault 地址（留空取 `VAULT_ADDR` / `AIRU_VAULT_ADDR`）；`vault` 模式读取的 KV 路径与字段名（兼容 KV v1/v2）；Token 只从 `AIRU_VAULT_TOKEN` / `VAULT_TOKEN` 读取 |
| `vaultTransitKey` | `airu` | `vault-transit` 模式的 Transit key 名；Token/地址来源同上 |
| `awsRegion` / `awsKmsKeyId` / `awsKmsEndpoint` | `""` / `""` / `""` | KMS 区域（留空取 `AWS_REGION` / `AWS_DEFAULT_REGION`）、密钥 ID/ARN/alias、可选自定义 KMS Endpoint（如 VPC Endpoint 或本地兼容服务）；凭据从 `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` / `AWS_SESSION_TOKEN` 读取 |

**加密范围**：`auth.adminPassword/superPassword`、`upstreams[].apiKey`、`upstreams[].headers` 值、`upstreams[].query` 值、`upstreams[].oauth.clientSecret/extraParams` 值、`upstreams[].awsSigV4.{accessKey,secretKey,sessionToken}`、`datasources[].{token,password}`、`hooks.{preRequest,postResponse}.headers` 值、`observability.tracing.headers` 值、`observability.audit.ship.headers` 值、`cache.redisPassword`、`vip.tokens`，以及 `api-keys.json` 中每把 Key 的 `upstreamCredentials` 值。

注意：

- `encryption` 配置块本身（算法/地址/密钥文件路径）不加密；**不要把主密钥或 Vault/AWS 凭据写入 `config.json`**，使用环境变量或密钥文件（0600）。
- 首次启用前生成的 `config.json.bak` 可能仍含旧明文；确认加密生效后请清理旧 `.bak` 及历史备份。
- 已加密的字段依赖对应密钥源解密：没有主密钥/密钥不匹配/密文损坏时配置加载或 API Key 加载会报错并拒绝启动（不会回退为明文）。
- **关闭加密 / 轮换密钥 / 更换 `keySource`**：先保持原 `keySource` 与密钥可用，将 `enabled` 改为 `false` 并重启——此时网关进入「只解密不加密」模式（旧密文仍可读取，新保存写回明文）；在界面/API 保存一次配置（并让 API Keys 保存一次，如修改任意 Key 或等待用量落盘；也可直接备份 `api-keys.json` 后用界面重建）确认磁盘上不再出现 `enc:` 前缀；之后再改成新 `keySource` 并设回 `enabled: true` 重启。直接改 `keySource` 而不先转明文会因密文来源与密钥源不匹配而启动失败。
- `config.json` 与 `api-keys.json` 在磁盘上为密文，但 `--backup` 归档本身未二次加密；仍需按敏感文件保护备份。`--check-config` 也会读取 `encryption` 配置与所需环境变量。
- 静态加密只覆盖网关落盘文件；集群快照、Webhook/Syslog 外发内容、上游 HTTP 流量仍需依赖网络隔离/TLS。
- **主密钥环与轮换（`--rekey`）**：`local` 模式可配置 `encryption.previousKeyFiles`（旧 32 字节主密钥文件列表）或环境变量 `AIRU_MASTER_KEY_PREVIOUS`（逗号/换行分隔的旧密钥），旧密文用旧密钥解密、新写入始终使用当前主密钥（`enc:v1:` 不变）。轮换步骤：配置新主密钥 + 旧密钥（previous）→ 运行 `airu --rekey --config <config.json> --data-dir <dir>`，会用当前主密钥重写 `config.json`、`api-keys.json` 与 `auth-state.json`（含 MFA 密钥）并备份旧文件 → 确认新密钥可启动后移除旧密钥。Vault Transit / AWS KMS 的密文本身携带密钥版本，历史密文由后端自动解密；跨 `keySource` 迁移请先用 decrypt-only 流程转为明文再重新启用。

## 密钥引用（`${ENV:...}` / `${FILE:...}`）

配置字符串值支持在加载时解析引用（`--check-config` 同样校验，缺失即失败）：

- `${ENV:NAME}`：读取环境变量 `NAME`；`${ENV:NAME:-默认值}` 在变量未设置或为空时使用默认值
- `${FILE:/abs/path}` 或 `${FILE:relative.path}`：读取文件内容并去除末尾换行；相对路径基于 `config.json` 所在目录

引用在解密字段与规范化之前解析；注意通过界面保存配置时会把解析后的值写回（若开启静态加密则密文落盘），如希望始终从环境变量读取密钥，建议直接用环境变量覆盖配置（或在无需落盘明文时保持配置文件只读）。

## OIDC / LDAP / JWT 身份体系

### 原生 OIDC 登录 `oidc`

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

- 登录入口 `GET /api/auth/oidc/login?redirect=/...` → 生成签名 `state` + `nonce` + PKCE S256 → 跳转 IdP `authorization_endpoint`（Discovery 自动获取）；回调 `GET /api/auth/oidc/callback` 用 code+verifier 换取 token，使用 JWKS 校验 `id_token`（RS/PS/ES 系列，校验 iss/aud/exp/nbf/nonce）后签发 HttpOnly 会话 Cookie（`airu_session`，SameSite=Lax，HTTPS 下 Secure）。
- 角色映射：`superuserGroups` → superuser，`adminGroups` → admin，`orgAdminGroups` → org_admin，否则 `defaultRole`（viewer/admin）；`orgClaim` 写入组织；`permissions` claim（字符串数组）可追加细粒度权限；`allowedDomains` 限制邮箱域名。`clientSecret` 支持静态加密落盘。多副本部署时请配置 `AIRU_CLUSTER_SECRET`（state HMAC 共享）或保证负载均衡粘性。

### LDAP / Active Directory 登录 `ldap`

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

纯标准库 LDAP v3 客户端（无外部依赖）：服务账号（或匿名）绑定 → 按 `userFilter` 搜索用户 DN（支持 `(attr=value)`、`(&...)`、`(|...)`、`(!...)`、`(attr=*)`）→ 使用用户 DN + 密码绑定验证身份 → 读取 `groupAttribute` 与 `orgAttribute` 映射角色/组织。与本地账号共用 `/api/auth/login`（密码登录失败后回退 LDAP，返回统一错误避免枚举）；LDAP 登录后签发的会话为 `via: external`，不保存本地密码、不支持本地改密。`startTls` 用于 `ldap://` 升级 TLS；`ldaps://` 默认端口 636。

### 推理接口 JWT 鉴权 `jwtAuth`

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

开启后 `/v1/*` 的 `Authorization: Bearer <JWT>` 在不是网关 API Key 时按 JWT 校验（JWKS 或 `hmacSecret` 用于 HS 算法/本地测试，禁止 `alg=none`）；校验 iss/aud/exp/nbf、可选 `allowedGroups`；`userClaim` 作为用户名，`models` claim 与 `allowedModels` 交集作为模型白名单（为空或无交集返回 403 `model_not_allowed`），`team`/`org` 用于团队/组织预算与路由规则。JWT 身份以 `jwt:<username>` 计入账本/用量；默认同样不会把客户端 Bearer JWT 转发给上游（`apiKeys.forwardClientKey=true` 才透传）。

- **JWKS 轮换与缓存**：启动时预取 JWKS，此后按 `jwksRefreshSec`（30–86400 秒，默认 300）后台刷新；遇到未知 `kid` 立即触发一次强制刷新（受节流保护），及时接纳 IdP 新签名密钥；刷新失败保留旧缓存继续验签。观测指标：`airu_jwt_jwks_keys`、`airu_jwt_jwks_fetches_total{result}`、`airu_jwt_jwks_last_success_timestamp_seconds`、`airu_jwt_verifications_total{result}`。

### 本地多用户、细粒度权限与 MFA

- 用户来源：内置 `admin`/`superuser`、`config.json` `auth.users`（静态本地用户，密码静态加密）、以及通过管理 API 持久化到 `auth-state.json` 的本地用户。
- 角色：`viewer`（只读）、`admin`（基础配置与运营）、`org_admin`（租户管理员：绑定 `org`，仅管理本组织 API Key/账单/报表/审计/租户配置，不可修改全局配置或用户）、`superuser`。
- 细粒度权限（`auth.users[].permissions` 或 `POST /api/users` 的 `permissions`）：`config:read`、`config:write`、`keys:manage`、`audit:read`、`billing:read`、`reports:manage`、`tenant:manage`、`users:manage`、`super:manage`、`cache:manage`（或 `*`）；在角色默认权限上叠加。绑定组织的用户/`org_admin` 永远不能获得 `config:write`、`users:manage`、`super:manage` 全局权限；API Key 列表/创建/轮换/撤销、账单导出、审计查询与租户配置会自动按组织隔离（`tenant:manage` 仅允许操作本组织资源）。
- MFA（TOTP，RFC 6238，SHA1/6 位/30 秒，±1 步窗口且防重放）：`POST /api/auth/mfa/setup` 获取密钥与 `otpauth://` URI → `POST /api/auth/mfa/enable` 提交验证码启用并一次性返回 8 个恢复码 → 之后 `/api/auth/login` 需额外提交 `mfaCode`（6 位动态码或一次性恢复码；缺少返回 401 `code: mfa_required`）；`POST /api/auth/mfa/disable` 需密码 + 动态码/恢复码；管理员可通过 `POST /api/users/{username}/mfa/reset` 重置。MFA 密钥已启用静态加密时密文保存于 `auth-state.json`。

### 强制 MFA 策略 `mfaPolicy`

```json
{ "mfaPolicy": { "enforce": true, "roles": ["admin", "superuser", "org_admin"] } }
```

- `enforce: true` 时，登录身份的角色（本地用户、内置账号）命中 `roles` 且尚未绑定 MFA：登录仍返回会话，但响应带 `mfaEnrollmentRequired: true`，在完成绑定前仅允许访问 `/api/auth/*` 及只读的 `/api/config`、`/api/overview`、`/api/logs`，其余管理 API 返回 403 `code: mfa_enrollment_required`。
- 强制期间禁止通过 `POST /api/auth/mfa/disable` 或用户更新关闭 MFA；管理员仍可通过 `POST /api/users/{username}/mfa/reset` 重置（重置后用户下次登录重新触发强制绑定）。
- 仅对本地/内置账号生效；OIDC/LDAP 等外部身份由 IdP 侧 MFA 策略保证。静态管理令牌（`AIRU_ADMIN_TOKEN`）与反向代理 Header SSO 不受该策略限制。
- `mfaPolicy` 属于超级用户级配置：普通管理员保存配置时服务端会保留当前策略，且 `/api/config` 对管理员隐藏该字段。

### 多会话管理与会话元数据

- 会话（本地登录、OIDC/LDAP 登录、签名会话 Token）在 `auth-state.json` 中记录 `jti`、签发时间、过期时间、客户端 IP、User-Agent、`mfaEnrollRequired` 等元数据；无状态签名 Token 在首次认证时补登记。
- `GET /api/auth/sessions`：列出当前用户会话（`id/jti`、当前会话标记、IP、User-Agent、时间）；`DELETE /api/auth/sessions/{id}`（或 `POST /api/auth/sessions/{id}/revoke`）撤销指定会话；`POST /api/auth/sessions/revoke-others` 撤销除当前会话外的所有会话。撤销会记录审计并通过集群通道广播 JTI（配置 `cluster` / 共享密钥时对等副本同步失效）。

### 用户管理 API（需要 `users:manage`）

- `GET /api/users`：列出用户（含内置、角色、组织、权限、MFA/禁用状态，不返回哈希/密码/密钥）
- `POST /api/users`：创建本地用户 `{username,password,role,org?,permissions?,disabled?}`
- `PUT /api/users/{username}`：更新角色/组织/权限/密码/禁用状态（内置账号仅可通过 MFA 重置/自助改密）
- `DELETE /api/users/{username}`：删除本地用户（内置账号禁止删除）
- `POST /api/users/{username}/mfa/reset`：重置目标用户 MFA

## 分布式共享状态 `distributed`

多副本部署时把限流、配额与花费预算从副本本地状态改为 Redis 共享（纯标准库 RESP）：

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

| 字段 | 默认 | 说明 |
|---|---|---|
| `enabled` / `backend` | false / `redis` | 启用 Redis 共享状态；`backend` 仅 `redis` |
| `redisAddr` / `redisAddrs` / `redisCluster` | `""` / `[]` / false | 单机地址 / Cluster 种子节点列表 / 启用 Cluster 重定向（`redisDb` 必须为 0） |
| `redisSentinelAddrs` / `redisMasterName` | `[]` / `""` | Sentinel 主节点发现（非空时 `redisMasterName` 必填；主节点故障自动重新解析） |
| `redisPassword` / `redisDb` | `""` / 0 | 认证密码（支持静态加密落盘）/ DB（Cluster 模式必须 0） |
| `redisTls` / `redisTlsCaFile` / `redisTlsSkipVerify` / `redisTlsServerName` | false | TLS 1.2+ 与自定义 CA/ServerName；`redisTlsSkipVerify=true` 需要 `redisTls=true`，只用于测试/受信网络 |
| `keyPrefix` / `timeoutMs` / `failOpen` / `leaseTtlSec` | `airu:` / 1500 / true / 3600 | 键前缀、Redis 超时（100–30000 ms）、Redis 不可用时是否放行、并发租约 TTL（30–86400s） |

- 启用后 `rateLimit` 的 RPM/TPM、每 Key/全局的日/月请求与 Token 配额、`concurrencyPerKey/concurrencyGlobal` 在 Redis 中以原子 `INCRBY/SET NX EX` 计数（并发为带租约 TTL 的近似计数，进程异常退出后自动衰减）；预算（每 Key 累计/日/月、团队日/月、组织日/月）通过 Redis `INCRBYFLOAT` 累计并跨副本共享，花费由上游返回的 usage 与分项单价计算；组织级限流同样共享计数。
- **共享元数据存储**（同一 Redis）：用量账本（月度 + 90 天小时明细哈希）、API Key 用量统计（`keystats:<keyId>`）、会话元数据与撤销（`auth:session/jti/usessions`）、审计日志（列表 + 全局哈希链 + 分布式锁）、报表索引/会话采样/按节点历史采样、控制面快照（`cluster:snapshot`）。Redis 不可用时账本/审计/报表/会话回退本地或 fail-open，并递增 `airu_distributed_errors_total`；详见 [HA.md](HA.md)。
- `redisPassword` 支持静态加密落盘；`failOpen: true` 在 Redis 不可用时放行（本地状态不兜底），`false` 返回 503 `distributed_unavailable`。`leaseTtlSec` 为分布式并发计数租约（默认 3600s）。
- 边界：动态连接池队列/自动扩缩容、调度器运行态、采集器缓存和各副本正在录制中的报表仍为副本本地；配置冲突合并仍为 last-write-wins；Redis 本身请启用认证 + TLS/受信网络（共享存储含审计/账本/会话 IP/配置快照等敏感数据）。

## 计费账本、发票对账与外部计费对接 `billing`

```json
{
  "billing": {
    "currency": "USD", "ledgerEnabled": true, "ledgerMaxMonths": 24, "taxRatePercent": 0, "invoicePrefix": "INV",
    "webhook": { "enabled": false, "url": "", "secret": "", "headers": {}, "timeoutMs": 3000, "autoPush": true }
  }
}
```

- **分项用量账本**：每个带身份（网关 API Key 或 JWT）的请求同时记录到 `<dataDir>/usage-ledger.json`：月度聚合（按 月份/Key/模型/团队）与小时明细（按 小时/Key/模型/团队，保留 90 天，用于按小时/日/月查询），包含请求数、prompt/completion/cached/audio token、图片数、输入/缓存/音频/图片分项成本、估算请求数（上游未返回 usage 时）。prompt tokens 优先采用上游实际 usage，缺失时用网关估算。账本文件为 v2 格式（`monthly` + `hourly`），自动兼容读取旧版 v1 账本；月度聚合保留月数由 `ledgerMaxMonths` 控制（1–120，默认 24）。
- **用量明细查询**：`GET /api/billing/usage?granularity=hour|day|month&from=&to=&org=&team=&model=&keyId=&format=json|csv` 返回按所选粒度分桶的明细（小时/日桶按网关进程本地时区边界，取所选范围重叠的桶；`from`/`to` 支持 Unix 毫秒、RFC3339、`YYYY-MM-DD`、`YYYY-MM`）；权限与发票一致，租户管理员自动限定本组织。
- **发票**：`GET /api/billing/invoice?month=YYYY-MM&format=json|csv|html` 生成月度发票草稿（`subtotal` + `taxRatePercent` 税额 = `total`）；`POST /api/billing/invoices/close` `{month, push?}` 结算并归档到 `<dataDir>/invoices/<id>.json`（幂等，`alreadyClosed`）；`GET /api/billing/invoices` 列出已结算发票与有数据月份。租户管理员（绑定 `org`）只能看到/结算本组织发票。
- **实际用量对账**：`POST /api/billing/reconcile` 提交外部账单 `{provider, month, items:[{keyId|keyName, model?, requests, promptTokens, completionTokens, cachedTokens, costUsd}]}`，返回逐 Key/模型本地 vs 实际差异（`diffRequests/diffTokens/diffCachedTokens/diffCostUsd`）与总计，报告保存到 `<dataDir>/billing-reconciliations.json`（保留最近 50 份，`GET /api/billing/reconcile` 查询）。
- **外部计费 Webhook**：`billing.webhook` 在发票结算（`autoPush: true`）或 `POST /api/billing/sync` `{month}` 时 `POST` 发票 JSON；自动附带 `X-Airu-Event: invoice.closed|invoice.sync`，配置 `secret` 时附带 `X-Airu-Signature: sha256=<HMAC-SHA256(body)>`。`webhook.secret` 与 `headers` 值支持静态加密落盘。权限：上述接口需要 `billing:read`。

## 环境变量

| 环境变量 | 说明 |
|---|---|
| `AIRU_PORT` / `AIRU_HOST` | 监听端口/地址 |
| `AIRU_DATA_DIR` / `AIRU_CONFIG` | 数据目录 / 配置文件路径 |
| `AIRU_ADMIN_USER` / `AIRU_ADMIN_PASSWORD` | 管理员登录凭据（优先于 config auth） |
| `AIRU_SUPER_USER` / `AIRU_SUPER_PASSWORD` | 超级用户登录凭据 |
| `AIRU_ADMIN_TOKEN` | 兼容旧客户端的管理 API Bearer Token（超级用户） |
| `AIRU_SESSION_TTL_MS` | 会话有效期（默认 24h，60000–30d） |
| `AIRU_CLUSTER_SECRET` | 集群控制面同步共享密钥（启用 cluster 时必填，实验性） |
| `AIRU_SUPERVISED` | 内部 daemon 标记 |
| `AIRU_MASTER_KEY` | 静态加密 `local` 模式主密钥（32 字节，base64 或 64 位 hex，如 `openssl rand -base64 32`） |
| `AIRU_MASTER_KEY_PREVIOUS` | 轮换期间的旧主密钥列表（逗号/换行分隔，仅用于解密旧密文；`--rekey` 后用当前主密钥重写） |
| `VAULT_ADDR` / `AIRU_VAULT_ADDR` | Vault 地址（`encryption.keySource=vault/vault-transit` 且未在配置中指定 `vaultAddr` 时使用） |
| `AIRU_VAULT_TOKEN` / `VAULT_TOKEN` | Vault Token（仅从环境变量读取） |
| `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` / `AWS_SESSION_TOKEN` | AWS KMS 调用凭据（`keySource=aws-kms`） |
| `AWS_REGION` / `AWS_DEFAULT_REGION` | AWS KMS 区域（配置 `awsRegion` 为空时使用） |
