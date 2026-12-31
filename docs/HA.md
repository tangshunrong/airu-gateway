# Multi-Replica and HA Cluster

[English](HA.md) | [简体中文](zh/HA.md)

Airu is a single-process gateway by default (no external dependencies). For multi-replica active-active deployments, enable as needed:

- `cluster`: HMAC-signed control-plane (config / API Key / auth-state) synchronization between peers;
- `distributed` (Redis): cross-replica shared rate limiting/quota/budget, as well as metadata such as the **ledger, audit, API Key usage stats, session metadata, reports, and control-plane snapshot**; also provides **Redis lease-based leader election**;
- Redis connections support **standalone / Sentinel / Cluster (MOVED/ASK redirects) / TLS**.

> **Status note**: Inference traffic is fully active-active; shared metadata depends on Redis (authentication + TLS recommended, with Sentinel/Cluster for availability). Control-plane config merging is still last-write-wins by millisecond `updatedAt` (shared snapshot writes are protected by a Redis lock, no longer relying solely on peer HTTP reachability). Control-plane snapshots are stored in Redis, so Redis must be protected as sensitive data; the HTTP channel between peers still only provides HMAC integrity signing, not encryption.

## 1. How to Enable

### 1.1 Control-Plane Peer Sync + Leader Election

Each replica has an independent data directory and the same `AIRU_CLUSTER_SECRET`:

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

- When `distributed` is enabled and `leaderElection=true`, replicas compete for a single leader via a Redis lease (`SET NX PX` + periodic renewal); see `overview.leader` and the `airu_cluster_leader{_enabled,_term}` metric.
- The leader periodically pulls newer control-plane state from peers and publishes it to shared storage; all replicas still broadcast to peers and write the shared snapshot on local management changes (with timestamp comparison and a Redis lock).
- When `distributed` is not enabled, falls back to the original peer-pull behavior; when `AIRU_CLUSTER_SECRET` is not set, `cluster` sync is disabled and a warning is printed.
- `cluster.leaderTtlSec` range is 5–300 seconds (normalized/clamped); recommended ≥ 3× `syncIntervalMs` or independent confirmation.

### 1.2 Shared State and Redis Cluster / Sentinel / TLS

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

| Mode | Configuration | Description |
|---|---|---|
| Standalone | `redisAddr` | A single Redis address |
| Cluster | `redisCluster: true` + `redisAddrs` | Any seed node; the client automatically follows `MOVED`/`ASK` redirects (up to 4 hops) and polls other seeds on connection failure; requires `redisDb: 0` |
| Sentinel | `redisSentinelAddrs` + `redisMasterName` | Queries Sentinel via `get-master-addr-by-name` to resolve the master, automatically invalidates and re-queries on connection failure; compatible with master password and passwordless Sentinel |
| TLS | `redisTls: true` + optional `redisTlsCaFile` / `redisTlsServerName` / `redisTlsSkipVerify` | TLS 1.2+ only; `redisTlsSkipVerify` only for testing/trusted networks; `redisPassword` supports static encryption at rest |

`cache.redis*` has the same `redisAddrs / redisCluster / redisSentinelAddrs / redisMasterName / redisTls / redisTlsCaFile / redisTlsSkipVerify / redisTlsServerName` fields; the response cache's Redis connection likewise supports Cluster/Sentinel/TLS.

## 2. Cross-Replica Shared State (distributed.enabled=true)

With Redis enabled, the following state is no longer confined to a single replica:

