# 0004. Bearer-token JSON API and stateless MCP server on the service layer

- **Status:** Accepted
- **Date:** 2026-12-01

## Decision

Flimsi mounts `/api/v1` and opt-in `/mcp` (`FLIMSI_MCP_ENABLED=true`, off by default) side by side in `internal/api` on top of `internal/service`, sharing the same `flm_...` Bearer tokens and `read` / `write` scopes. Each `/mcp` HTTP request builds a stateless server exposing only the tools allowed by that token's scope.

## Consequences

Both `flimsi publish` (CLI) and AI assistants operate through identical service rules, visibility defaults (`private`), and FTS5 indexing, while revoking a token in `/settings` cuts off REST and MCP access immediately.
