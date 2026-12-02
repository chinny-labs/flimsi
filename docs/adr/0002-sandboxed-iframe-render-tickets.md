# 0002. Cookie-isolated HTML bundles via sandboxed iframes and HMAC render tickets

- **Status:** Accepted
- **Date:** 2026-12-01

## Decision

Multi-file HTML reports need to load relative CSS, SVGs, fonts, and inline scripts without gaining access to the user's `flimsi_session` cookie or workspace DOM:

1. `/d/{slug}` renders HTML briefs inside `<iframe sandbox="allow-scripts">` — deliberately omitting `allow-same-origin` so the browser assigns an opaque null origin.
2. Bundle files are served from `/raw/{ticket}/{rel_path}`, where `{ticket}` is a short-lived HMAC-SHA256 token signed with `FLIMSI_SECRET_KEY` containing `doc_id`, `rev`, `visibility`, and expiry (`2h`).
3. When serving `/raw/{ticket}/{rel_path}`, the server verifies the HMAC signature, checks expiry, and checks that the current document revision and visibility still match the ticket.

## Consequences

Untrusted scripts inside a report cannot read session cookies or call `/settings`, relative assets inside `.zip` bundles resolve cleanly without rewriting HTML, and switching a document from `public` back to `private` revokes live render tickets at once.
