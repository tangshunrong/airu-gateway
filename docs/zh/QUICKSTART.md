# 快速开始

[English](../QUICKSTART.md) | 简体中文

Airu 是一个单文件静态 Go 二进制程序，可为任意 OpenAI 兼容推理服务提供指标感知调度、自适应并发与排队、API Key 管理、可观测性和内嵌管理控制台。

本指南帮助你在约五分钟内从零启动并跑通第一个请求。控制台日常操作见 [用户手册](USER_GUIDE.md)，生产环境的 systemd、Docker、Kubernetes 与 TLS 部署见 [部署指南](DEPLOYMENT.md)。

## 前置条件

- Linux（x86_64 或 ARM64）或 Windows（x86_64）；macOS 可从源码构建。
- 仅在从源码构建时需要 Go 1.23 或更高版本。
- 一个 OpenAI 兼容的上游服务，例如 vLLM、SGLang、TGI、Ollama、llama.cpp 或云端 API。暂时没有上游时，可先运行下面的本地演示。
- 用于验证的 `curl` 或任意 OpenAI SDK。

## 方式一：先体验本地演示

仓库内置两个模拟上游和一份预置配置，无需 GPU 或模型即可浏览控制台。

```bash
./scripts/demo.sh
```

脚本会构建 `airu` 与 `cmd/mockllm`，在 `9000` / `9001` 端口启动模拟上游，并在 <http://127.0.0.1:8080/> 启动 Airu，运行数据写入 `.demo/data`。

演示账号：

| 账号 | 密码 | 权限 |
|---|---|---|
| `admin` | `Demo@12345` | 路由、设置、API Key、账单与组织管理 |
| `superadmin` | `Super@12345` | 上述全部功能，以及限流、IP 策略、VIP 与 MFA 策略 |

按 `Ctrl+C` 停止全部进程。Windows 或没有 POSIX shell 时，可改用 `docker compose -f deploy/demo/docker-compose.yml up --build`。两种方式详见 [本地演示](DEMO.md)。

> 演示使用固定密码和本地明文 HTTP，切勿直接用于生产环境。

## 方式二：接入自己的上游服务

### 1. 构建或下载二进制

从源码构建：

```bash
go build -trimpath -ldflags "-s -w" -o airu .
./airu --version
```

也可以从 Releases 页面下载预编译的 Linux x86_64、Linux ARM64 或 Windows x86_64 二进制。

### 2. 准备最小配置

```bash
mkdir -p ./data
cp configs/minimal.json ./data/config.json
```

`configs/minimal.json` 默认包含一个上游和一个模型：

```json
{
  "logging": {
    "ringSize": 3000,
    "stdout": true,
    "format": "text",
    "level": "info",
    "accessLog": true
  },
  "models": [
    {
      "name": "chat-model",
      "upstreams": ["llm-01"]
    }
  ],
  "upstreams": [
    {
      "baseUrl": "http://127.0.0.1:8000",
      "id": "llm-01",
      "monitor": { "vllmMode": "off" },
      "name": "LLM Node 01"
    }
  ]
}
```

至少修改以下内容：

- `upstreams[0].baseUrl`：推理服务的可访问基础地址（不要带 `/v1` 后缀）。
- `models[0].name`：客户端请求体 `model` 字段使用的名称（如 `"model": "chat-model"`）。
- 如果上游实际提供的模型名不同，请填写 `models[0].upstreamModel`，或使用 `upstreamModels` 按实例分别映射。详见 [配置参考](CONFIGURATION.md)。

启动前校验配置：

```bash
./airu --check-config --config ./data/config.json
```

### 3. 设置初始账号并启动

建议通过环境变量提供强密码，确保账号可控：

```bash
export AIRU_ADMIN_USER=admin
export AIRU_ADMIN_PASSWORD='<管理员强密码>'
export AIRU_SUPER_USER=superadmin
export AIRU_SUPER_PASSWORD='<超级用户强密码>'

./airu \
  --config ./data/config.json \
  --data-dir ./data \
  --host 0.0.0.0 \
  --port 8080
```

如果未配置密码，首次启动时会随机生成管理员与超级用户密码，在启动日志中打印一次，并写入 `<数据目录>/INITIAL_CREDENTIALS.txt`（权限 `0600`）。登录后请将密码保存到密码管理器并删除该文件。

常用启动参数：

| 参数 | 说明 |
|---|---|
| `--daemon` | 启用内置看门狗守护工作进程，异常时自动重启 |
| `--admin-token <token>` | 供脚本使用的管理 Bearer Token（超级用户权限） |
| `--reset-password admin\|superuser` | 离线重置密码，仅打印一次新随机密码 |
| `--healthcheck` | 探测本机 `/healthz`，健康时退出码为 0 |

长期运行建议使用 systemd（见 [部署指南](DEPLOYMENT.md)）或容器。

### 4. 打开控制台

访问 <http://127.0.0.1:8080/>，使用管理员或超级用户账号登录。

控制台**默认英文**，点击顶栏的 `中` 按钮切换简体中文，或在 URL 后追加 `?lang=zh`；使用 `?lang=en` 可强制英文。

如果从空配置开始，建议按以下顺序配置：

