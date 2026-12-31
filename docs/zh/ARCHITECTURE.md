# Airu 架构详解

[English](../ARCHITECTURE.md) | 简体中文

![Airu 架构图](architecture.png)

> 矢量源文件：[architecture.svg](architecture.svg)；适用于 README 与文档预览器。

## 1. 总览

Airu 是单进程、纯 Go 的推理网关。同一个进程内包含数据面（代理/调度/连接池）与控制面（配置/看板/API Key/审计/可观测性/集群同步），二者通过内存中的配置与 runtime 状态连接。

```mermaid
flowchart TB
    subgraph Requests["推理请求数据面"]
        REQ["/v1/* 请求"] --> IPB["IP 屏蔽"]
        IPB --> APK["API Key 校验（可选）"]
        APK --> LIM["限流 / 配额 / VIP / 低优先级"]
        LIM --> RT["模型路由 & 端口隔离"]
        RT --> AFF["会话亲和"]
        AFF --> SCH["负载分调度器"]
        SCH --> DYN["动态连接池"]
        DYN --> UP["上游实例（OpenAI 兼容：vLLM / SGLang / TGI / Ollama 等）"]
        UP --> MET["Metrics / Trace / 日志 / 统计"]
    end

    subgraph Control["控制面"]
        UI["内嵌看板"] --> API["/api/*"]
        API --> CFG["config.json（原子保存 + 回滚）"]
        API --> KEY["api-keys.json"]
        API --> AUD["audit.jsonl"]
        API --> AUTH["auth-state.json / 内存会话"]
        API --> CL["Cluster Sync"]
    end

    subgraph Collect["指标采集"]
        DIRECT["直连 /metrics（vLLM 等引擎，可选）"] --> COL["Collector"]
        PROM["Prometheus 查询（加速卡 / vLLM 等引擎指标，可选）"] --> COL
        COL --> RUN["Runtime Metrics"]
        RUN --> SCH
        RUN --> DYN
    end

    CFG -.热更新.-> Control
```

## 2. 请求处理流程

1. **连接层**：按主端口与 `listeners` 配置接受连接；非主端口按模型列表隔离；主端口在配置了 `listeners` 后仅提供管理面。
2. **入口安全**：
   - IP 段屏蔽：命中直接断开 TCP（不返回 HTTP 响应）；
   - API Key：`apiKeys.requireForInference=true` 时校验 `Authorization: Bearer` / `x-api-key`；
   - 游客/管理员/超级用户角色只影响管理 API；推理接口默认可透传客户端鉴权到上游。
3. **请求解析**：解析 JSON 请求体，提取 `model`、`stream`、`messages`/`prompt`，估算输入 Token（优先 usage/文本/图片/tools 规则）。
4. **治理**：
   - 入口限流/配额（RPM/TPM/并发、日/月配额、单请求输入/输出 Token 上限）；
   - 按模型策略：`models[].maxConcurrency` 网关级模型并发上限（超限 429 `model_concurrency_exceeded`），`requestTimeoutMs` 请求总超时（504 `model_timeout`），`idleTimeoutMs` 上游空闲超时覆盖；
   - VIP token 匹配（跳过限额且不占普通额度，动态池预留槽位）；
   - 低优先级 IP 段匹配（仅影响动态池排队优先级）。
5. **选路**：
   - 过滤启用实例，计算负载分（含引擎指标、加速卡指标、动态池压力与前缀缓存命中率），会话亲和优先（若绑定实例可用），前缀缓存软偏好（若开启且首选实例健康）次优先；
   - 未过载候选优先；全部过载/冷却时有兜底策略，尽量不直接拒绝。
6. **动态连接池**：
   - 选定实例后申请槽位；有效上限 `min(adaptiveLimit, healthCap, max)`；
   - 达到上限时进入 FIFO 队列等待；队列满/超时返回 503/504，仍有剩余候选且未达 `maxAttempts` 时换实例重试；
   - 客户端断开/取消时立即出队并释放计数。
7. **上游转发**：
   - OpenAI 兼容路径透传（任意 OpenAI 兼容后端，不绑定模型或厂商），支持 `upstreamModel` 改写、自定义 `headers` / `hostHeader` / `sni` / TLS 选项；
   - SSE 逐块读取并 flush，统计首字延迟；
   - 首字节写出前遇到可重试错误/状态码自动重试下一候选；失败实例进入冷却并下调自适应上限。
8. **响应与观测**：
   - 统计完成/成功/失败/TTFT/Token；
   - 写入日志（完整时间+客户端 IP）；
   - 记录 Prometheus 指标、OTLP span（可选）、审计（管理操作）。

## 3. 负载分调度

```text
Score_i = ( W_kv   * KV_i
          + W_wait * min(waiting_i / (fullScale.waiting * machines_i), 1)
          + W_run  * min(running_i / (fullScale.running * machines_i), 1)
          + W_npu  * NPU_i
          + W_hbm  * HBM_i
          + W_temp * clamp((temp_i - tempWarn) / (npuTempThreshold - tempWarn), 0, 1)
          + W_inf  * min(inflightTokens_i / (inflightTokenCapacity * machines_i), 1)
          + W_q    * clamp((poolActive_i + poolQueued_i) / (poolLimit_i + poolQueued_i), 0, 1)
          + W_pref * (1 - prefixCacheHitRate_i)   /* 仅当引擎命中率指标存在 */
          ) / weight_i
```

