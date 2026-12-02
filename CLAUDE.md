# Flimsi

Self-hosted workspace for publishing, organizing, and sharing Markdown and HTML documents. Go + server-rendered HTML, one container, SQLite with FTS5.

- **Layers:** `web` and `api` (JSON API `/api/v1` + MCP `/mcp`) → `service` → `store` (+ pure `bundle` package). Handlers never call `store` directly; only `store` runs SQL.
- **Visibility & Isolation:** Documents default to `private` (login required). HTML bundles render inside `<iframe sandbox="allow-scripts">` (omitting `allow-same-origin`) via signed `/raw/{ticket}/{path...}` render tickets bound to `doc.Visibility`, so flipping `public` → `private` immediately invalidates old tickets.
- **UI:** App shell templates in `internal/web/templates/` use strict CSP (`default-src 'self'; style-src 'self'; script-src 'self'`). Never add inline `style=` or `<script>` to app shell templates (`TestShellTemplatesHaveNoInlineStyleOrScript` enforces this).
- **Docs & Website:** Markdown docs live in `docs/`; the static site builder in `site/` renders the landing page and docs into `site/_site` (`.github/workflows/pages.yml` deploys to GitHub Pages on `main`).
- **Tests:** `just test`, `just lint`, `just helm`, `just site`.
- **Releases:** Conventional commits; release-please bumps version + `deploy/helm/flimsi/Chart.yaml` and publishes multi-arch `ghcr.io/chinny-labs/flimsi` + Helm chart to `oci://ghcr.io/chinny-labs/charts`.
