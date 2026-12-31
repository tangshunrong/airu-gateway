# Quick Start

[English](QUICKSTART.md) | [简体中文](zh/QUICKSTART.md)

Airu is a single static Go binary that puts metrics-aware scheduling, adaptive concurrency, queueing, API key management, observability and an embedded web console in front of any OpenAI-compatible inference service.

This guide takes you from zero to a working endpoint in about five minutes. For day-to-day console workflows, see the [User Guide](USER_GUIDE.md). For production installation, TLS, systemd, Docker and Kubernetes, see the [Deployment Guide](DEPLOYMENT.md).

## Prerequisites

- Linux (x86_64 or ARM64) or Windows (x86_64). macOS builds from source as well.
- Go 1.23 or newer **only if you are building from source**.
- An OpenAI-compatible upstream such as vLLM, SGLang, TGI, Ollama, llama.cpp or a hosted API. If you do not have one yet, start with the demo below.
- `curl` or any OpenAI SDK for the verification steps.

## Option A: Try the built-in demo first

The repository ships with two mock upstreams and a pre-populated configuration, so you can explore the console without any GPU or model.

```bash
./scripts/demo.sh
```

The script builds `airu` and `cmd/mockllm`, starts mock upstreams on ports `9000` and `9001`, and starts Airu on <http://127.0.0.1:8080/>. Runtime data is written to `.demo/data`.

Demo accounts:

| Account | Password | Access |
|---|---|---|
| `admin` | `Demo@12345` | Routing, settings, API keys, billing, organizations |
| `superadmin` | `Super@12345` | All of the above plus rate limits, IP policies, VIP and MFA policy |

Press `Ctrl+C` to stop everything. On Windows or without a POSIX shell, use `docker compose -f deploy/demo/docker-compose.yml up --build` instead. Both options are described in [Local Demo](DEMO.md).

> The demo uses fixed credentials and plain HTTP on localhost. Never reuse it in production.

## Option B: Connect your own upstream

### 1. Build or download the binary

Build from source:

```bash
go build -trimpath -ldflags "-s -w" -o airu .
./airu --version
```

Or download a prebuilt binary for Linux x86_64, Linux ARM64 or Windows x86_64 from the Releases page.

### 2. Create a minimal configuration

```bash
mkdir -p ./data
cp configs/minimal.json ./data/config.json
```

`configs/minimal.json` contains one upstream and one model:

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

Edit at least these values:

- `upstreams[0].baseUrl`: the reachable base URL of your inference service (no `/v1` suffix).
- `models[0].name`: the model name clients send in the request body (`"model": "chat-model"`).
- If the upstream serves a different model name, set `models[0].upstreamModel` to that name, or use `upstreamModels` per upstream. See [Configuration Reference](CONFIGURATION.md).

Validate the file before starting:

```bash
./airu --check-config --config ./data/config.json
```

### 3. Set initial credentials and start Airu

For predictable credentials, provide strong passwords through environment variables:

```bash
export AIRU_ADMIN_USER=admin
export AIRU_ADMIN_PASSWORD='<strong admin password>'
export AIRU_SUPER_USER=superadmin
export AIRU_SUPER_PASSWORD='<strong superuser password>'

./airu \
  --config ./data/config.json \
  --data-dir ./data \
  --host 0.0.0.0 \
  --port 8080
```

If no password is configured, Airu generates random admin and superuser passwords on first start, prints them once in the startup log, and writes them to `<dataDir>/INITIAL_CREDENTIALS.txt` (mode `0600`). Move them to a password manager and delete that file after signing in.

Useful startup switches:

| Flag | Purpose |
|---|---|
| `--daemon` | Run with a built-in watchdog that restarts the worker if it becomes unhealthy |
| `--admin-token <token>` | Management bearer token for scripts (acts as superuser) |
| `--reset-password admin\|superuser` | Offline password reset; prints a new random password once |
| `--healthcheck` | Probe the local `/healthz` endpoint and exit `0` when healthy |

For a long-running server, run it under systemd (see [Deployment Guide](DEPLOYMENT.md)) or as a container.

### 4. Open the console

Open <http://127.0.0.1:8080/> and sign in with the admin or superuser account.

The console is **English by default**. Click the `中` button in the top bar to switch to Simplified Chinese, or append `?lang=zh` to the URL. Use `?lang=en` to force English.

If you started from a completely empty configuration, use the console in this order:

1. **Upstreams**: add your inference service URL and click **Test connection**.
2. **Models**: create a model route and select one or more candidate upstreams.
3. **Playground**: send a test message and confirm the response.

### 5. Verify with curl