| Data | Redis structure | Description |
|---|---|---|
| Rate limiting/quota/concurrency/budget | Counters/hashes/float counters | RPM/TPM, daily/monthly quotas, concurrency leases, Key/Team/Org budgets (existing) |
| Organization-level rate limiting | Counters | `organizations[].rateLimit` aggregate rate limiting (existing) |
| **Usage ledger** | `ledger:m:<month>` / `ledger:h:<hour>` hashes + index sets | Monthly and 90-day hourly details; `HINCRBY/HINCRBYFLOAT` atomic increments; queries/invoices/reconciliation are consistent across replicas (falls back to local ledger when Redis is unavailable) |
| **API Key usage stats** | `keystats:<keyId>` hash | requests/prompt/completion/cost/errors/lastUsedAt and daily/monthly spend are atomically accumulated and merged for display in `GET /api/keys`; starting values accumulate from the first shared request after enabling |
| **Session metadata** | `auth:session:<hash>` + `auth:jti:<jti>` + `auth:usessions:<user>` | Local cookie sessions work across replicas; `/api/auth/sessions` lists sessions merged across replicas, and revoke/logout/password change take effect across replicas; on local cache hit, Redis is re-checked (fail-open on Redis failure, sessions are not cleared) |
| **Audit log** | `audit:entries` list + `audit:lastHash/lastID` | Redis distributed lock serializes appends, preserving the global SHA-256 hash chain and monotonic IDs; `/api/audit` and `/api/audit/verify` read the shared chain; the local `audit.jsonl` is still written as a per-replica backup |
| **Reports** | `report:index`, `report:session:<id>`, `report:history:<node>` + node set | Report index, session samples, and deletion are visible across replicas; each replica's history samples are stored independently by node key and merged on query (without double counting) |
| **Control-plane snapshot** | `cluster:snapshot` | Config/API Key/auth-state snapshot stored in Redis (lock + updatedAt comparison), so replicas can still converge via shared storage when peers are unreachable |

Shared writes are best-effort: a failed Redis request increments `airu_distributed_errors_total` and falls back to local state (the local ledger/audit files are still retained); rate limit/quota requests with `failOpen=false` return 503 `distributed_unavailable` when Redis is unavailable.

## 3. Identity and Sessions

- When the cluster shared secret is enabled, local account login/password change still issues HMAC stateless tokens (`airu1.<payload>.<sig>`), which any replica can verify independently; jti revocation is broadcast via `/internal/cluster/revoke`.
- With `distributed` enabled, metadata for both signed sessions and local cookie sessions is written to Redis shared storage:
  - Session revocation/logout/password change take effect immediately on any replica (local cache hits validate the shared record; fail-open on Redis errors);
  - The session list includes sessions logged in on other replicas (IP, User-Agent, jti, current-session marker, MFA binding status);
  - Shared session values include username, role, organization, permissions, and client IP/UA; protect Redis access accordingly.
- The `mfaPolicy` enforced MFA policy and multi-session management stay consistent across replicas through shared config/session state.

## 4. State That Remains Replica-Local

The following state is not merged across replicas (design boundary):

- **Dynamic connection pools, scheduler runtime state, collector metric cache, session affinity, prefix cache table**: maintained independently by each replica; total concurrency capacity is still the sum of the replicas;
- **Peak report sampling in progress**: collected locally by the initiating replica; after stopping, the session index and sample points are written to shared storage for other replicas to view/delete;
- **Redis distributed counters** are not guaranteed to match local statistics item by item (concurrency leases are approximate counts and may drift during failures);
- **During Redis failures**, ledger/audit/stats fall back to each replica's local state and are not automatically backfilled to shared storage after recovery (failed shared writes of audit/ledger are not retried);
- **Config conflicts**: concurrent config modifications on different replicas still follow `updatedAt` last-write-wins; it is recommended to route management operations through a unified entry point or keep modifications low-concurrency;
- Rotating the cluster `AIRU_CLUSTER_SECRET` still requires synchronized restarts of all replicas.

## 5. Scaling / Rollback and Troubleshooting

- Scaling out: add the new replica to `peers` (along with the same Redis config under `distributed`) and start it; it automatically syncs the control plane and joins shared state;
- Leader election troubleshooting: check `overview.leader` and the `airu_cluster_leader*` metrics; confirm all replicas' `distributed` point to the same Redis and that network/auth/TLS are healthy;
- Sync failure troubleshooting: confirm `AIRU_CLUSTER_SECRET` matches, peer addresses are correct, system clock skew is <5 minutes, and the network is reachable;
- Disabling cluster/shared state: after setting `cluster.enabled=false` and `distributed.enabled=false`, you can return to independent standalone mode (local files continue to take effect); data in shared Redis remains in the original Redis and can be cleaned up by prefix;
- Migration notes: after enabling shared sessions, local sessions issued before enabling are not in Redis and the user will be required to log in again; after enabling shared API Key stats, old local stats are no longer displayed after the first shared request (historical fields in the local `api-keys.json` are still retained).
