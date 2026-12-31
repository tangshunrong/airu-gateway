# Configuration Compatibility & Migration

[English](CONFIG_MIGRATION.md) | [简体中文](zh/CONFIG_MIGRATION.md)

Airu treats `config.json` as a public API. This document describes how the schema evolves and how to migrate older configuration files.

## Versioning policy

- `version` in `config.json` is the **schema version** (currently `1`).
- **Additive, backward-compatible fields do not bump the schema version.** Every new field has a safe default and missing fields are filled by `NormalizeConfig`; old configs keep loading without changes.
- **Breaking changes** (removed field, changed type/meaning, changed default that alters behavior) require:
  1. a new schema version number,
  2. a migration path documented here,
  3. a deprecation warning for at least one minor release where feasible.
- Unknown fields are ignored by normalization (forward compatibility), and the JSON Schema keeps `additionalProperties: true`. Typos in optional fields may therefore go unnoticed; use [config.schema.json](config.schema.json) or `PUT /api/config` validation in CI.
- `config.json` written by the gateway is normalized and contains all known fields; `.bak` keeps the previous version. HTTP configuration updates always preserve the server-side `auth` block and cannot change superuser-only keys as admin.

## How to validate a config before upgrading

```bash
# 1. Validate with the JSON Schema (any draft 2020-12 validator, or an editor)
#    docs/config.schema.json mirrors the struct tags tested by internal/config tests.

# 2. Validate with the gateway binary's own normalizer (no server started)
./airu --config ./my-config.json --check-config
# 3. Or rely on PUT /api/config validation errors (returns field-level messages)
```

`go test ./internal/config` includes `TestExampleConfigsNormalizeGo` (examples stay valid) and `TestConfigSchemaCoversTopLevelGo` (schema stays in sync with `Config`).

## Notable additive changes in v0.1.x (schema version stays 1)

| Area | Added | Default / compatibility |
|---|---|---|
| `observability` | `metricsEnabled/metricsPath/metricsRequireAuth`, `audit`, `tracing` | Enabled metrics/audit, tracing disabled; zero overhead when tracing is off |
| `observability.tracing` | `headers`, `insecure`, `tlsCaFile`, `timeoutMs`, `batchSize`, `flushIntervalMs`, `maxQueueSize`, `retryMax`, `retryBackoffMs` | Safe defaults (5s timeout, batch 128, 3 retries); old `tracing` blocks keep working |
| `apiKeys` | `requireForInference`, `forwardClientKey` | Both `false`; old gateway keys in `Authorization` are stripped before forwarding unless `forwardClientKey` is enabled (security improvement) |
| `timeSchedule` | Weekly busy/off-peak `enabled`, `timezone`, `mode`, `windows` | Disabled by default (all times treated as off-peak); old configs load unchanged |
| `cluster` | Control-plane sync (experimental) | Disabled by default |
| `logging` | `format`, `level`, `accessLog`, `accessFile` | `text` / `info` / `true` / empty — identical to legacy behavior |
| `upstreams[]` | `apiKeyHeader`, `apiKeyPrefix`, `query`, `oauth`, `tlsCaFile`, `tlsClientCertFile`, `tlsClientKeyFile` | `Authorization`, `"Bearer "`, empty query/oauth/files; legacy `apiKey` still sent as `Authorization: Bearer` |
| `upstreams[].monitor` | Default `vllmMode` is now `off` | Existing configs with explicit `"auto"` keep their behavior; new/omitted values no longer probe `/metrics` on non-vLLM backends |
| `models[]` | `aliases`, `inputPricePer1M`, `outputPricePer1M` | Empty/0; no behavior change unless configured |
| Top-level | `cors`, `cache` | Both disabled by default (zero overhead) |
| `api-keys.json` | Per-key `models` (all-day), `offPeakModels` (off-peak-only), `rateLimit` (including `budgetUsd`), `upstreamCredentials`, usage stats (`requests`, `tokens`, `promptTokens`, `completionTokens`, `costUsd`, `errors`), `lastRotatedAt` | Existing key files load unchanged; missing fields default to empty/zero (both model lists empty = all models at all times) |

## Migrating from legacy naming

- `npuEnabled`, `npuSourceId`, `npuTarget`, `npuChips`, `npuUtil/npuHbm/npuTemp` are **legacy field names** for generic accelerator metrics. They remain supported; PromQL templates in `datasources[].queries` are fully customizable (default examples use `accelerator_*`).
- `vllmMode`/`vllmMatchMode`/`vllmSourceId`/`vllmTarget` are optional vLLM engine metric adapters. Set `vllmMode: "off"` for non-vLLM backends (now the default for new monitors).
- `auth` passwords in `config.json` are for bootstrap compatibility only. Prefer `AIRU_ADMIN_PASSWORD` / `AIRU_SUPER_PASSWORD` or first-run random credentials; the gateway logs a warning when plaintext `auth` passwords are present.

## Deprecation checklist for contributors

When adding config fields:
1. Add the field with a safe default in `Default*()` and normalize it (tolerate missing/null).
2. Add validation with clear errors; update `docs/config.schema.json` and `docs/CONFIGURATION.md`.
3. Add a test proving old configs still load and the new default is safe.
4. If replacing a field, keep the old field as an alias for at least one minor release and document both.
