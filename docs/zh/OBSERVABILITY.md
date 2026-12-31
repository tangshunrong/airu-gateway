# 可观测性

[English](../OBSERVABILITY.md) | 简体中文

## 1. Prometheus `/metrics`

默认启用：`observability.metricsEnabled=true`，路径 `/metrics`（可配置 `metricsPath`）。可开启 `metricsRequireAuth` 要求管理员/令牌。

主要指标：

| 指标 | 类型 | 说明 |
|---|---|---|
| `airu_build_info{service,version}` | gauge | 构建信息 |
| `airu_uptime_seconds` | gauge | 运行时间 |
| `airu_config_revision` | gauge | 当前配置版本 |
| `airu_inference_active_requests/streams/tokens` | gauge | 实时在途请求/流/预估 Token |
| `airu_inference_attempts_total` / `completed_total` / `success_total` / `errors_total` / `client_errors_total` / `client_aborts_total` / `retries_total` | gauge | 累计统计（过程内） |
| `airu_inference_requests_total{model,upstream,status,stream}` | counter | 完成请求维度计数 |
| `airu_inference_request_duration_seconds_*` | histogram | 请求耗时分布 |
| `airu_inference_ttft_seconds_*` | histogram | 首字延迟分布 |
| `airu_upstream_enabled/overloaded/cooling{upstream}` | gauge | 实例状态 |
| `airu_upstream_load_score{upstream}` | gauge | 当前调度负载分 |
| `airu_upstream_inflight_requests/tokens{upstream}` | gauge | 在途请求/Token |
| `airu_upstream_pool_active/limit/queued/machines{upstream}` | gauge | 动态连接池状态、排队深度与机器数（排队深度参与调度打分） |
| `airu_upstream_prefix_cache_hit_rate{upstream}` | gauge | vLLM 前缀缓存命中率（0–100，来自直连 `/metrics` 或 Prometheus `vllmPrefixCache` 查询） |
| `airu_model_concurrency_active/limit{model}` | gauge | 每模型当前在途请求数 / 配置的 `maxConcurrency` 上限（0=不限） |
| `airu_datasource_healthy{datasource}` | gauge | 数据源健康（有查询后出现） |
| `airu_rate_limited_total{code,scope}` | counter | 限流/配额/预算拦截（含 `budget_exceeded`） |
| `airu_pool_failures_total{code,upstream}` | counter | 连接池排队满/超时 |
| `airu_config_reloads_total{result}` | counter | 配置热更新成功/失败次数（success/failure） |
| `airu_http_requests_total{method,path,status}` | counter | 管理面/看板/静态资源 HTTP 请求（路径已归组，如 `/api/*`） |
| `airu_http_request_duration_seconds_*` | histogram | 上述非推理请求耗时分布 |
| `airu_go_goroutines` / `airu_go_memstats_*` / `airu_go_gc_*` | gauge/counter | Go runtime：goroutine、堆/系统内存、GC 次数与暂停时间、最近 GC 时间 |
| `airu_api_keys{state}` / `airu_api_keys_expiring_soon` | gauge | API Key 有效/撤销/过期数量与 7 天内即将过期数量 |
| `airu_api_key_requests_total{key_id,name}` / `errors_total` / `tokens_total` / `cost_usd_total` | counter | 每 Key 用量统计（请求、错误、Token、估算花费 USD） |
| `airu_api_key_active{key_id,name}` / `airu_api_key_expires_timestamp_seconds{key_id,name}` | gauge | 每 Key 是否有效与过期时间戳（0=永不过期） |
| `airu_cache_hits_total` / `misses_total` / `entries` | counter/gauge | 响应缓存命中/未命中/当前条目数（`cache.enabled=true` 时产生） |
| `airu_cache_semantic_hits_total` / `semantic_stores_total` / `semantic_errors_total` / `semantic_entries` | counter/gauge | 语义缓存命中/索引写入/embedding 错误/当前语义索引条目 |
| `airu_cache_invalidations_total` | counter | 按模型/Key/组织或全量缓存失效操作次数 |
| `airu_cache_coalesced_total` | counter | 相同非流式请求 singleflight 合并后直接复用缓存填充结果的次数 |
| `airu_guardrail_hits_total{guardrail,action}` | counter | 内置护栏与外部钩子结果（pii_redaction / prompt_injection / block_pattern / hook_pre / hook_post × allow/block/rewrite/error/redacted/log） |
| `airu_audit_ship_total{result}` | counter | 审计日志外部外发结果（`success` / `failure` / `dropped`） |
| `airu_api_key_daily_cost_usd` / `monthly_cost_usd` | gauge | 每 Key 今日/本月估算花费（USD） |
| `airu_jwt_jwks_keys` | gauge | 推理 JWT 鉴权缓存的 JWKS 签名密钥数量（`jwtAuth.enabled=true` 时产生） |
| `airu_jwt_jwks_fetches_total{result}` | counter | JWKS 刷新尝试次数（`success` / `failure`） |
| `airu_jwt_jwks_last_success_timestamp_seconds` | gauge | 最近一次 JWKS 刷新成功时间（Unix 秒；失败时保留旧缓存并可据此告警轮换/可达性） |
| `airu_jwt_verifications_total{result}` | counter | 推理 JWT 校验结果（`success` / `failure`，含未知 kid 强制刷新后的结果） |
| `airu_discovered_models{upstream}` | gauge | 各上游 `/v1/models` 探知到的模型数量（`modelDiscovery.enabled=true` 时产生） |
| `airu_model_discovery_last_success_timestamp_seconds{upstream}` | gauge | 各上游最近一次模型探知成功时间（Unix 秒） |
| `airu_distributed_errors_total` | counter | 多副本 Redis 共享状态操作错误次数（限流/配额/预算/组织限流/共享账本/审计/API Key 统计/会话/报表/控制面快照等） |
| `airu_cluster_leader_enabled` | gauge | 是否启用 Redis 租约选主（1/0） |
| `airu_cluster_leader` | gauge | 当前副本是否持有集群 leader 租约（1=leader，仅启用选主时输出） |
| `airu_cluster_leader_term` | counter | 当前副本观察到的选主任期序号 |