```bash
# 1. Liveness
curl -s http://127.0.0.1:8080/healthz

# 2. Models exposed by the gateway
curl -s http://127.0.0.1:8080/v1/models

# 3. Chat completion (non-streaming)
curl -s http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "chat-model",
    "messages": [{"role": "user", "content": "Say hello in one sentence."}]
  }'

# 4. Streaming (SSE)
curl -N -s http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "chat-model",
    "stream": true,
    "messages": [{"role": "user", "content": "Count from 1 to 5."}]
  }'
```

Responses include diagnostic headers such as `X-Gateway-Upstream-Id`, `X-Gateway-Model`, `X-Gateway-Trace-Id`, `X-Gateway-Attempt`, and `X-Gateway-Cache` when caching is enabled.

### 6. Turn on API keys

By default the gateway accepts unauthenticated `/v1/*` calls. For any shared deployment:

1. Open **API Keys** in the console and click **Create API Key**.
2. Copy the plaintext `airu_...` key immediately; only its SHA-256 hash is stored and it cannot be shown again.
3. Enable enforcement with the **Enable API key enforcement** button on the page, or set `apiKeys.requireForInference` to `true` in the configuration.
4. Send the key from clients:

```bash
curl -s http://127.0.0.1:8080/v1/chat/completions \
  -H 'Authorization: Bearer airu_your_key_here' \
  -H 'Content-Type: application/json' \
  -d '{"model":"chat-model","messages":[{"role":"user","content":"hello"}]}'
```

Gateway API keys are **not** forwarded to upstreams by default. If your upstream needs the client key, enable `apiKeys.forwardClientKey` (or the corresponding toggle on the API Keys page).

### 7. Prepare for production

- Put a TLS-terminating reverse proxy (Nginx, Envoy, Traefik) in front of Airu and disable proxy buffering for SSE. See [Deployment Guide](DEPLOYMENT.md).
- Restrict the console to a private network or protect it with OIDC, LDAP or reverse-proxy header SSO so anonymous visitors cannot browse the read-only console.
- Change both built-in accounts' passwords, enable MFA for superuser accounts, and remove `INITIAL_CREDENTIALS.txt`.
- Set `proxy.maxBodyBytes` to match your largest expected request and tune `dynamicPool` for your hardware. See [Configuration Reference](CONFIGURATION.md) and [Performance Notes](BENCHMARK.md).
- Back up the data directory regularly with `./airu --backup backup.gz`; see [Deployment Guide](DEPLOYMENT.md).
- Optionally enable static encryption (`encryption.enabled`) for secrets on disk, and audit shipping or OTLP tracing for operations. See [Observability](OBSERVABILITY.md) and [Security Policy](../SECURITY.md).

## Quick troubleshooting

| Symptom | Likely cause and fix |
|---|---|
| `404 model_not_found` | The request `model` does not match an enabled model route, or the listener port does not expose it. Check **Models** and **Settings → Routing & Scheduling → Model listener ports**. |
| `401 missing_api_key` | `apiKeys.requireForInference` is enabled. Send `Authorization: Bearer airu_...` or `x-api-key`. |
| `502 upstream_unreachable` | Airu cannot connect to the upstream `baseUrl`. Check network/firewall and click **Test connection** in **Upstreams**. |
| `503 pool_queue_full` / `504 pool_queue_timeout` | Upstream concurrency is saturated. Raise limits or queue size, add upstream capacity, or tune the dynamic pool. |
| `413 request_too_large` | The request body exceeds `proxy.maxBodyBytes`. Increase it or stream/trim the input. |
| Configuration rejected | The error names the field; run `./airu --check-config --config <file>` or validate against the [JSON Schema](config.schema.json). |
| Cannot sign in | Use the account from startup, or run `./airu --reset-password admin --data-dir ./data` (or `superuser`). |
| No accelerator metrics | Set the upstream `monitor` mode / NPU association and configure a Prometheus data source; see [Data Sources](CONFIGURATION.md#data-sources-datasources). |

## Next steps

- [User Guide](USER_GUIDE.md): complete console walkthrough, roles, routing policies, billing, users and troubleshooting.
- [Configuration Reference](CONFIGURATION.md): every configuration field, default and validation rule.
- [HTTP API](API.md) and [OpenAPI 3.1 specification](openapi.yaml): inference endpoints and admin APIs.
- [Architecture](ARCHITECTURE.md): scheduling, dynamic pool, observability and cluster design.
- [Deployment Guide](DEPLOYMENT.md), [Observability](OBSERVABILITY.md), [HA Cluster](HA.md), [Configuration Migration](CONFIG_MIGRATION.md).
- [Local Demo](DEMO.md) and the runnable examples under `deploy/`.
