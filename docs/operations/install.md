# Install

Flimsi is a single non-root distroless container (`ghcr.io/chinny-labs/flimsi`, `linux/amd64` and `linux/arm64`) backed by SQLite with FTS5 full-text search on a `/data` volume.

Put it behind a TLS reverse proxy (Caddy, Traefik, or a Kubernetes Ingress / Gateway). Sessions use `Secure` cookies, so plain HTTP only works with `FLIMSI_INSECURE_COOKIES=true` for local trials.

## Docker Compose

```sh
mkdir flimsi && cd flimsi
curl -fsSLO https://raw.githubusercontent.com/chinny-labs/flimsi/main/deploy/compose/compose.yaml
openssl rand -base64 32 > flimsi_key.txt
docker compose up -d
docker compose logs flimsi | grep setup_token
```

Open `https://<your host>/setup`, paste the `setup_token` from the logs, and create the first admin user. A fresh setup token is logged on each startup until an admin account exists; once created, `/setup` closes permanently.

## Kubernetes (Helm)

```sh
helm install flimsi oci://ghcr.io/chinny-labs/charts/flimsi --version 0.2.0 \
  --namespace flimsi --create-namespace \
  --set baseURL=https://flimsi.example.com \
  --set persistence.storageClass=local-path \
  --set mcp.enabled=true
kubectl logs -n flimsi deploy/flimsi | grep setup_token
```

- Because Flimsi embeds SQLite, the chart enforces `replicaCount: 1` with the `Recreate` deployment strategy on a `ReadWriteOnce` claim. Use a block-backed storage class (`local-path`, Longhorn, Ceph RBD) — never NFS or SMB, where SQLite WAL locking can corrupt the database.
- The container runs as UID `65532` with `readOnlyRootFilesystem: true` and all Linux capabilities dropped; `/data` and `/tmp` are the only writable mounts.
- If `secretKey.value` and `secretKey.existingSecret` are unset, the chart generates a random 32-byte key in a Kubernetes Secret and preserves it across upgrades via `lookup`.
- Expose the service with `ingress.enabled=true` or your own Gateway / IngressRoute pointing at port `80` (`targetPort: http`). See [`deploy/helm/flimsi/values.yaml`](../../deploy/helm/flimsi/values.yaml) for every chart value.

## Configuration

Every setting is an environment variable, or `NAME_FILE` pointing at a file containing the value (for Docker and Kubernetes secrets). If `/data/config.env` exists, it supplies defaults that real environment variables override.

| Variable | Default | Notes |
| --- | --- | --- |
| `FLIMSI_DATABASE_URL` | `sqlite:///data/flimsi.db` | SQLite database file path or `sqlite://` URI |
| `FLIMSI_SECRET_KEY` | *(auto in `/data/secret.key`)* | 32+ random bytes, base64 (`openssl rand -base64 32`). Signs HTML render tickets |
| `FLIMSI_BASE_URL` | *(none)* | External base URL, returned in API and MCP `url` fields (`https://flimsi.example.com`) |
| `FLIMSI_LISTEN` | `:8080` | HTTP listen address |
| `FLIMSI_TRUSTED_PROXIES` | *(none)* | Comma- or space-separated proxy CIDRs or IPs |
| `FLIMSI_INSECURE_COOKIES` | `false` | Set `true` only for plain-HTTP local testing without TLS |
| `FLIMSI_MCP_ENABLED` | `false` | Enable the streamable HTTP [MCP server](mcp.md) at `/mcp` |
| `FLIMSI_MAX_BUNDLE_MB` | `25` | Maximum uncompressed bundle upload size in MiB (`1` to `200`) |
| `FLIMSI_LOG_FORMAT` | `json` | `json` or `text` |
| `FLIMSI_DEBUG` | *(unset)* | Non-empty enables debug logging |
| `TZ` | `UTC` | Valid IANA time zone name |

Health probes are exposed without authentication at `GET /healthz` (liveness) and `GET /readyz` (database connectivity).
