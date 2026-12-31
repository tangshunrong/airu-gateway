# Load Testing & Performance Notes

[English](BENCHMARK.md) | [简体中文](zh/BENCHMARK.md)

Airu is designed for **lightweight, high-throughput, low-overhead** operation: a single static Go binary, stdlib-only HTTP server/client, no external dependencies, and zero work added to the request path for disabled features (tracing, response cache, CORS, audit hooks are all cheap or opt-in).

## Built-in load generator

A small stdlib-only load tool lives in [`cmd/loadtest`](../cmd/loadtest/main.go):

```bash
go run ./cmd/loadtest \
  -url http://127.0.0.1:8080/v1/chat/completions \
  -model chat-model \
  -key airu_xxx \
  -concurrency 32 -duration 30s
```

Flags: `-url`, `-model`, `-key`, `-concurrency`, `-duration`, `-timeout`, `-stream`, `-prompt`, `-max-tokens`.
It prints total requests, success/failed count, RPS, p50/p90/p95/p99/max latency and HTTP status distribution.

## How to benchmark meaningfully

1. **Benchmark against a realistic upstream** (or a local mock that replies immediately, clearly labeled as such). Real LLM latency is usually hundreds of ms to seconds; gateway overhead is what this tool measures best with a fast mock.
2. Run on the same host/network as production, with `--daemon` or systemd, and compare:
   - direct-to-upstream vs. through Airu (same upstream),
   - tracing off vs. on,
   - cache off vs. on for repeated identical prompts (cache is opt-in and only for non-stream JSON requests),
   - 1 / 8 / 32 / 128 concurrent clients.
3. Watch `GET /metrics` (`airu_go_goroutines`, `airu_go_memstats_alloc_bytes`, `airu_inference_request_duration_seconds`, `airu_http_request_duration_seconds`) and process RSS via `/healthz` or the watchdog.
4. Use `-race` tests and `go test ./... -bench` for micro-benchmarks; production binaries use `-trimpath -ldflags "-s -w"`.

## Illustrative local sample (not a formal SLA)

Environment: Windows 11 x64 dev machine, Go 1.23, loopback only, a stdlib mock upstream returning a fixed 200 JSON chat completion immediately (no TLS, no real model latency), `cmd/loadtest` 8 workers for 3 seconds, default config with dynamic pool/rate limit/audit on (no admin actions in the loop), `logging.stdout=false`, 1 vCPU-ish shared desktop environment. A few requests at the very end are cancelled by the load generator context (`status=0`) and are not counted as failures.

| Scenario | Requests | RPS | p50 | p95 | p99 | Notes |
|---|---:|---:|---:|---:|---:|---|
| Gateway proxy (no cache) → mock upstream | 19,214 | ~6,400 | 0.6 ms | 1.6 ms | 1.8 ms | Full proxy path with metrics, audit off, pool disabled? default pool active |
| Gateway with `cache.enabled=true`, repeated identical request | 84,206 | ~28,000 | <0.1 ms | 0.6 ms | 1.1 ms | Cache hits bypass upstream entirely (non-stream JSON only) |

These numbers only show that the gateway itself adds sub-millisecond overhead on loopback for a trivial JSON response; real throughput is bounded by upstream LLM latency and token generation. Always publish benchmark results together with hardware, upstream type, concurrency, config and commit SHA.

## Overhead design choices

- Inference requests are proxied with pooled `http.Transport` per upstream, streaming SSE with 32KB copy buffers and minimal allocations; JSON request analysis only parses the body when needed.
- Optional features default **off** or lazy: OTLP tracing (`tracing.enabled=false`), response cache (`cache.enabled=false`), CORS (`cors.enabled=false`), API key enforcement (`apiKeys.requireForInference=false`).
- Metrics are exposed on `/metrics` from in-memory counters/histograms; Go runtime metrics are read only when `/metrics` is scraped.
- Logs live in a bounded ring buffer (default 3000 entries) with SSE batching; access logs can be separated to a JSONL file (`logging.accessLog: false`, `logging.accessFile`).
- Dynamic pool queueing and rate limiting are in-process mutex-protected maps, persisted with debounced atomic writes (never per-request fsync).
- Memory footprint is dominated by Go runtime and configured buffers; default watchdog RSS limit is 2048 MB and can be lowered.