1. **服务实例**：添加推理服务 URL，点击「测试连接」。
2. **模型路由**：创建模型路由，勾选一个或多个候选服务实例。
3. **在线调试**：发送一条测试消息，确认返回正常。

### 5. 用 curl 验证

```bash
# 1. 健康检查
curl -s http://127.0.0.1:8080/healthz

# 2. 网关暴露的模型
curl -s http://127.0.0.1:8080/v1/models

# 3. 非流式对话
curl -s http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "chat-model",
    "messages": [{"role": "user", "content": "用一句话打个招呼。"}]
  }'

# 4. 流式对话（SSE）
curl -N -s http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "chat-model",
    "stream": true,
    "messages": [{"role": "user", "content": "从 1 数到 5。"}]
  }'
```

响应会携带便于排查的响应头，例如 `X-Gateway-Upstream-Id`、`X-Gateway-Model`、`X-Gateway-Trace-Id`、`X-Gateway-Attempt`，启用缓存时还有 `X-Gateway-Cache`。

### 6. 开启 API Key 校验

默认情况下 `/v1/*` 不要求认证。只要服务需要共享使用，就应开启：

1. 打开控制台的 **API Keys** 页面，点击「创建 API Key」。
2. 立即复制明文 `airu_...` 密钥；服务端只保存 SHA-256 哈希，关闭后无法再次查看。
3. 点击页面上的「开启强制 API Key 校验」，或在配置中设置 `apiKeys.requireForInference` 为 `true`。
4. 客户端携带密钥调用：

```bash
curl -s http://127.0.0.1:8080/v1/chat/completions \
  -H 'Authorization: Bearer airu_your_key_here' \
  -H 'Content-Type: application/json' \
  -d '{"model":"chat-model","messages":[{"role":"user","content":"hello"}]}'
```

网关签发的 API Key **默认不会转发给上游**。如果上游需要透传客户端密钥，请开启 `apiKeys.forwardClientKey`（或使用 API Keys 页面上的对应开关）。

### 7. 上线前准备

- 在前方放置 TLS 终结反向代理（Nginx / Envoy / Traefik），并为 SSE 关闭代理缓冲。详见 [部署指南](DEPLOYMENT.md)。
- 将控制台限制在内网，或启用 OIDC、LDAP、反向代理 Header SSO，避免匿名访客浏览只读控制台。
- 修改两个内置账号密码，为超级用户开启 MFA，并删除 `INITIAL_CREDENTIALS.txt`。
- 根据最大请求体设置 `proxy.maxBodyBytes`，并结合硬件情况调整 `dynamicPool`。详见 [配置参考](CONFIGURATION.md) 与 [压测与性能说明](BENCHMARK.md)。
- 定期使用 `./airu --backup backup.gz` 备份数据目录，详见 [部署指南](DEPLOYMENT.md)。
- 可选的静态加密（`encryption.enabled`）、审计外发与 OTLP Trace 见 [可观测性](OBSERVABILITY.md) 与 [安全策略](../../SECURITY.zh.md)。

## 常见问题速查

| 现象 | 可能原因与处理 |
|---|---|
| `404 model_not_found` | 请求的 `model` 没有匹配到已启用模型，或当前监听端口未开放该模型。检查「模型路由」与「调度设置 → 路由与调度 → 模型调用端口」。 |
| `401 missing_api_key` | 已开启 `apiKeys.requireForInference`。请携带 `Authorization: Bearer airu_...` 或 `x-api-key`。 |
| `502 upstream_unreachable` | 网关无法连接上游 `baseUrl`。检查网络/防火墙，并在「服务实例」中点击「测试连接」。 |
| `503 pool_queue_full` / `504 pool_queue_timeout` | 上游并发已满。提高并发上限或排队数量、增加上游容量，或调整动态连接池。 |
| `413 request_too_large` | 请求体超过 `proxy.maxBodyBytes`。按需调大或压缩输入。 |
| 保存配置被拒绝 | 错误会指出具体字段；可运行 `./airu --check-config --config <文件>` 或按 [JSON Schema](../config.schema.json) 校验。 |
| 无法登录 | 使用启动时生成的账号，或执行 `./airu --reset-password admin --data-dir ./data`（也可用 `superuser`）。 |
| 没有加速卡指标 | 设置上游的 `monitor` 模式与 NPU 关联，并配置 Prometheus 数据源；详见 [配置参考](CONFIGURATION.md)。 |

## 下一步

- [用户手册](USER_GUIDE.md)：完整控制台操作、角色权限、路由策略、账单、用户管理与排障。
- [配置参考](CONFIGURATION.md)：所有配置字段、默认值与校验规则。
- [HTTP API](API.md) 与 [OpenAPI 3.1 规范](../openapi.yaml)：推理接口与管理 API。
- [架构详解](ARCHITECTURE.md)：调度、动态连接池、可观测性与集群设计。
- [部署指南](DEPLOYMENT.md)、[可观测性](OBSERVABILITY.md)、[HA 集群](HA.md)、[配置兼容与迁移](CONFIG_MIGRATION.md)。
- [本地演示](DEMO.md) 与 `deploy/` 下的可运行示例。
