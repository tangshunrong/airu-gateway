# 部署指南

[English](../DEPLOYMENT.md) | 简体中文

> 首次部署？建议先阅读 [快速开始](QUICKSTART.md)；控制台日常操作见 [用户手册](USER_GUIDE.md)。

## 1. 裸机 / systemd

```bash
# 构建（或下载发布产物）
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o airu .

sudo useradd --system --home /var/lib/airu --shell /usr/sbin/nologin airu
sudo mkdir -p /opt/airu /var/lib/airu /etc/airu
sudo cp airu /opt/airu/
sudo cp configs/airu.example.json /etc/airu/config.json
sudo chown -R airu:airu /var/lib/airu
sudo cp deploy/systemd/airu.service /etc/systemd/system/
# 编辑 /etc/systemd/system/airu.service 或 /etc/airu/airu.env 配置密钥
sudo systemctl daemon-reload
sudo systemctl enable --now airu
journalctl -u airu -f
```

systemd 单元见 [deploy/systemd/airu.service](../../deploy/systemd/airu.service)。首次启动若未配置密码，从日志或 `/var/lib/airu/INITIAL_CREDENTIALS.txt` 获取随机初始密码。

## 2. 环境变量

推荐通过 `EnvironmentFile` / K8s Secret 注入，不要写进命令行或提交到仓库：

```bash
AIRU_ADMIN_USER=admin
AIRU_ADMIN_PASSWORD='<强密码>'
AIRU_SUPER_USER=superadmin
AIRU_SUPER_PASSWORD='<强密码>'
# 可选
AIRU_ADMIN_TOKEN='<脚本用管理令牌>'
AIRU_CLUSTER_SECRET='<集群共享密钥，>=32字节>'
```

凭据优先级：命令行/环境变量 > `config.json` 的 `auth` > 首次启动自动生成的随机密码（写入 `auth-state.json` 后优先于内置默认值；内置默认仅作为测试兼容常量，生产请务必配置自己的密码）。

## 3. Docker

```bash
docker build -t airu-gateway:latest .
docker run -d --name airu -p 8080:8080 \
  -v airu-data:/var/lib/airu \
  -e AIRU_ADMIN_PASSWORD='<强密码>' \
  -e AIRU_SUPER_PASSWORD='<强密码>' \
  airu-gateway:latest
```

或 `docker compose up -d`（见 [docker-compose.yml](../../docker-compose.yml)）。镜像以非 root 用户运行，数据目录 `/var/lib/airu`。容器健康检查使用 `airu --healthcheck`（探测本机 `/healthz`，健康退出码 0），Dockerfile 与 compose 已内置。

## 4. Kubernetes / Helm

```bash
helm upgrade --install airu deploy/helm/airu \
  --set image.repository=ghcr.io/tangshunrong/airu-gateway --set image.tag=latest \
  --set config.existingSecret=airu-secrets
```

Chart 包含 Deployment、Service、ConfigMap、ServiceMonitor（可选）与探针；多副本部署请启用 `cluster` 并通过 Secret 注入 `AIRU_CLUSTER_SECRET`。详见 [deploy/helm/airu/README.md](../../deploy/helm/airu/README.md)。

## 5. 反向代理与 TLS

建议在 Airu 前放置 TLS 终止反向代理（Nginx/Envoy/Traefik），支持 SSE 时关闭 `proxy_buffering` 并调大读超时。示例 Nginx：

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

## 6. 首次启动与冒烟

```bash
curl http://127.0.0.1:8080/healthz
./airu --healthcheck --host 127.0.0.1 --port 8080   # 健康时输出 ok，退出码 0
curl http://127.0.0.1:8080/v1/models
curl http://127.0.0.1:8080/metrics | head
```

在控制台「服务实例」配置上游 URL、权重、机器数与监控关联；「数据源」配置 Prometheus 查询模板；「模型路由」绑定候选实例；「调度设置」调整动态连接池/限流/可观测性（配置文件导入也支持）。

## 7. 升级与数据持久化

数据目录包含：`config.json`（+ `.bak`）、`auth-state.json`、`api-keys.json`、`quota-state.json`、`audit.jsonl`、`reports/`、`supervisor.json`、`cluster-meta.json`。升级前备份数据目录；二进制原地替换后重启即可（`SIGTERM` 优雅停止，等待在途请求至多 grace 时间）。

启用静态加密（`encryption.enabled=true`）时：主密钥/Vault/AWS 凭据通过环境变量（`AIRU_MASTER_KEY`、`VAULT_ADDR`+`AIRU_VAULT_TOKEN`/`VAULT_TOKEN`、`AWS_*`）或 0600 密钥文件注入服务管理器；重启/恢复备份必须使用同一密钥源，否则启动失败。`--check-config` 同样需要这些环境变量。启用后建议删除可能含旧明文的 `config.json.bak`；`--backup` 归档本身不二次加密，仍需按敏感文件保管。
