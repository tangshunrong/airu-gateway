# 配置兼容性与迁移

[English](../CONFIG_MIGRATION.md) | 简体中文

Airu 将 `config.json` 视为公共 API。本文档说明 schema 的演进方式以及如何迁移旧配置文件。

## 版本策略

- `config.json` 中的 `version` 是 **schema 版本**（当前为 `1`）。
- **新增的向后兼容字段不提升 schema 版本。** 每个新字段都有安全的默认值，缺失字段由 `NormalizeConfig` 补齐；旧配置无需修改即可继续加载。
- **破坏性变更**（删除字段、更改类型/语义、更改会改变行为的默认值）要求：
  1. 新的 schema 版本号，
  2. 本文档中记录的迁移路径，
  3. 在可行时，至少一个次版本（minor release）内给出弃用警告。
- 未知字段会被归一化过程忽略（向前兼容），JSON Schema 保持 `additionalProperties: true`。因此可选字段中的拼写错误可能不会被察觉；请在 CI 中使用 [config.schema.json](../config.schema.json) 或 `PUT /api/config` 校验。
- 网关写出的 `config.json` 为归一化后的完整配置，包含所有已知字段；`.bak` 保留上一版本。通过 HTTP 更新配置时始终保留服务端的 `auth` 块，且管理员无法修改仅超级用户可改的键。

## 升级前如何校验配置

```bash
# 1. Validate with the JSON Schema (any draft 2020-12 validator, or an editor)
#    docs/config.schema.json mirrors the struct tags tested by internal/config tests.

# 2. Validate with the gateway binary's own normalizer (no server started)
./airu --config ./my-config.json --check-config
# 3. Or rely on PUT /api/config validation errors (returns field-level messages)
```

`go test ./internal/config` 包含 `TestExampleConfigsNormalizeGo`（示例配置始终有效）与 `TestConfigSchemaCoversTopLevelGo`（schema 与 `Config` 保持同步）。

## v0.1.x 中值得注意的新增变更（schema 版本保持为 1）

| 领域 | 新增 | 默认值 / 兼容性 |
|---|---|---|
| `observability` | `metricsEnabled/metricsPath/metricsRequireAuth`、`audit`、`tracing` | 默认启用 metrics/audit，tracing 关闭；tracing 关闭时零开销 |
| `observability.tracing` | `headers`、`insecure`、`tlsCaFile`、`timeoutMs`、`batchSize`、`flushIntervalMs`、`maxQueueSize`、`retryMax`、`retryBackoffMs` | 安全默认值（超时 5s、批量 128、重试 3 次）；旧 `tracing` 块继续可用 |
| `apiKeys` | `requireForInference`、`forwardClientKey` | 均为 `false`；除非启用 `forwardClientKey`，否则 `Authorization` 中的旧网关密钥在转发前会被移除（安全性改进） |
| `timeSchedule` | 每周忙闲时 `enabled`、`timezone`、`mode`、`windows` | 默认关闭（所有时间按闲时处理）；旧配置原样加载 |
| `cluster` | 控制面同步（实验性） | 默认禁用 |
| `logging` | `format`、`level`、`accessLog`、`accessFile` | `text` / `info` / `true` / 空 — 与旧版行为一致 |
| `upstreams[]` | `apiKeyHeader`、`apiKeyPrefix`、`query`、`oauth`、`tlsCaFile`、`tlsClientCertFile`、`tlsClientKeyFile` | `Authorization`、`"Bearer "`、query/oauth/文件为空；旧 `apiKey` 仍以 `Authorization: Bearer` 发送 |
| `upstreams[].monitor` | 默认 `vllmMode` 现为 `off` | 显式配置 `"auto"` 的既有配置保持原行为；新配置或未配置的值不再对非 vLLM 后端探测 `/metrics` |
| `models[]` | `aliases`、`inputPricePer1M`、`outputPricePer1M` | 空/0；未配置时行为不变 |
| 顶层 | `cors`、`cache` | 默认均禁用（零开销） |
| `api-keys.json` | 每个 Key 的 `models`（全时段）、`offPeakModels`（仅闲时）、`rateLimit`（含 `budgetUsd`）、`upstreamCredentials`、用量统计（`requests`、`tokens`、`promptTokens`、`completionTokens`、`costUsd`、`errors`）、`lastRotatedAt` | 既有 key 文件原样加载；缺失字段默认为空/0（两个模型列表都为空 = 全部模型全时段可用） |

## 从旧命名迁移

- `npuEnabled`、`npuSourceId`、`npuTarget`、`npuChips`、`npuUtil/npuHbm/npuTemp` 是通用加速卡指标的**旧字段名**。它们仍受支持；`datasources[].queries` 中的 PromQL 模板可完全自定义（默认示例使用 `accelerator_*`）。
- `vllmMode`/`vllmMatchMode`/`vllmSourceId`/`vllmTarget` 是可选的 vLLM 引擎指标适配器。非 vLLM 后端请设置 `vllmMode: "off"`（现为新 monitor 的默认值）。
- `config.json` 中的 `auth` 密码仅用于引导（bootstrap）阶段的兼容。优先使用 `AIRU_ADMIN_PASSWORD` / `AIRU_SUPER_PASSWORD` 或首次运行生成的随机凭据；存在明文 `auth` 密码时，网关会记录警告日志。

## 贡献者弃用检查清单

添加配置字段时：
1. 在 `Default*()` 中以安全默认值添加字段，并进行归一化（容忍缺失/null）。
2. 添加带清晰错误信息的校验；更新 `docs/config.schema.json` 与 `docs/CONFIGURATION.md`。
3. 添加测试，证明旧配置仍可加载且新默认值安全。
4. 若替换字段，至少在一个次版本内将旧字段保留为别名，并同时记录两者。
