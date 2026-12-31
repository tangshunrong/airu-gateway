# Airu Helm Chart

```bash
helm upgrade --install airu deploy/helm/airu \
  --set image.tag=0.1.0
```

## Key values

- `config.minimal` — inline JSON config rendered into a ConfigMap; for production, pass `config.existingConfigMap` with your own `config.json`.
- `config.existingSecret` — Secret containing optional `admin-password`, `super-password` and `cluster-secret` keys.
- `cluster.enabled` — enable multi-replica control-plane sync (requires `AIRU_CLUSTER_SECRET` from `cluster-secret`).
- `persistence.enabled` — persist data dir (`config.json`, auth/API-key state, audit log, quota state). For multi-replica cluster mode use a shared/network storage or an emptyDir per replica and rely on cluster sync for control plane.
- `metrics.serviceMonitor.enabled` — create a Prometheus Operator ServiceMonitor scraping `/metrics`.
