# Airu

**Airu**（AI Routing Unit）—— 面向 OpenAI 兼容推理服务的轻量级 LLM 网关，专注于队列与 KV 感知路由、连接池和按 Token 治理。支持 vLLM、SGLang、TGI、Ollama、llama.cpp 及各类 OpenAI 兼容 API。

[English](README.md) | 简体中文

Airu 位于 **OpenAI 兼容推理服务** 之前，把实例实时指标转化为“选路 + 放行 + 背压”闭环：指标感知负载均衡、自适应并发与 FIFO 排队、按机器数自动缩放、会话亲和、API Key 与按 Token 治理、可观测性、审计日志和多副本控制面同步。**单个 Go 静态二进制，零外部依赖，内嵌管理控制台。**

[![Go](https://img.shields.io/badge/Go-1.23%2B-00ADD8.svg)](https://go.dev/)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)
[![Platform](https://img.shields.io/badge/platform-linux%20arm64%20%7C%20x86__64%20%7C%20windows-lightgrey.svg)](#构建)

---

## 为什么是 Airu

普通反向代理只会在“轮询 / 最少连接”之间做选择，无法感知推理实例内部发生了什么。Airu 把推理引擎与加速卡的实时信号（可选）接入了**选路 + 放行 + 背压**闭环——即使上游不暴露任何指标，也可以作为纯 OpenAI 兼容代理 + 动态连接池 + 限流/Key 管理网关运行：

- **知道每个实例现在能不能吃下请求**：读取 `running`、`waiting`、KV Cache、加速卡利用率、HBM/显存、温度、在途 Token；
- **动态并发 + 排队**：实例不健康时自动收紧并发，超出的请求按 FIFO 排队，而不是立刻 503；
- **按机器维度自动缩放**：8 台机器与 4 台机器实例的并发/排队/排队过载阈值自动按机器数缩放，不再“一刀切”；
- **引擎排队过载暂缓放行**：引擎 `waiting` 指标（vLLM 等）超过“每台阈值 × 机器数”即判定过载，调度避开并把并发降到安全水位，回落后自动恢复；
- **面向 LLM 的流量治理**：SSE 流式透传、首字节前重试、会话亲和、多模型多监听端口、模型名改写、VIP 优先与普通容量保底；
- **开箱即用的可观测与安全**：`/metrics`、OpenTelemetry OTLP Trace、审计日志、统一 API Key 管理、三级权限；
- **单二进制、零依赖**：不需要 Redis / MySQL / MQ / Kubernetes（K8s 可选），适合私有化、裸机、边缘与离线环境。

> 定位说明：Airu 专注于 **OpenAI 兼容推理服务的调度与背压**，不绑定任何模型或厂商，也不是多厂商 SaaS API 聚合平台；所有 API Key、配额与观测能力都围绕“让推理服务稳定跑满”设计。
> 指标采集是可选增强：vLLM 直连 `/metrics` 与 vLLM Prometheus 模板开箱即用；SGLang/TGI/Ollama/OpenAI 兼容后端可只用代理、限流、动态池、API Key 与观测能力，或通过自定义 PromQL 模板接入自有指标。

---

## 控制台预览

![运行看板](docs/screenshots/dashboard.png)

| 在线调试 | 分类调度设置 |
|---|---|
| ![在线调试](docs/screenshots/playground.png) | ![调度设置](docs/screenshots/settings.png) |

![用量与账单](docs/screenshots/billing.png)

动态演示：`docs/screenshots/tour.gif`。可直接运行 `./scripts/demo.sh` 或 Docker Compose 本地体验，详见 [本地演示](docs/zh/DEMO.md)。

---

## 架构图

![Airu 架构图](docs/zh/architecture.png)

> 静态架构图：`docs/zh/architecture.png`（矢量源文件：[docs/zh/architecture.svg](docs/zh/architecture.svg)）。下方为 Mermaid 源码版（支持 Mermaid 的渲染器可直接显示）：

```mermaid
flowchart LR
    subgraph Clients["客户端 / SDK / 业务系统"]
        C1["OpenAI SDK / curl"]
        C2["内部应用 / Agent / 多轮对话"]
    end

    subgraph Gateway["Airu 单二进制（Go）"]
        direction TB
        L1["多监听端口 /v1/*<br/>按模型端口隔离"]
        L2["管理 API & 内嵌看板<br/>/api/* · /metrics · /healthz"]
        AUTH["Auth & RBAC<br/>访客只读 / 管理员 / 超级用户<br/>签名会话（集群模式）"]
        KEYS["API Key 管理<br/>SHA-256 哈希 · 过期 · 撤销"]
        POL["入口策略<br/>限流 RPM/TPM/并发/日月配额<br/>IP 屏蔽 · 低优先级 IP · VIP"]
        AFF["SSE 透传 / 会话亲和<br/>首字节前失败重试"]
        SCHED["指标感知调度器<br/>负载分（KV/waiting/running/NPU/HBM/Temp/Tokens）"]
        POOL["动态连接池<br/>按机器数缩放 · 自适应并发 · FIFO 排队<br/>vLLM waiting 过载暂缓放行"]
        OBS["可观测性<br/>/metrics · OTLP Trace · 审计 JSONL"]
        SYNC["集群控制面同步<br/>HMAC 签名点对点复制"]
    end

    subgraph Collect["指标采集层"]
        DIR["直连 /metrics（vLLM 等引擎，可选）"]
        PROM["Prometheus<br/>自定义 PromQL 模板（加速卡 / 引擎指标）"]
        COL["Collector<br/>1s 采集 · 负载归一化 · 机器数解析"]
    end

    subgraph Upstreams["推理实例（每个实例可含多台机器）"]
        U1["OpenAI 兼容实例 A<br/>8 台机器 · 每台 8 并发 → 64"]
        U2["OpenAI 兼容实例 B<br/>4 台机器 · 每台 8 并发 → 32"]
        U3["OpenAI 兼容实例 C<br/>单机"]
    end

    subgraph Peers["同集群其它 Airu 副本"]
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

### 请求生命周期（简图）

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

更详细的数据面/控制面、调度公式、动态连接池状态机与集群同步协议见 [docs/zh/ARCHITECTURE.md](docs/zh/ARCHITECTURE.md)。

---

## 核心特性

### 1. 指标感知的智能调度与动态背压

- 综合负载分（启用指标采集时）：`KV Cache`、引擎 `waiting`、`running`、加速卡利用率、HBM/显存、温度、在途 Token 加权计算；纯 OpenAI 兼容后端无指标时自动回退到网关本地在途 Token/轮询；
- 实例过载/冷却自动避开；首字节前失败自动重试并切到下一候选实例；
- 动态连接池：每个实例有效并发 = `min(adaptiveLimit, healthCap, max)`，压力越大上限越低；
- 失败自适应：上游失败/超时按系数下调并发，按时间步进恢复；
- FIFO 排队 + `queueTimeoutMs` + `maxQueue`；支持按模型覆盖 `models[].maxQueue`；
- **按机器维度**（默认开启）：并发/排队/过载阈值、vLLM `waiting` / `running` 满值与在途 Token 容量均按每台机器口径 × 实例机器数自动缩放；机器数来自 `upstreams[].machineCount` 或 `monitor.npuTarget` 去重主机数；
- vLLM `waiting` 超过 `scheduler.thresholds.waiting × 机器数` 时暂缓放行（降到 `overloadConcurrency × 机器数`），回落后自动恢复；
- **推理感知调度增强**：网关动态池队列深度纳入负载分（`weights.queue`）、引擎前缀缓存命中率纳入负载分（`weights.prefixCache`）、可选软前缀缓存亲和路由（按提示词前缀哈希优先复用缓存实例，过载/冷却自动让位，`scheduler.prefixCache`）；按模型支持 `maxConcurrency` / `requestTimeoutMs` / `idleTimeoutMs` 策略；
- VIP 优先 + 普通容量保底；低优先级 IP 靠后排队；过载/冷却时仍保留安全吞吐。

### 2. LLM 流量治理

- 多模型 ↔ 多上游实例路由：同模型多副本、同实例多模型、模型别名（`aliases` 解析 + 上游模型名改写 `upstreamModel`）；
- OpenAI 兼容端点：`/v1/chat/completions`、`/v1/completions`、`/v1/embeddings`、`/v1/responses` 及其他 `/v1/*` 通用透传；`/v1/models` 与 `/v1/models/{id}` 本地响应；
- Anthropic Messages API 兼容：`POST /v1/messages` 与 `/v1/messages/count_tokens` 接受 Claude SDK / Claude Code 请求（`x-api-key` 或 Bearer），把 system、文本/图片/`tool_use`/`tool_result` 内容块、tools/tool_choice、stop_sequences 及流式 SSE 事件转换为 OpenAI 兼容 `/v1/chat/completions` 上游请求/响应，并返回 Anthropic 格式响应与错误；带 `anthropic-version` 访问 `GET /v1/models` 时也返回 Anthropic 格式；
- 按模型配置监听端口（`listeners`），主端口可只保留管理面；
- SSE 逐块透传、首字延迟（TTFT）统计、客户端断开立即取消上游；
- 会话亲和（请求头 / 请求体字段 / 内容指纹，LRU + TTL），过载/冷却自动回退改绑；
- 限流限额：RPM、TPM、并发、单请求输入/输出 Token 上限、按天/按月请求与 Token 配额（落盘持久化）；
- **每 Key 策略**：模型白名单、每 Key 配额覆盖、生命周期花费预算（按模型单价估算 `budgetUsd`）、用量/Token/花费统计、密钥轮换（旧 Key 立即失效）；
- **可选内存响应缓存**（`cache`，默认关闭）：非流式 JSON 精确匹配缓存，租户隔离、TTL + LRU，命中不计上游费用；
- **可选 CORS**（`cors`，默认关闭）：浏览器直连调用；
- 上游兼容：静态密钥自定义 `apiKeyHeader/apiKeyPrefix`、Azure 风格 `query` 参数（如 `api-version`）、OAuth2 `client_credentials`（令牌缓存）、AWS SigV4 签名、mTLS 客户端证书 / 自定义 CA、按网关 Key 映射多租户上游凭据；
- **降级与请求策略**：`models[].fallbackModels` 跨模型降级链（主模型首字节前失败按顺序切换）；`defaultParams/overrideParams/removeParams` 参数默认值/强制覆盖/移除；`routeRules` 按 Header/API Key 名称·ID·团队路由到指定上游子集；
- **护栏与外部策略钩子**：内置 PII 脱敏（邮箱/手机/证件/卡号）、提示词注入检测、自定义拦截正则、提示词长度上限；`hooks.preRequest/postResponse` 外部 HTTP 策略回调（allow/block/rewrite，fail-open/closed），可对接外部审核/鉴权/内容策略；
- **缓存扩展**：规范化 JSON 缓存键 + `ignoreFields`、可选 SSE 流式缓存、磁盘持久化（`cache.json`）、Redis 共享缓存（RESP `GET/SET PX`），缓存命中不计费；
- **团队与预算/账单**：API Key `team` 分组、团队日/月预算、每 Key 累计/日/月预算、账单 CSV/JSON 导出；
- IP 段屏蔽（静默断连）、低优先级 IP 段；VIP token 优先放行且不占普通额度。

### 3. 统一 API Key 管理

- 网关签发 `airu_...` API Key，服务端只保存 SHA-256 哈希与前后缀；
- 支持名称、备注、过期时间、撤销；Key 明文只在创建时返回一次；
- `apiKeys.requireForInference: true` 时 `/v1/*` 必须携带有效 Key（`Authorization: Bearer` 或 `x-api-key`）；
- 网关签发的 Key **默认不转发给上游**（避免密钥泄露到上游日志）；如上游确实需要透传客户端凭据，可设置 `apiKeys.forwardClientKey: true`；
- **忙闲时模型权限**：自定义每周循环的忙时/闲时时段（`timeSchedule`，支持时区、忙时或闲时定义方式与跨午夜时段），为每个 Key 配置**全时段模型**（`models`）与**仅闲时模型**（`offPeakModels`）：忙时调用仅闲时模型返回 403 `model_offpeak_only` 且在 `/v1/models` 中隐藏，闲时自动可用；也支持只配置仅闲时模型的 Key；
- 看板内置 **API Keys** 页面：可创建/编辑/轮换/撤销 Key、配置全时段与仅闲时模型列表、查看使用统计/花费/即将过期提醒与当前忙闲状态，并一键开关「强制校验」与「向 API 上游转发客户端 Key」；对应接口 `GET/POST /api/keys`、`PUT /api/keys/{id}`、`POST /api/keys/settings`、`POST /api/keys/{id}/rotate`、`POST /api/keys/{id}/revoke`、`DELETE /api/keys/{id}`。

### 4. 开箱即用的可观测性

- **Prometheus `/metrics`**：推理请求计数/耗时/TTFT 直方图、上游健康/负载分/在途/连接池、限流拦截、连接池失败、配置版本/热更新次数、管理面 HTTP 请求、Go runtime（goroutine/内存/GC）、每 Key 用量与花费、缓存命中、API Key 即将过期等；
- **OpenTelemetry Trace**：生成/透传 W3C `traceparent`，通过 OTLP/HTTP JSON 导出推理请求 span（标准库实现，无 SDK 依赖）；支持自定义 headers、自定义 CA / 跳过校验、超时、批量大小、刷新间隔、队列上限与失败退避重试；
- 可选 `observability.pprofEnabled` 暴露需管理员认证的 goroutine/heap/CPU profile；审计日志带 SHA-256 哈希链与 `GET /api/audit/verify` 校验，并支持外部外发（`observability.audit.ship`：Webhook 或 Syslog RFC5424 UDP/TCP，异步缓冲不阻塞请求，`airu_audit_ship_total{result}` 指标）；默认安全响应头（CSP / nosniff / X-Frame-Options / Referrer-Policy / Permissions-Policy）；
- **静态加密**：可选 `encryption` 对 `config.json` 与 `api-keys.json` 敏感字段做字段级加密（本地 AES-256-GCM / Vault KV / Vault Transit / AWS KMS，纯标准库实现）；主密钥只从环境变量或 0600 密钥文件读取，支持旧密钥环多密钥解密与 `--rekey` 一键轮换；配置支持 `${ENV:NAME}` / `${FILE:path}` 密钥引用；密钥缺失/错误时 fail-closed 拒绝启动；
- **身份与多租户**：原生 OIDC（授权码 + PKCE + JWKS 校验）、LDAP/AD、推理接口 JWT 鉴权（`jwtAuth`，JWKS 定时刷新/轮换强制刷新与指标）、TOTP MFA + 恢复码、强制 MFA 策略 `mfaPolicy`、多会话管理与远程撤销、本地多用户与细粒度权限（`config:read/write`、`keys:manage`、`audit:read`、`billing:read`、`reports:manage`、`tenant:manage`、`users:manage`、`super:manage`、`cache:manage`）、组织/团队/组织级预算与限流、模型/上游/路由/审计租户隔离及租户配置 API `/api/tenant/config`；
- **分布式与路由智能**：`distributed` 基于 Redis 跨副本共享限流/配额/预算（fail-open/closed 可配，支持单机 / Sentinel / Cluster / TLS），并共享用量账本、审计链、API Key 统计、会话元数据、报表与控制面快照，内置 Redis 租约选主（leader election）；金丝雀粘性分流（按用户/租户/Key/团队/组织/IP/Header，并保留按请求随机）、语义/复杂度成本路由 `costRouting`、延迟/成本感知调度与延迟 SLO 自动权重、错误率离群摘除、同请求对冲 `hedging`（非流式）、跨区域故障切换 `regions`、每上游独立 RPM/TPM/并发限制与超时；
- **缓存与内容安全**：语义缓存（本地哈希向量或 OpenAI 兼容 embedding 接口，支持多 embedding 提供方容错与 rerank 重排）、相同非流式请求 singleflight 防击穿、按模型 TTL（`models[].cacheTtlMs`）、磁盘/Redis 缓存静态加密（`cache.encrypt`）、按模型/Key/组织失效缓存、Redis 缓存支持 Sentinel/Cluster/TLS、异构上游模型默认禁缓存、可插拔外部审核提供方 `guardrails.moderation`；
- **模型自动探知**：`modelDiscovery` 周期探测上游 `/v1/models`，自动并入 `/v1/models` 并可自动路由未声明模型（保留组织隔离，支持手动刷新 `POST /api/models/discover` 与 Prometheus 指标）；
- **计费与对账**：缓存/音频/图片分项定价、月度聚合 + 90 天小时明细用量账本、`/api/billing/usage` 按小时/日/月查询（JSON/CSV）、JSON/CSV/HTML 发票与结算归档、外部账单对账、带 HMAC 签名的计费 Webhook；
- **审计日志**：登录/改密/配置变更/API Key 创建·轮换·撤销/数据源与上游测试/报表开始·停止·历史生成·删除/集群同步等操作写入 `<dataDir>/audit.jsonl`（自动轮转）并可在看板 **审计日志** 页面查询；
- 实时日志（完整时间 + 客户端 IP + 模型 + 上游 + 重试/连接池/限流事件）；控制台支持 `text` / `json` 格式、日志级别过滤；访问日志可独立到 `access.jsonl`（`logging.accessLog=false` + `logging.accessFile`，50MB 轮转）；
- 高峰运行报表：手动开始/停止、历史区间补生成、CSV/JSON/独立 HTML 导出；
- 看板默认英文，支持切换简体中文（右上角 `中/EN` 按钮或 `?lang=zh`；`?lang=en` 强制英文）：所有页面、表单/弹窗、设置卡片、校验提示与 toast、空状态、登录页以及路由/重试/完成/系统/配置/模型发现/熔断/连接池等常见实时日志均由客户端提供英文翻译（服务端自由文本错误信息可能保留中文）。
- **控制台布局与运维页面**：侧边栏分组导航（观测 / 调试 / 路由 / 访问与计费 / 安全 / 系统）；在线 **调试 Playground** 支持流式/非流式 `/v1/chat/completions` 测试；**用量与账单** 支持按小时/日/月查询与 CSV 导出、发票查看/JSON·CSV·HTML 导出、结算归档、Webhook 推送与外部对账；**租户配置** 页面供组织管理员自助编辑本组织模型/实例 JSON、组织预算与限流；响应缓存失效弹窗与模型发现立即刷新；设置页拆分为 7 个分类并补齐身份认证（OIDC/LDAP/JWT/反向代理 SSO）、静态加密/安全响应头/CORS、Tracing 与审计外发、策略钩子/护栏/内容审核、计费 Webhook、集群同步/选主与团队（teams）编辑；无障碍改进（跳转主内容链接、landmark、弹窗焦点陷阱与恢复、控件标签）。

### 5. 安全与多用户

- 三级权限：访客只读（看板/日志/报表/脱敏配置）、管理员（基础配置）、超级用户（限流/屏蔽/VIP 等高级策略）；
- 可选受信任反向代理 Header SSO（`sso`，配合 oauth2-proxy/Authentik/Authelia 提供 OIDC/LDAP/MFA），仅信任 `trustedProxies` 来源；
- 首次启动未配置密码时**自动生成强随机管理员/超级用户密码**，以 PBKDF2-HMAC-SHA256（600,000 次迭代）哈希保存到 `auth-state.json`，仅打印一次并写入 `INITIAL_CREDENTIALS.txt`（0600），请首次登录后立即修改并删除该文件；
- 四要素密码策略（长度 8–128，大小写字母 + 数字 + 特殊字符，禁止空白/控制字符）；登录后在线修改密码；
- 登录暴力破解防护：同 IP + 账号 10 分钟内失败 5 次或同 IP 失败 20 次，临时锁定 5 分钟并返回 `429` + `Retry-After`；
- 配置原子保存 + `.bak` 备份 + 校验失败回滚；所有敏感配置（数据源/上游凭据、`auth` 密码）按角色脱敏。

### 6. 多副本 / HA 控制面（可选，实验性）

> 集群控制面同步标记为**实验性**：启用 `distributed.enabled`（Redis）后，限流/配额/预算、用量账本、审计哈希链、API Key 统计、会话元数据、报表数据与控制面快照跨副本共享；动态连接池计数、调度器状态、采集器指标缓存、会话亲和、前缀缓存表、内存响应缓存与正在录制中的高峰报表采样仍属于各副本本地状态。控制面快照合并仍为 last-write-wins，peer 间快照仅做 HMAC 签名、不做加密，请仅在私网或 TLS 内使用。单机生产部署无需开启。

- `cluster.enabled: true` + 共享 `AIRU_CLUSTER_SECRET`：副本之间通过 HMAC-SHA256 签名的内部接口同步**配置、API Key、auth-state**；
- 集群模式下登录会话改为 **HMAC 无状态签名令牌**：任意副本可验证，改密后旧令牌自动失效，登出撤销会广播到所有副本；
- 推理流量天然 active-active；控制面变更 last-write-wins，周期从 peer 拉取；
- 详见 [docs/zh/HA.md](docs/zh/HA.md)（含 TLS/私网部署建议与各副本本地计数说明）。

### 7. 极简交付与部署

- **Go 1.23+ 纯标准库**，单静态二进制，交叉编译 Linux ARM64 / x86_64 / Windows；
- 内嵌单页管理控制台（HTML/CSS/JS embed 进二进制，无 Node 构建/运行时依赖）；
- 一个 `config.json`，无需外部数据库/缓存/消息队列；
- 提供 Dockerfile、docker-compose、systemd unit、Helm Chart、GitHub Actions CI（含多架构 Docker 构建与容器冒烟、Helm lint/template、golangci-lint、govulncheck、发布签名与 SBOM）；
- 内置 `airu --healthcheck` 健康探测（供容器 `HEALTHCHECK` / Kubernetes / 脚本使用，探测 `/healthz`）；`--backup/--restore` 数据目录备份恢复；
- **本地演示与文档站**：一条命令本地演示（`./scripts/demo.sh` 或 `docker compose -f deploy/demo/docker-compose.yml up --build`），内置纯标准库模拟 LLM 上游（`cmd/mockllm`）、预置模型/单价/缓存/团队与演示凭据（[docs/zh/DEMO.md](docs/zh/DEMO.md)）；静态文档站生成器 `cmd/docsite` 支持客户端全文搜索（`go run ./cmd/docsite -out site`）并附带 GitHub Pages 工作流；
- **轻量高性能低消耗**：可选功能（Tracing / 缓存 / CORS / 强制 API Key）默认关闭或惰性，无请求时仅看门狗/采集器/报表按配置周期运行；本地回环 mock 压测代理层延迟亚毫秒级，详见 [docs/zh/BENCHMARK.md](docs/zh/BENCHMARK.md)。

---

## 快速开始

> 第一次使用？推荐先读 [快速开始指南](docs/zh/QUICKSTART.md)（演示、接入第一个上游、发送请求与开启 API Key），完整控制台操作见 [用户手册](docs/zh/USER_GUIDE.md)。

### 构建

```bash
# 需要 Go 1.23+
go build -o airu .
./airu --version
```

交叉编译示例：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o dist/airu-linux-arm64 .
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o dist/airu-linux-amd64 .
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o dist/airu.exe .
```

### 运行（最小配置）

```bash
mkdir -p ./data
cp configs/minimal.json ./data/config.json
./airu --config ./data/config.json --data-dir ./data --port 8080
```

首次启动且未通过 `AIRU_ADMIN_PASSWORD` / `AIRU_SUPER_PASSWORD` / `--admin-password` / `config.json auth` 配置密码时，日志会打印一次随机生成的管理员与超级用户密码，并写入 `<dataDir>/INITIAL_CREDENTIALS.txt`。

```bash
# 调用推理接口（确保 configs/minimal.json 中的上游地址可访问）
curl http://127.0.0.1:8080/v1/models
curl http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"chat-model","messages":[{"role":"user","content":"hello"}]}'

# 打开控制台
open http://127.0.0.1:8080/     # 或浏览器访问
```

完整示例配置见 [configs/airu.example.json](configs/airu.example.json)。

### 启用 API Key 强制校验

1. 登录控制台 → **API Keys** → **创建 API Key**，保存明文 `airu_...`；
2. 在配置中设置 `"apiKeys": { "requireForInference": true }`（通过配置导入或 PUT `/api/config`）；
3. 客户端调用 `/v1/*` 时携带 `Authorization: Bearer airu_...` 或 `x-api-key: airu_...`。

### 启用可观测性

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

## 部署方式

| 方式 | 说明 | 文档 |
|---|---|---|
| 二进制 + systemd | 裸机 / 虚拟机 / 内网 ARM64 服务器推荐；支持 `--daemon` 内置守护 | [docs/zh/DEPLOYMENT.md](docs/zh/DEPLOYMENT.md) |
| Docker | 多阶段构建静态镜像，非 root 运行 | [Dockerfile](Dockerfile) · [docker-compose.yml](docker-compose.yml) |
| Kubernetes / Helm | Deployment + Service + ConfigMap + ServiceMonitor | [deploy/helm/airu](deploy/helm/airu) |

---

## 配置速览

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

字段完整说明见 [docs/zh/CONFIGURATION.md](docs/zh/CONFIGURATION.md)。

---

## 文档

**从这里开始**

- [快速开始指南](docs/zh/QUICKSTART.md)：构建、运行、第一个请求、API Key 与常见问题
- [用户手册](docs/zh/USER_GUIDE.md)：控制台详解、角色权限、路由、租户、账单与日常运维
- [本地演示](docs/zh/DEMO.md)：使用模拟上游一分钟体验控制台

**参考与运维**

- [架构详解](docs/zh/ARCHITECTURE.md) · [配置参考](docs/zh/CONFIGURATION.md) · [JSON Schema](docs/config.schema.json) · [配置兼容与迁移](docs/zh/CONFIG_MIGRATION.md)
- [HTTP API](docs/zh/API.md) · [OpenAPI 3.1 规范](docs/openapi.yaml)
- [部署指南](docs/zh/DEPLOYMENT.md) · [多副本与 HA 集群（实验性）](docs/zh/HA.md) · [可观测性](docs/zh/OBSERVABILITY.md) · [压测与性能说明](docs/zh/BENCHMARK.md)
- [Grafana 面板](deploy/grafana/airu-dashboard.json) · [Prometheus 告警规则](deploy/prometheus/airu-alerts.yml)

**项目与社区**

- [安全策略](SECURITY.zh.md)（[English](SECURITY.md)） · [支持](SUPPORT.md) · [贡献指南](CONTRIBUTING.md) · [变更日志](CHANGELOG.md)
- 英文文档：[README.md](README.md) · [docs/](docs/)
- 文档站：运行 `make docs-site`（或 `go run ./cmd/docsite -out site`）生成带全文搜索的静态文档站；推送后由 GitHub Pages workflow 发布。

---

## 测试与质量

```bash
go vet ./...
go test ./... -count=1
go test ./... -race -count=1   # 需要支持 -race 的平台
```

测试覆盖：配置规范化/校验/热更新与回滚、调度算法与按机器数缩放、动态连接池/排队/优先级/模型级排队、vLLM waiting 阈值暂缓放行、代理转发/SSE/重试/会话亲和、限流/配额/预算、IP 屏蔽/低优先级/VIP、角色权限/邀请/MFA/会话、OIDC/LDAP/JWT 身份、API Key 生命周期/强制校验/白名单/配额覆盖/轮换/用量持久化、缓存/语义缓存/护栏/审核/钩子、账本/发票/对账/计费 Webhook、审计哈希链与外发、Redis 分布式状态/集群同步/选主、HA 共享报表、静态加密（本地/Vault/KMS）、模型自动发现、OpenAPI 覆盖、文档站生成，以及配置/密码/Token 解析 fuzz 种子。压测工具见 `cmd/loadtest`；模拟上游见 `cmd/mockllm`。`TestBrowserUISmokeGo` 会在本机存在 Chrome/Chromium/Edge 时启动真实无头浏览器渲染内嵌看板与设置页、运行内置无障碍审计并断言中英文 UI 文案（可用 `AIRU_SKIP_BROWSER_TEST=1` 跳过，`AIRU_CHROME` 指定浏览器路径）。

---

## 项目结构

```text
airu/
├── main.go                     # CLI 入口：server / --daemon worker / --healthcheck / 版本帮助
├── cmd/
│   ├── loadtest/               # 内置压测工具
│   ├── mockllm/                # 纯标准库模拟 OpenAI 兼容上游（演示/测试）
│   └── docsite/                # 零依赖静态文档站与客户端全文搜索
├── internal/
│   ├── config/                 # 配置结构、默认值、规范化、校验、原子保存；机器数解析
│   ├── scheduler/              # 指标感知负载分与候选选择
│   ├── prom/                   # Prometheus 客户端、PromQL 模板、vLLM /metrics 解析（可选指标适配）
│   ├── logger/                 # 环形日志、stdout 彩色/时间戳、SSE 日志流
│   ├── stats/                  # 并发/QPS/TTFT 分位/模型统计
│   ├── jwtauth/                # 推理鉴权 OIDC Discovery/JWKS/JWT 校验
│   ├── secretbox/              # 本地 AES-256-GCM、Vault Transit 与 AWS KMS 静态加密
│   ├── util/                   # IP/CIDR 规则、URL、通用工具
│   └── app/
│       ├── gateway.go          # 生命周期、监听端口、配置热更新、内部路由
│       ├── proxy.go            # OpenAI 兼容代理、SSE、重试、动态池调用
│       ├── dynamicPool.go      # 动态连接池、FIFO 队列、优先级、按机器缩放
│       ├── collector.go        # 直连 + Prometheus 指标采集与聚合
│       ├── scheduler 适配/亲和/限流/配额/报表/看门狗
│       ├── auth*.go / apikeys.go / audit.go / metrics.go / tracing.go / cluster.go / loginGuard.go
│       ├── 计费账本/发票/对账、身份提供商（OIDC/LDAP/JWT/MFA）、模型发现、护栏、缓存、钩子
│       └── assets/             # 内嵌管理控制台（index.html / app.css / js/*.js 模块化源码，启动时拼接为 /assets/app.js）
├── configs/                    # 最小与完整示例配置
├── deploy/                     # systemd / Helm / Grafana / Prometheus / 演示 Compose
├── docs/                       # 快速开始、用户手册、架构、配置、API、可观测性、HA、部署（中英文）
├── scripts/                    # 本地演示脚本
├── Dockerfile / docker-compose.yml / Makefile
└── .github/workflows/          # CI / Release / 文档站
```

---

## License

Apache License 2.0，详见 [LICENSE](LICENSE)。
