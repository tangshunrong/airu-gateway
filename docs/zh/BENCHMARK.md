# 压测与性能说明

[English](../BENCHMARK.md) | 简体中文

Airu 面向**轻量、高吞吐、低开销**运行而设计：单一静态 Go 二进制、仅使用标准库的 HTTP 服务端/客户端、无外部依赖；对于未启用的功能（Tracing、响应缓存、CORS、审计钩子），请求路径上不增加任何开销（这些功能开销极低或为按需开启）。

## 内置压测工具

一个仅依赖标准库的小型压测工具位于 [`cmd/loadtest`](../../cmd/loadtest/main.go)：

```bash
go run ./cmd/loadtest \
  -url http://127.0.0.1:8080/v1/chat/completions \
  -model chat-model \
  -key airu_xxx \
  -concurrency 32 -duration 30s
```

参数：`-url`、`-model`、`-key`、`-concurrency`、`-duration`、`-timeout`、`-stream`、`-prompt`、`-max-tokens`。
输出总请求数、成功/失败数、RPS、p50/p90/p95/p99/max 延迟以及 HTTP 状态码分布。

## 如何做有意义的压测

1. **针对真实上游压测**（或针对本地立即返回的 mock，并明确标注）。真实 LLM 延迟通常为数百毫秒到数秒；配合快速 mock 时，该工具最能测出网关自身的开销。
2. 在与生产相同的主机/网络上运行（使用 `--daemon` 或 systemd），并对比：
   - 直连上游 vs. 经 Airu 转发（同一上游），
   - 关闭 vs. 开启 tracing，
   - 对重复的相同提示词关闭 vs. 开启缓存（缓存为按需开启，且仅适用于非流式 JSON 请求），
   - 1 / 8 / 32 / 128 并发客户端。
3. 观察 `GET /metrics`（`airu_go_goroutines`、`airu_go_memstats_alloc_bytes`、`airu_inference_request_duration_seconds`、`airu_http_request_duration_seconds`）以及通过 `/healthz` 或看门狗获取的进程 RSS。
4. 用 `-race` 测试和 `go test ./... -bench` 做微基准；生产二进制使用 `-trimpath -ldflags "-s -w"`。

## 本地示例数据（仅供参考，非正式 SLA）

环境：Windows 11 x64 开发机，Go 1.23，仅回环（loopback），一个仅用标准库的 mock 上游立即返回固定的 200 JSON chat completion（无 TLS、无真实模型延迟），`cmd/loadtest` 8 个 worker 运行 3 秒，默认配置且动态连接池/限流/审计开启（循环中无管理操作），`logging.stdout=false`，约 1 vCPU 的共享桌面环境。末尾少量请求被压测工具上下文取消（`status=0`），不计入失败。

| 场景 | 请求数 | RPS | p50 | p95 | p99 | 说明 |
|---|---:|---:|---:|---:|---:|---|
| 网关代理（无缓存）→ mock 上游 | 19,214 | ~6,400 | 0.6 ms | 1.6 ms | 1.8 ms | 完整代理路径，含指标，审计关闭，连接池禁用？默认连接池启用 |
| 网关 `cache.enabled=true`，重复相同请求 | 84,206 | ~28,000 | <0.1 ms | 0.6 ms | 1.1 ms | 缓存命中完全绕过上游（仅非流式 JSON） |

这些数据仅表明：对于简单的 JSON 响应，网关自身在回环上增加的是亚毫秒级开销；实际吞吐受上游 LLM 延迟与 token 生成速度限制。发布压测结果时，请务必同时给出硬件、上游类型、并发数、配置与 commit SHA。

## 低开销设计取舍

- 推理请求通过每个上游各自的池化 `http.Transport` 代理，SSE 流式传输使用 32KB 复制缓冲区并尽量减少内存分配；JSON 请求分析仅在需要时才解析请求体。
- 可选功能默认**关闭**或惰性启用：OTLP tracing（`tracing.enabled=false`）、响应缓存（`cache.enabled=false`）、CORS（`cors.enabled=false`）、API Key 强制校验（`apiKeys.requireForInference=false`）。
- 指标由内存中的计数器/直方图在 `/metrics` 暴露；Go runtime 指标仅在抓取 `/metrics` 时读取。
- 日志保存在有界环形缓冲区（默认 3000 条）中并通过 SSE 批量推送；访问日志可分离到 JSONL 文件（`logging.accessLog: false`、`logging.accessFile`）。
- 动态连接池排队与限流基于进程内由互斥锁保护的 map，并通过带防抖的原子写入持久化（绝不按请求执行 fsync）。
- 内存占用主要由 Go runtime 和已配置的缓冲区决定；看门狗默认 RSS 上限为 2048 MB，可调低。