Prometheus 抓取示例：

```yaml
scrape_configs:
  - job_name: airu
    static_configs:
      - targets: ['airu:8080']
```

## 2. OpenTelemetry Trace（OTLP/HTTP JSON）

配置 `observability.tracing.enabled=true` 与 `otlpEndpoint`（如 `http://otel-collector:4318`；自动拼接 `/v1/traces`，也可直接写完整路径）。

- 支持入站 W3C `traceparent`，保留 trace-id，生成新的 server span-id 并向上游透传新的 `traceparent`；
- span 属性：`http.request.method`、`url.path`、`gen_ai.request.model`、`gateway.request_id`、`gateway.stream`、`gateway.upstream.id/name`、`http.response.status_code`、`gateway.attempt`、`gateway.error`；
- 采样率 `sampleRate`（0–1）；异步批量导出可配置 `batchSize`（默认 128）、`flushIntervalMs`（默认 2000）、`maxQueueSize`（默认 512，队列满丢弃并计数，不阻塞请求）；
- 自定义请求头 `headers`（如 `Authorization: Bearer ...`）、TLS 配置 `tlsCaFile` / `insecure`、单次超时 `timeoutMs`；
- 失败（网络错误 / HTTP 429 / 5xx）按 `retryMax`（默认 3）与 `retryBackoffMs`（默认 200ms）指数退避重试；
- 无任何第三方 SDK 依赖（纯 Go 标准库实现 OTLP JSON 导出）。

## 3. 审计日志

默认启用并持久化到 `<dataDir>/audit.jsonl`（JSON Lines，0600；超过 `maxFileMb` 轮转 `.1`；内存保留 `maxEntries` 条）。

每条审计记录包含 `prevHash`/`hash`（SHA-256 哈希链，跨 `.1` 轮转文件连续）；`GET /api/audit/verify` 可校验是否被篡改，看板审计日志页提供「校验哈希链」按钮。
审计动作（`action`）：

