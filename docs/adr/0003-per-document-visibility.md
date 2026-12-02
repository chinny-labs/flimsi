# 0003. Per-document private and public visibility

- **Status:** Accepted
- **Date:** 2026-12-01

## Decision

Every document defaults to `private` (workspace session required). Flipping `visibility` to `public` opens only `/d/{slug}`, `/d/{slug}/download`, and signed `/raw/{ticket}/...` files for that document to anonymous readers, rendering a stripped-down reader header with no sidebar, folder list, revision history, or user metadata.

## Consequences

Private briefs remain completely hidden from unauthenticated visitors — querying a private slug anonymously redirects to `/login`, and public pages leak zero information about the rest of the workspace.
