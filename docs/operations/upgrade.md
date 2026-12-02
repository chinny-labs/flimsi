# Upgrade

Flimsi embeds its SQLite schema migrations into the binary and applies any pending migrations automatically at startup.

## Before you upgrade

1. Take an online SQLite snapshot with `flimsi backup` (see [Backup and restore](backup-restore.md)).
2. Check the [GitHub Releases](https://github.com/chinny-labs/flimsi/releases) notes for any configuration changes.

## Docker Compose

```sh
docker compose pull
docker compose up -d
docker compose logs -f flimsi
```

Verify `GET /healthz` returns `ok` and `GET /readyz` returns `ready`.

## Kubernetes (Helm)

Because SQLite runs with `replicaCount: 1` and `strategy.type: Recreate`, Helm terminates the old pod before starting the new version so only one writer ever opens `/data/flimsi.db`.

```sh
helm upgrade flimsi oci://ghcr.io/chinny-labs/charts/flimsi --version <new-version> \
  --namespace flimsi \
  --reuse-values
kubectl rollout status -n flimsi deploy/flimsi
```

If you did not set `secretKey.value` or `secretKey.existingSecret`, keep `--reuse-values` or preserve the generated Secret so existing HTML render ticket keys stay consistent across restarts.
