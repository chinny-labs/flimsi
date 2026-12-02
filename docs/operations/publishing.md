# Publishing and visibility

Flimsi stores and serves **Markdown** documents and **HTML** bundles (either a single self-contained `.html` file or a multi-file `.zip` / directory bundle containing stylesheets, images, fonts, or scripts).

## Ways to publish

1. **Web workspace (`/upload`):** Sign in, choose **+ Publish brief**, and either upload a `.md`, `.html`, or `.zip` file or paste Markdown / HTML directly.
2. **CLI (`flimsi publish`):** Zip and push a local file or directory from a terminal or CI script.
3. **JSON API or MCP:** Create or update documents programmatically with a `write`-scoped Bearer token. See [JSON API](api.md) and [MCP server](mcp.md).

Every publish to an existing `slug` creates a new numbered revision (`rev 1`, `rev 2`, …) and re-indexes the document in SQLite FTS5.

## Supported bundles & entry detection

- **Size & file limits:** Up to `FLIMSI_MAX_BUNDLE_MB` uncompressed (default `25` MiB, configurable up to `200` MiB) and up to `250` files per revision.
- **Relative asset links:** Inside multi-file HTML bundles, reference stylesheets, images, and sub-pages with relative paths (`theme.css`, `assets/chart.svg`) rather than root-relative paths (`/theme.css`). Flimsi serves the bundle under `/raw/{ticket}/{rel_path}`, so relative links resolve inside the bundle automatically.
- **Entry file resolution:** If you do not specify `--entry` (CLI) or `entry_path` (API/MCP/UI), Flimsi picks the entrypoint in this order:
  1. `index.html` or `index.htm` at the bundle root
  2. A single top-level `.html` or `.htm` file
  3. `index.md`, `README.md`, or `readme.md` at the bundle root
  4. A single top-level `.md` or `.markdown` file
  5. Otherwise, the first `.html`/`.htm` (or `.md`/`.markdown`) file sorted alphabetically

## Publishing with the CLI

Build or download the `flimsi` binary and pass `--url` (or `FLIMSI_URL`) plus a `write`-scoped `--token` (or `FLIMSI_TOKEN`):

```sh
flimsi publish ./q4-roadmap \
  --url https://flimsi.example.com \
  --token flm_... \
  --slug q4-roadmap \
  --title "Q4 Engineering Roadmap" \
  --folder planning \
  --visibility private
```

When the target is a directory, `flimsi publish` zips its files in memory (skipping `.git`, `node_modules`, `.DS_Store`, and AppleDouble `._*` files) and uploads it via `PUT /api/v1/docs/{slug}`.

| Flag | Default | Notes |
| --- | --- | --- |
| `--url` | `$FLIMSI_URL` | Base URL of your Flimsi instance |
| `--token` | `$FLIMSI_TOKEN` | `write`-scoped API token (`flm_...`) |
| `--slug` | Derived from filename / `--entry` | Lowercase kebab-case (`1`–`80` chars) |
| `--title` | Derived from filename / `--entry` | Human-readable title |
| `--summary` | *(empty)* | Optional short summary shown in folder listings |
| `--folder` | *(unfiled)* | Folder slug (must already exist) |
| `--visibility` | `private` on create; unchanged on update | `private` or `public` |
| `--entry` | Auto-detected | Entry path inside a directory or `.zip` archive |

## Private vs. public visibility

Documents default to `private`. You can flip any document between `private` and `public` at `/d/{slug}` or via `PATCH /api/v1/docs/{slug}` / `set_visibility`.

- **`private`:** Requires a signed-in workspace session to view `/d/{slug}` or download `/d/{slug}/download`. Renders inside the workspace shell with folder navigation, revision history, and the bundle file manifest.
- **`public`:** Anyone with `/d/{slug}` can read the rendered document or download its archive without logging in. Flimsi renders a minimal, distraction-free reader header with no workspace sidebar, folder list, revision log, or links to private documents.
- **Immediate revocation:** HTML bundles render through short-lived HMAC-signed `/raw/{ticket}/...` URLs bound to the document's `visibility` and `current_rev`. Switching a document back from `public` to `private` immediately invalidates every previously issued render ticket with HTTP `403`.
