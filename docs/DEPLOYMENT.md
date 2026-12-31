# Deployment Guide

[English](DEPLOYMENT.md) | [简体中文](zh/DEPLOYMENT.md)

> First time deploying? Read the [Quick Start](QUICKSTART.md) first. Day-to-day console operations are covered in the [User Guide](USER_GUIDE.md).

## 1. Bare Metal / systemd

```bash
# Build (or download a release artifact)
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o airu .

sudo useradd --system --home /var/lib/airu --shell /usr/sbin/nologin airu
sudo mkdir -p /opt/airu /var/lib/airu /etc/airu
sudo cp airu /opt/airu/
sudo cp configs/airu.example.json /etc/airu/config.json
sudo chown -R airu:airu /var/lib/airu
sudo cp deploy/systemd/airu.service /etc/systemd/system/
# Edit /etc/systemd/system/airu.service or /etc/airu/airu.env to configure secrets
sudo systemctl daemon-reload
sudo systemctl enable --now airu
journalctl -u airu -f
```

The systemd unit is in [deploy/systemd/airu.service](../deploy/systemd/airu.service). On first startup, if no password is configured, obtain the random initial password from the logs or `/var/lib/airu/INITIAL_CREDENTIALS.txt`.

## 2. Environment Variables

Recommended to inject via `EnvironmentFile` / K8s Secret; do not put them on the command line or commit them to the repository:

```bash
AIRU_ADMIN_USER=admin
AIRU_ADMIN_PASSWORD='<strong password>'
AIRU_SUPER_USER=superadmin
AIRU_SUPER_PASSWORD='<strong password>'
# Optional
AIRU_ADMIN_TOKEN='<management token for scripts>'
AIRU_CLUSTER_SECRET='<cluster shared secret, >=32 bytes>'
```

Credential precedence: command line/environment variables > `auth` in `config.json` > randomly generated password on first startup (written to `auth-state.json` and taking precedence over the built-in default; the built-in default is only a test-compatibility constant — be sure to configure your own passwords in production).

## 3. Docker

```bash
docker build -t airu-gateway:latest .
docker run -d --name airu -p 8080:8080 \
  -v airu-data:/var/lib/airu \
  -e AIRU_ADMIN_PASSWORD='<strong password>' \
  -e AIRU_SUPER_PASSWORD='<strong password>' \
  airu-gateway:latest
```

Or `docker compose up -d` (see [docker-compose.yml](../docker-compose.yml)). The image runs as a non-root user, with data directory `/var/lib/airu`. The container health check uses `airu --healthcheck` (probes local `/healthz`, exit code 0 when healthy), already built into the Dockerfile and compose.

## 4. Kubernetes / Helm

```bash
helm upgrade --install airu deploy/helm/airu \
  --set image.repository=ghcr.io/tangshunrong/airu-gateway --set image.tag=latest \
  --set config.existingSecret=airu-secrets
```

The chart includes a Deployment, Service, ConfigMap, ServiceMonitor (optional) and probes; for multi-replica deployments, enable `cluster` and inject `AIRU_CLUSTER_SECRET` via a Secret. See [deploy/helm/airu/README.md](../deploy/helm/airu/README.md).

## 5. Reverse Proxy and TLS

Recommended to place a TLS-terminating reverse proxy (Nginx/Envoy/Traefik) in front of Airu; when supporting SSE, disable `proxy_buffering` and increase the read timeout. Example Nginx:

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_buffering off;
    proxy_read_timeout 3600s;
}
```

## 6. First Startup and Smoke Test

```bash
curl http://127.0.0.1:8080/healthz
./airu --healthcheck --host 127.0.0.1 --port 8080   # prints ok and exits 0 when healthy
curl http://127.0.0.1:8080/v1/models
curl http://127.0.0.1:8080/metrics | head
```

On the console's "Service Instances" page, configure upstream URLs, weights, machine counts, and monitoring associations; on "Data Sources" configure Prometheus query templates; on "Model Routing" bind candidate instances; on "Scheduling Settings" adjust the dynamic connection pool/rate limiting/observability (config file import is also supported).

## 7. Upgrade and Data Persistence

The data directory contains: `config.json` (+ `.bak`), `auth-state.json`, `api-keys.json`, `quota-state.json`, `audit.jsonl`, `reports/`, `supervisor.json`, `cluster-meta.json`. Back up the data directory before upgrading; replace the binary in place and restart (`SIGTERM` triggers graceful shutdown, waiting up to the grace period for in-flight requests).

When static encryption is enabled (`encryption.enabled=true`): master key/Vault/AWS credentials are injected into the service manager via environment variables (`AIRU_MASTER_KEY`, `VAULT_ADDR`+`AIRU_VAULT_TOKEN`/`VAULT_TOKEN`, `AWS_*`) or a 0600 key file; restarts/backup restores must use the same key source, otherwise startup fails. `--check-config` also requires these environment variables. Once enabled, it is recommended to delete `config.json.bak`, which may contain old plaintext; the `--backup` archive itself is not double-encrypted and still needs to be handled as a sensitive file.