- 分数越低越优先；权重与满值可通过 `scheduler` 配置/热更新；内嵌看板实时预览公式。
- 某实例指标缺失时使用池内均值，避免“无数据=0 分”吸走全部流量；KV 全员缺失时用网关在途 Token 估算；前缀缓存命中率缺失时该项为 0（不惩罚）。
- 长上下文（`longContextThreshold`）强制路由到有效 KV Cache 最低实例。
- vLLM `waiting` 超过 `thresholds.waiting × machines_i` 判过载（硬隔离），同时触发动态连接池暂缓放行。
- **队列深度感知**：每次选路读取动态连接池的 `(active, queued, limit)`；满载或排队越长压力项越高，新请求优先转向空闲实例，而不是先排到已饱和实例。
- **前缀缓存亲和**（`scheduler.prefixCache.enabled`，默认关闭）：对提示词前缀（system/instructions/tools + 消息内容前 `prefixChars` 字符）计算 SHA-256 映射到最近选中的健康实例；命中时给该实例负载分减免 `prefixCache.weight`（软偏好）。过载/冷却实例永不被粘住，硬会话亲和仍优先；前缀短于 `minChars` 不生成映射。

## 4. 动态连接池

状态机（每个上游实例一份，进程内）：

```text
active < limit & 无 VIP 排队 ──► 立即放行（占 active）
active >= limit 或优先级限制 ──► 入 FIFO 队列（受 maxQueue / queueTimeoutMs / 机器数缩放）
队列释放 / 200ms 定时重评估 ──► 按 VIP > 普通 > 低优先级 IP 依次放行
客户端断开 / 超时 ──► 立即出队，释放预留计数
```

- `healthCap`：实时指标压力线性收缩；指标过载/冷却 → `overloadConcurrency × machines`。
- `adaptiveLimit`：失败按 `decreaseFactor` 下调；按 `recoveryIntervalMs/recoveryStep` 恢复。
- **按机器维度**：`perMachine=true` 时并发/排队上限、`initialConcurrency`、`recoveryStep`、`maxQueue` 及模型 `maxQueue` 均 × 机器数；机器数解析顺序：`upstreams[].machineCount` → `monitor.npuTarget` 去重主机数 → 1。
- **队列优先级**：VIP 在普通排队时最多占用预留槽位；普通容量保底；低优先级 IP 只在无普通/VIP 排队且 `active < eff` 时放行；各优先级队列分别受 `maxQueue` 约束。
- **模型级排队上限**：`models[].maxQueue` 覆盖该模型在当前队列中的等待数；`0` 表示该模型不排队。

## 5. 指标采集

- **引擎直连（可选）**：周期性请求 `{baseUrl}/metrics` 解析 running/waiting/KV 指标（兼容冒号/下划线与新旧名称）。
- **Prometheus 查询**：6 条可自定义 PromQL 模板（`npuUtil/npuHbm/npuTemp/vllmRunning/vllmWaiting/vllmKvCache`），支持 `{target}` / `{chips}` / `{model}` 占位符、多 target/IP 段展开、Basic/Bearer 认证、自定义 Host 头、hosts 映射、TLS 跳过校验与 SNI。
- 内置通用的加速卡示例模板：加速卡指标使用中性示例名 `accelerator_*`，请按实际监控系统（任意 Prometheus exporter）替换；引擎指标兼容 vLLM 常见命名，不使用时可留空。
- 多 target 聚合：NPU 利用率平均、HBM/温度取最高；vLLM running/waiting 求和、KV 取平均/最高策略。
- 机器数自动解析：`npuTarget` 展开后去重主机（忽略端口），或使用 `machineCount` 显式值。

## 6. 可观测性与审计

- **`/metrics`**：Prometheus 文本格式，覆盖请求量/耗时/TTFT、实例健康/负载分/连接池、限流与队列失败计数等。
- **OTLP Trace**：解析入站 W3C `traceparent`，生成 server span 并向上游透传新的 `traceparent`，异步批量导出 OTLP/HTTP JSON；导出失败不影响请求路径。
- **审计日志**：JSONL 持久化 + 内存环，记录登录/改密/配置更新/API Key/集群同步；支持 API 查询与看板页面查看。
- **运行报表**：后台持续采样统计点，支持手动/历史区间/自动高峰时段生成报告并导出 CSV/JSON/独立 HTML。

## 7. 配置热更新

`PUT /api/config` → 规范化与校验 → 预绑定新增监听端口 → 原子写盘 + `.bak` → 热应用；任一步失败均不改变当前运行配置与端口。管理员不能修改超级用户专属策略（`vip`、`lowPriorityIps`、`ipBlock`、`rateLimit`），`auth` 密码块对接口隐藏且保存时自动保留服务端值。

## 8. 控制面集群（HA，实验性）

- 共享密钥 `AIRU_CLUSTER_SECRET`；启动后周期从 peer 拉取快照，本地变更（配置/API Key/改密）立即推送。
- 快照内容：完整规范化配置、API Key 存储（含哈希）、`auth-state`（哈希）；请求通过 HMAC-SHA256 签名 + 时间戳防重放，last-write-wins 合并。
- 集群模式登录会话为 HMAC 无状态签名令牌，包含账号指纹；改密后指纹变化使旧令牌全部失效；登出时广播撤销 jti。
- 推理流量 active-active；每个副本独立维护自己的动态池与限流计数（详见 docs/HA.md 的边界说明）。
