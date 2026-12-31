# Contributing to Airu

Thanks for your interest in improving Airu!

## Development setup

- Go 1.23+ (standard library only; do not add third-party dependencies without prior discussion)
- Run `go vet ./...` and `go test ./... -count=1` before opening a PR
- Keep `gofmt` formatting (`gofmt -w .`)

## Design principles

1. **Zero external runtime dependencies** — single static binary, config via JSON, no DB/Redis/MQ required.
2. **Generic and vendor-neutral** — no organization-specific names, credentials, internal endpoints or presets.
3. **LLM-aware** — changes to scheduling, dynamic pool, queueing or thresholds should preserve per-machine scaling semantics and be covered by tests.
4. **Observable & safe** — new admin actions should be audited; sensitive values must never be logged or returned in plaintext unless explicitly one-time (API key bootstrap/create).
5. **Backward compatible config** — new config fields must have safe defaults and old configs must continue to load.

## Pull requests

- Describe the problem and the approach; link related issues.
- Add/update unit or integration tests (`go test ./...`).
- Update docs (`README.md`, `docs/`) for new config fields, APIs or behaviors.
- For security issues, do **not** open a public issue; follow [SECURITY.md](SECURITY.md).

## Commit style

Conventional commits are appreciated: `feat:`, `fix:`, `docs:`, `test:`, `chore:`.

## Developer Certificate of Origin (DCO)

By contributing, you certify that you have the right to submit the contribution under the Apache-2.0 license and agree to the [Developer Certificate of Origin 1.1](https://developercertificate.org/). Sign off every commit:

```bash
git commit -s -m "feat: add something"
```

The sign-off adds `Signed-off-by: Your Name <you@example.com>` to the commit message. A CLA is **not** required for contributions to the open-source project.

## Where to start

- Look for issues labeled `good first issue` or `help wanted`.
- Before large features, open a discussion/issue first to agree on scope and config/API compatibility (see [docs/CONFIG_MIGRATION.md](docs/CONFIG_MIGRATION.md)).
- Add tests for config normalization, validation and golden/browser behavior where applicable; CI runs `go vet`, `go test -race`, fuzz seeds, golangci-lint, govulncheck, Docker multi-arch build smoke and Helm lint/template.
