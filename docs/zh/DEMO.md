# 本地演示

[English](../DEMO.md) | 简体中文

约一分钟即可体验 Airu：内置两个模拟 OpenAI 兼容上游与预置配置（模型路由、团队/组织、单价、缓存、模型自动发现）。

## 方式 A：本地二进制（开发推荐）

需要 Go 1.23+。

```bash
./scripts/demo.sh
```

然后打开 <http://127.0.0.1:8080/>。

- 匿名访客：只读查看看板、日志、报表、模型与在线调试。
- 管理员：`admin` / `Demo@12345`（基础设置、用量与账单、组织与团队）。
- 超级用户：`superadmin` / `Super@12345`（额外包含限流、IP 策略、VIP、MFA 策略）。

脚本会构建 `airu` 与 `cmd/mockllm`，在 `:9000` / `:9001` 启动模拟上游，运行数据写入 `.demo/data`（Ctrl+C 停止全部进程）。

## 方式 B：Docker Compose

```bash
docker compose -f deploy/demo/docker-compose.yml up --build
```

然后打开 <http://127.0.0.1:8080/>，使用相同账号登录（单个模拟上游）。

## 可以尝试

1. **在线调试**（`#/playground`）：发送对话、开启流式、填写 tools JSON，或切换到 Embeddings / Responses 模式。
2. **模型发现**（`#/models`）：点击「立即探知模型」；模拟上游提供 `demo-chat`、`demo-small` 与 `demo-embed`。
3. **缓存与用量**：同一提示请求两次（命中缓存），然后打开 **用量与账单** 查看小时/日用量、结算发票并导出 JSON/CSV/HTML。
4. **租户自助**：在 **用户管理** 创建绑定 `demo-org` 的 `org_admin`，登录后在 **租户配置** 中编辑本组织模型、实例、团队与预算。
5. **调度设置**：查看分类编辑、结构化 Headers/Embedding 提供方、实时校验与变更预览 diff。
6. **API**：

```bash
curl -s http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"demo-chat","messages":[{"role":"user","content":"hello"}]}'
```

> 演示使用 localhost 无 TLS 与演示凭据，请勿直接用于生产。
