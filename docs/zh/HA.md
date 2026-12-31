# 多副本与 HA 集群

[English](../HA.md) | 简体中文

Airu 默认是单进程网关（无外部依赖）。多副本 active-active 部署时，按需开启：

- `cluster`：控制面（配置 / API Key / auth-state）Peer 间 HMAC 签名同步；
- `distributed`（Redis）：跨副本共享限流/配额/预算，以及**账本、审计、API Key 用量统计、会话元数据、报表、控制面快照**等元数据；同时提供 **Redis 租约选主（leader election）**；
- Redis 连接支持 **单机 / Sentinel / Cluster（MOVED/ASK 重定向）/ TLS**。

> **状态说明**：推理流量为完全 active-active；共享元数据依赖 Redis（建议开启认证 + TLS，并使用 Sentinel/Cluster 提升可用性）。控制面配置合并仍为按毫秒 `updatedAt` 的 last-write-wins（通过 Redis 锁保护共享快照写入，不再只依赖 peer HTTP 可达性）。控制面快照在 Redis 中保存，Redis 需按敏感数据保护；peer 间 HTTP 通道仍只做 HMAC 完整性签名，不做加密。

## 1. 开启方式

### 1.1 控制面 Peer 同步 + 选主

每个副本独立数据目录，配置相同的 `AIRU_CLUSTER_SECRET`：

```json
"cluster": {
  "enabled": true,
  "nodeId": "gw-1",
  "peers": ["http://10.0.0.12:8080", "http://10.0.0.13:8080"],
  "syncIntervalMs": 5000,
  "leaderElection": true,
  "leaderTtlSec": 15
}
```

- 启用 `distributed` 且 `leaderElection=true` 时，各副本通过 Redis 租约（`SET NX PX` + 定期续约）竞选唯一 leader；快照见 `overview.leader`，指标 `airu_cluster_leader{_enabled,_term}`。
- leader 负责周期从 peer 拉取较新控制面并发布到共享存储；所有副本在本地管理变更时仍会广播 peer 并写入共享快照（带时间戳比较与 Redis 锁）。
- 未启用 `distributed` 时退化为原有 peer 拉取行为；未设置 `AIRU_CLUSTER_SECRET` 时 `cluster` 同步禁用并打印警告。
- `cluster.leaderTtlSec` 范围 5–300 秒（归一化钳制），建议 ≥ 3 倍 `syncIntervalMs` 或独立确认。

### 1.2 共享状态与 Redis 集群 / Sentinel / TLS

```json
"distributed": {
  "enabled": true, "backend": "redis",
  "redisAddr": "",
  "redisAddrs": ["10.0.0.21:6379", "10.0.0.22:6379"],
  "redisCluster": true,
  "redisSentinelAddrs": [],
  "redisMasterName": "",
  "redisPassword": "",
  "redisDb": 0,
  "redisTls": true,
  "redisTlsCaFile": "/etc/ssl/redis-ca.pem",
  "redisTlsServerName": "redis.internal",
  "redisTlsSkipVerify": false,
  "keyPrefix": "airu:",
  "timeoutMs": 1500,
  "failOpen": true,
  "leaseTtlSec": 3600
}
```

| 模式 | 配置 | 说明 |
|---|---|---|
| 单机 | `redisAddr` | 单个 Redis 地址 |
| Cluster | `redisCluster: true` + `redisAddrs` | 任意种子节点；客户端自动跟随 `MOVED`/`ASK` 重定向（最多 4 跳），连接失败轮询其它种子；要求 `redisDb: 0` |
| Sentinel | `redisSentinelAddrs` + `redisMasterName` | 向 Sentinel 查询 `get-master-addr-by-name` 解析主节点，连接失败自动失效重查；主节点密码与无密码 Sentinel 兼容 |
| TLS | `redisTls: true` + 可选 `redisTlsCaFile` / `redisTlsServerName` / `redisTlsSkipVerify` | 仅 TLS 1.2+；`redisTlsSkipVerify` 仅用于测试/受信网络；`redisPassword` 支持静态加密落盘 |

`cache.redis*` 具有相同的 `redisAddrs / redisCluster / redisSentinelAddrs / redisMasterName / redisTls / redisTlsCaFile / redisTlsSkipVerify / redisTlsServerName` 字段；响应缓存的 Redis 连接同样支持 Cluster/Sentinel/TLS。

## 2. 跨副本共享状态（distributed.enabled=true）

启用 Redis 后以下状态不再局限于副本本地：

