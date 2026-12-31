# Support

Thanks for using Airu! This project is maintained by volunteers; please use the channels below so questions and reports are searchable for everyone.

## Where to ask

- **Usage questions / configuration help**: open a GitHub Discussion or a "Question" issue.
- **Bug reports**: open an issue using the bug report template and include:
  - Airu version (`airu --version`), OS/arch, deployment method (binary / Docker / systemd / Helm)
  - a minimal redacted `config.json` (remove API keys, passwords, tokens)
  - relevant logs with secrets removed (`/api/logs` or stdout)
  - expected vs actual behavior
- **Feature requests**: open an issue using the feature request template describing the problem and proposed behavior.
- **Security vulnerabilities**: do **not** open a public issue — follow [SECURITY.md](SECURITY.md) (English: [SECURITY.en.md](SECURITY.en.md)).

## Supported versions

- Latest release on the `main` branch receives bug and security fixes.
- Configuration schema version `1` remains backward compatible within the `0.x` series; see [docs/CONFIG_MIGRATION.md](docs/CONFIG_MIGRATION.md).

## Before opening an issue

1. Check the [README](README.md) (English default), [README.zh.md](README.zh.md) (简体中文) and [docs/](docs/) (English) / [docs/zh/](docs/zh/) (简体中文).
2. Run `./airu --healthcheck --host 127.0.0.1 --port 8080` and `go test ./... -count=1` if building from source.
3. Search existing issues/discussions.

## Commercial support

Airu is provided as-is under Apache-2.0 without commercial support or SLA. Your organization may self-support or contract third parties independently.
