# Flimsi

A lightweight, self-hosted workspace for publishing, organizing, and sharing **Markdown** and **HTML** briefs (single files or multi-file HTML + CSS/asset bundles) without deploying separate static sites or emailing raw `.html` files.

**[Website and docs →](https://chinny-labs.github.io/flimsi/)**

## Features
- **Markdown & HTML Bundles:** Upload `.md`, `.html`, or `.zip` bundles (with CSS/images), or paste directly in the browser. Automatically tracks revision history and indexes content with SQLite FTS5 full-text search.
- **Private & Public Per-Document Toggle:** Documents default to `private` (login required). Flip any brief to `public` to share a clean, distraction-free reader URL with zero login required—no workspace sidebar or private documents exposed.
- **Cookie-Isolated HTML Rendering:** Uploaded HTML reports render inside an origin-isolated sandboxed iframe (`sandbox="allow-scripts"`) served over short-lived HMAC-signed render tickets, preventing untrusted scripts from touching session cookies while keeping relative stylesheets and inline SVGs working.
- **CLI, REST API & MCP Server:** Publish straight from a folder or script via `flimsi publish`, `/api/v1/docs/{slug}`, or the stateless streamable HTTP MCP server at `/mcp`.
- **Single Container + SQLite:** Runs as one non-root distroless container (`:8080`) with zero external database dependencies.

## Quickstart (Docker Compose)

```bash
mkdir flimsi && cd flimsi
curl -fsSLO https://raw.githubusercontent.com/chinny-labs/flimsi/main/deploy/compose/compose.yaml
openssl rand -base64 32 > flimsi_key.txt
docker compose up -d
docker compose logs flimsi | grep setup_token
```

Open `https://<host>/setup`, paste the `setup_token`, and create your admin account.

> Sessions use `Secure` cookies, so put Flimsi behind a TLS reverse proxy (Caddy, Traefik, or a Kubernetes Gateway). For plain-HTTP local testing, set `FLIMSI_INSECURE_COOKIES: "true"`.

See [docs/operations](docs/operations/install.md) for [install](docs/operations/install.md), [publishing & visibility](docs/operations/publishing.md), [upgrade](docs/operations/upgrade.md), [backup & restore](docs/operations/backup-restore.md), [JSON API](docs/operations/api.md), [MCP server](docs/operations/mcp.md), [troubleshooting](docs/operations/troubleshooting.md), and [architecture](docs/design/architecture.md).

## Publishing from CLI

```bash
go build -o bin/flimsi ./cmd/flimsi

./bin/flimsi publish ./my-report-dir \
  --url http://127.0.0.1:8080 \
  --token flm_... \
  --slug q4-brief \
  --folder reports \
  --visibility private
```

## REST API & MCP

Authenticate with `Authorization: Bearer flm_...` (`read` or `write` scope):

- `GET /api/v1/folders`, `POST /api/v1/folders`
- `GET /api/v1/docs?folder=&visibility=&q=`
- `GET /api/v1/docs/{slug}`
- `PUT /api/v1/docs/{slug}` (`application/json` or `multipart/form-data`)
- `PATCH /api/v1/docs/{slug}`
- `DELETE /api/v1/docs/{slug}`
- `POST /mcp` (enable with `FLIMSI_MCP_ENABLED=true`): exposes `list_folders`, `list_docs`, `search_docs`, `get_doc`, `create_folder`, `publish_doc`, `set_visibility`, and `delete_doc`.

## Kubernetes (Helm)

```bash
helm install flimsi oci://ghcr.io/chinny-labs/charts/flimsi --version 0.2.0 \
  --namespace flimsi --create-namespace \
  --set baseURL=https://flimsi.example.com \
  --set persistence.storageClass=local-path \
  --set mcp.enabled=true
```

## Development

```bash
just run    # http://localhost:8080, SQLite in ./data
just test   # unit and integration tests with -race
just lint   # gofmt check and go vet
just helm   # lint and render the Helm chart
just site   # build site/ + docs/ into site/_site and check links
```

The documentation site in `site/` renders the Markdown under `docs/` and publishes to [GitHub Pages](https://chinny-labs.github.io/flimsi/) via `.github/workflows/pages.yml`. In repository settings, set **Settings → Pages → Source** to **GitHub Actions**.

## License

[AGPL-3.0-only](LICENSE)
