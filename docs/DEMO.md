# Local Demo

[English](DEMO.md) | [简体中文](zh/DEMO.md)

Try Airu in about a minute with two mock OpenAI-compatible upstreams and a pre-populated configuration (models, routing groups, pricing, cache, model discovery).

## Option A: local binaries (recommended for development)

Requirements: Go 1.23+.

```bash
./scripts/demo.sh
```

Then open <http://127.0.0.1:8080/>.

- Anonymous visitor: read-only dashboard, logs, reports, models, playground.
- Admin login: `admin` / `Demo@12345` (basic settings, usage & billing, organizations & teams).
- Superuser login: `superadmin` / `Super@12345` (plus rate limits, IP policies, VIP, MFA policy).

The script builds `airu` and `cmd/mockllm`, starts mock upstreams on `:9000` and `:9001`, and writes runtime data to `.demo/data` (Ctrl+C stops everything).

## Option B: Docker Compose

```bash
docker compose -f deploy/demo/docker-compose.yml up --build
```

Then open <http://127.0.0.1:8080/> and log in with the same credentials (single mock upstream).

## Things to try

1. **Playground** (`#/playground`): send a chat message, enable streaming, attach tools JSON, or switch to Embeddings / Responses modes.
2. **Model discovery** (`#/models`): click **Discover models now**; mock upstream exposes `demo-chat`, `demo-small` and `demo-embed`.
3. **Cache & usage**: send the same prompt twice (cache hit), then open **Usage & Billing** to inspect hourly/daily usage, close an invoice and download JSON/CSV/HTML.
4. **Tenant self-service**: create an `org_admin` bound to `demo-org` in **Users**, log in as that account and edit models/upstreams/teams/budgets in **Tenant Config**.
5. **Settings**: open Settings to see the categorized editors, structured headers/providers, live validation and change preview diff.
6. **API**:

```bash
curl -s http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"demo-chat","messages":[{"role":"user","content":"hello"}]}'
```

> The demo runs on localhost without TLS and uses demo credentials; do not reuse this configuration in production.
