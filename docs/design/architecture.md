# Architecture

Flimsi is a single statically linked Go binary backed by embedded SQLite (`modernc.org/sqlite`) with FTS5 full-text search.

## Package layers

```
cmd/flimsi/          CLI entrypoints: serve, publish, healthcheck, backup, admin
internal/
  config/            Env / NAME_FILE / /data/config.env configuration loader
  buildinfo/         Version, commit SHA, and source URL metadata
  auth/              Argon2id password hashing and random token/SHA-256 helpers
  bundle/            Pure Markdown/HTML/zip validation, Goldmark rendering, text extraction
  store/             SQLite schema migrations, queries, FTS5 indexing, VACUUM INTO backup
  service/           Domain rules: setup, auth, folders, publishing, visibility, render tickets
  web/               Server-rendered HTML workspace (strict shell CSP, CSRF protection, /raw)
  api/               Bearer-token JSON REST API (/api/v1) and streamable HTTP MCP (/mcp)
```

Dependencies flow strictly downward: `web` and `api` talk only to `service`, which enforces all authorization, slug/visibility rules, and render ticket checks before calling `store`. Neither HTTP handler package ever runs SQL.

## Storage & search

`store.Open` opens SQLite in WAL mode with `foreign_keys = ON`, `busy_timeout = 5000`, and `SetMaxOpenConns(1)`. Schema migrations live in `internal/store/migrations/` and run automatically at startup.

Core tables:

- `users`, `sessions`, `api_tokens` — Argon2id passwords, SHA-256 hashed 30-day HTTP cookies, and SHA-256 hashed scoped API tokens (`read` / `write`).
- `folders`, `docs` — slug-indexed documents with `kind` (`markdown` or `html`), `visibility` (`private` or `public`), `entry_path`, `current_rev`, and `pinned`.
- `doc_revisions`, `doc_files` — immutable per-revision file blobs (`rel_path`, `content_type`, `size_bytes`, `sha256`, `body`).
- `docs_fts` — FTS5 virtual table indexing `slug`, `title`, `summary`, and extracted plain text (`bundle.ExtractText`) from Markdown or HTML entrypoints.

## Security & isolation model

- **Workspace shell CSP & CSRF:** App shell pages (`/`, `/upload`, `/d/{slug}`, `/settings`) serve `Content-Security-Policy: default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data:; frame-src 'self'; object-src 'none'; base-uri 'none'` alongside Go 1.26's `http.NewCrossOriginProtection()` on cookie routes.
- **Sandboxed HTML bundles:** HTML documents load inside `<iframe sandbox="allow-scripts">` (omitting `allow-same-origin`, so browser treats the iframe as an opaque null origin that cannot read `flimsi_session` cookies or parent DOM).
- **Signed render tickets:** The iframe loads `/raw/{ticket}/{rel_path}`. Each ticket is an HMAC-SHA256 token signed with `FLIMSI_SECRET_KEY` encoding `docID`, `rev`, `visibility`, and expiry (`2h`). Relative stylesheets, images, fonts, and sub-pages inside the bundle resolve under the same `/raw/{ticket}/` prefix, while flipping a document from `public` to `private` invalidates existing tickets immediately.
