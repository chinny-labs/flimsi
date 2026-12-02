# 0001. One container; Go, server-rendered HTML, and SQLite with FTS5

- **Status:** Accepted
- **Date:** 2026-12-01

## Decision

Flimsi ships as a single non-root container (`CGO_ENABLED=0` Go binary) embedding web templates, static CSS, migrations, and SQLite (`modernc.org/sqlite`) with FTS5 full-text search. Uploaded files are stored as revision rows inside the same SQLite database rather than on a separate filesystem tree.

## Consequences

Backup and restore is one file (`flimsi backup` using `VACUUM INTO`), multi-arch builds need no C toolchain, and HTML/Markdown text is searchable immediately on publish. The trade-off is single-writer scaling (`replicaCount: 1` on a block-backed volume) and keeping bundle sizes bounded (`FLIMSI_MAX_BUNDLE_MB`, default 25 MiB).