| 数据 | Redis 结构 | 说明 |
|---|---|---|
| 限流/配额/并发/预算 | 计数器/哈希/浮点计数器 | RPM/TPM、日/月配额、并发租约、Key/Team/Org 预算（原有） |
| 组织级限流 | 计数器 | `organizations[].rateLimit` 聚合限流（原有） |
| **用量账本** | `ledger:m:<月>` / `ledger:h:<小时>` 哈希 + 索引集合 | 月度与 90 天小时明细；`HINCRBY/HINCRBYFLOAT` 原子累加；查询/发票/对账跨副本一致（Redis 不可用时回退本地账本） |
| **API Key 用量统计** | `keystats:<keyId>` 哈希 | requests/prompt/completion/cost/errors/lastUsedAt 与当日/当月花费原子累加，`GET /api/keys` 合并展示；起始值从启用后的第一条共享请求开始累计 |
| **会话元数据** | `auth:session:<hash>` + `auth:jti:<jti>` + `auth:usessions:<user>` | 本地 Cookie 会话跨副本可用；`/api/auth/sessions` 合并列出、revoke/logout/改密跨副本生效；本地缓存命中时回查 Redis（Redis 故障时 fail-open，不清空会话） |
| **审计日志** | `audit:entries` 列表 + `audit:lastHash/lastID` | Redis 分布式锁串行化追加，保持全局 SHA-256 哈希链、ID 单调；`/api/audit` 与 `/api/audit/verify` 读取共享链；本地 `audit.jsonl` 仍作为副本备份写入 |
| **报表** | `report:index`、`report:session:<id>`、`report:history:<node>` + 节点集合 | 报表索引、会话采样与删除跨副本可见；各副本历史采样按节点键独立存储并在查询时合并（不重复累加） |
| **控制面快照** | `cluster:snapshot` | 配置/API Key/auth-state 快照存入 Redis（锁 + updatedAt 比较），peer 不可达时仍可通过共享存储收敛 |

共享写为尽力而为：Redis 请求失败会递增 `airu_distributed_errors_total` 并回退到本地状态（本地账本/审计文件仍保留）；`failOpen=false` 的限流/配额请求在 Redis 不可用时返回 503 `distributed_unavailable`。

## 3. 身份与会话

- 启用集群共享密钥时，本地账号登录/改密仍签发 HMAC 无状态令牌（`airu1.<payload>.<sig>`），任意副本独立验证；jti 撤销广播 `/internal/cluster/revoke`。
- 启用 `distributed` 后，签名会话与本地 Cookie 会话的元数据均写入 Redis 共享存储：
  - 会话撤销/注销/改密在任意副本立即生效（本地缓存命中会校验共享记录；Redis 错误时 fail-open）；
  - 会话列表包含跨副本登录的会话（IP、User-Agent、jti、当前会话标记、MFA 绑定状态）；
  - 共享会话值包含用户名、角色、组织、权限与客户端 IP/UA，请保护 Redis 访问。
- `mfaPolicy` 强制 MFA 策略与多会话管理在副本间通过共享配置/会话状态保持一致。

## 4. 仍然属于副本本地的状态

以下状态不做跨副本合并（设计边界）：

- **动态连接池、调度器运行态、采集器指标缓存、会话亲和、前缀缓存表**：每个副本独立维护，总并发能力仍为副本之和；
- **正在录制中的高峰报表采样**：由发起副本本地采集；停止后会话索引与采样点写入共享存储，供其它副本查看/删除；
- **Redis 分布式计数**不保证与本地统计逐条一致（并发租约为近似计数，故障时可能漂移）；
- **Redis 故障期间**的账本/审计/统计回退为各副本本地，恢复后不会自动补齐到共享存储（审计/账本共享写失败不重试）；
- **配置冲突**：并发在不同副本修改配置仍按 `updatedAt` last-write-wins；建议管理操作走统一入口或低并发修改；
- 集群 `AIRU_CLUSTER_SECRET` 轮换仍需所有副本同步重启。

## 5. 扩容 / 回滚与排障

- 扩容：新副本加入 `peers`（以及 `distributed` 相同 Redis 配置）并启动，自动同步控制面并接入共享状态；
- 选主排障：检查 `overview.leader` 与 `airu_cluster_leader*` 指标；确认所有副本 `distributed` 指向同一 Redis 且网络/认证/TLS 正常；
- 同步失败排查：确认 `AIRU_CLUSTER_SECRET` 一致、peer 地址正确、系统时钟偏差 <5 分钟、网络可达；
- 停用集群/共享状态：`cluster.enabled=false`、`distributed.enabled=false` 后可回到独立单机模式（本地文件继续生效）；共享 Redis 中的数据仍保留在原 Redis 中，可按前缀清理；
- 迁移注意：启用共享会话后，启用前签发的本地会话不在 Redis 中会被要求重新登录；启用共享 API Key 统计后旧本地统计在首条共享请求后不再展示（本地 `api-keys.json` 中历史字段仍保留）。
