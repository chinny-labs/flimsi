# MCP server (for AI tools)

Flimsi includes a stateless, streamable HTTP [Model Context Protocol](https://modelcontextprotocol.io) server at `/mcp` so assistants like Claude can search existing briefs and publish new Markdown or multi-file HTML reports directly into your workspace.

It is **off by default**.

## Turn it on

1. Set `FLIMSI_MCP_ENABLED=true` (Compose: `environment`; Helm: `--set mcp.enabled=true`) and restart Flimsi.
2. Open **Settings → Tokens & Users** (`/settings`) and mint an API token (`flm_...`) with `read` or `write` scope.
3. Point your MCP client at `https://flimsi.example.com/mcp` with `Authorization: Bearer flm_...`.

For Claude Code:

```sh
claude mcp add --transport http flimsi https://flimsi.example.com/mcp \
  --header "Authorization: Bearer flm_..."
```

Every MCP HTTP request authenticates against the Bearer token and builds a scoped server for that request. Revoking a token in `/settings` takes effect immediately.

## Tools by token scope

Tools outside a token's scope are neither listed nor callable.

| Scope | Tools | Description |
| --- | --- | --- |
| `read` | `list_folders` | List all folders and document counts |
| `read` | `list_docs` | List documents filtered by `folder`, `visibility`, or `query` |
| `read` | `search_docs` | SQLite FTS5 full-text search across briefs |
| `read` | `get_doc` | Read metadata and current file manifest for a document slug |
| `write` | `create_folder` | Create a workspace folder |
| `write` | `publish_doc` | Create or update a Markdown or multi-file HTML brief (defaults to `private`) |
| `write` | `set_visibility` | Toggle a document between `private` (login required) and `public` (anonymous link) |
| `write` | `delete_doc` | Permanently delete a document and all its revisions |

`write` tokens also expose all `read` tools.

## Publishing HTML bundles from an agent

Agents can pass a single Markdown/HTML string in `content` (with `filename`, e.g. `brief.md`) or a complete multi-file bundle in `files` (`map[string]string` of relative paths to file contents, plus `entry_path`):

- New documents default to `visibility: "private"` unless the caller explicitly requests `"public"`.
- Uploaded HTML renders inside Flimsi's cookie-isolated `<iframe sandbox="allow-scripts">`, so multi-file stylesheets and inline SVGs work safely without risking workspace session cookies.
- Keep `FLIMSI_BASE_URL` set so `publish_doc` returns full shareable URLs (`https://flimsi.example.com/d/<slug>`) instead of relative paths.