- `login`（含 MFA / LDAP / OIDC）/ `logout` / `change_password`
- `mfa_setup` / `mfa_enable` / `mfa_disable`
- `session_revoke` / `session_revoke_others`（多会话管理撤销）
- `user_create` / `user_update` / `user_delete` / `user_mfa_reset`
- `config_update` / `tenant_config_update`（租户配置 API）
- `model_discovery_refresh`（手动触发 `/api/models/discover`）
- `api_key_create` / `api_key_revoke` / `api_key_rotate`
- `cache_invalidate`
- `invoice_close` / `billing_reconcile` / `billing_sync`
- `datasource_test` / `upstream_test`
- `report_start` / `report_stop` / `report_history` / `report_delete`
- `cluster_sync`（如启用）
- 启用 `distributed` 时审计日志写入 Redis 共享列表（全局哈希链，`GET /api/audit` 与 `/api/audit/verify` 读取共享链），本地 `audit.jsonl` 仍作为副本备份
- 审计日志文件权限 0600，轮转 `.1`；旧版本无哈希字段的条目在校验时兼容跳过

字段：`id`、`time`（毫秒）、`actor`、`role`、`org`（仅带组织上下文的事件出现）、`ip`、`action`、`target`、`detail`、`ok`、`prevHash`、`hash`。带 `org` 的条目在计算哈希时追加组织字段；旧条目（无 `org`）哈希算法保持兼容，`GET /api/audit/verify` 仍可通过。

查询：`GET /api/audit?limit=&action=&actor=&since=&until=&org=`，或登录看板「审计日志」页面。租户管理员（`org_admin`）只能查询本组织条目，服务端强制按所属组织过滤；全局管理员可按 `org=` 过滤任意组织。

### 3.1 审计外发（Webhook / Syslog）

配置 `observability.audit.ship` 可把每条新审计记录异步外发到 SIEM / 日志平台：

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

- **Webhook**（`type: "webhook"`）：`POST` 单条审计记录的 JSON（与 `audit.jsonl` 每行一致，含 `prevHash`/`hash`），`Content-Type: application/json`，可附加 `headers`；HTTP 2xx 视为成功。
- **Syslog**（`type: "syslog"`）：RFC5424 消息 `<134>1 <RFC3339时间> <主机名> airu - AUDIT - <审计记录 JSON>`；`url` 支持 `host:port`（按 `protocol` 选 UDP/TCP）、`udp://host:port`、`tcp://host:port`，TCP 以换行结尾。
- **异步缓冲**：内部队列容量 1024，`Add` 永不阻塞请求；队列满时丢弃该条外发并递增 `airu_audit_ship_total{result="dropped"}`；发送成功/失败（网络错误、超时或非 2xx）分别计数 `success`/`failure`；`audit.jsonl` 本地写入不受外发影响。
- **优雅退出**：进程停止时会尽力排空队列（最多等待约 3 秒），仍失败的条目不重试（本外发为尽力而为，归档以 `audit.jsonl` 为准）。
- **时序**：每条外发消息的 `id` 递增并沿用本地哈希链字段；接收端可按 `hash`/`prevHash` 继续校验完整性。外发内容含客户端 IP、操作者、操作详情，请使用 TLS/受信网络，并保护 `ship.headers` 中的 Token（开启静态加密后其随配置密文落盘）。

## 4. 日志与报表

- 实时日志：环形缓冲 + SSE 推送，包含完整日期时间、客户端 IP、模型、上游、重试/限流/连接池事件；
- 控制台格式可选 `text`（人类可读）或 `json`（每行一条结构化 JSON），`logging.level` 控制最低级别（`debug` / `info` / `warn` / `error`）；
- 访问日志分离：`logging.accessLog=false` 可停止把 route/done/retry 访问记录写入主环形缓冲/SSE；同时可用 `logging.accessFile`（数据目录下相对路径，如 `access.jsonl`）把访问记录额外写入独立 JSONL 文件（0600，50MB 轮转到 `.1`）；
- 请求日志不记录 prompt/response 文本内容，也不记录 API Key 原文；
- 高峰报表：`/api/reports/*` 与内嵌看板「高峰报表」页，支持历史补生成、CSV/JSON/独立 HTML 导出；
- 看板默认英文，可切换简体中文（右上角 `中/EN` 按钮或 `?lang=zh`；`?lang=en` 强制英文；翻译由客户端完成，服务端自由文本错误/审计内容仍可能为中文）；
- 集群模式下各副本的审计与报表为本地状态，不合并（实验性集群限制）。
