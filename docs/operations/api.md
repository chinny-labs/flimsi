# JSON API

Flimsi exposes a Bearer-token JSON API under `/api/v1` for CI pipelines, scripts, and automation.

## Authentication & scopes

Signed-in users mint and revoke API tokens (`flm_...`) on **Settings → Tokens & Users** (`/settings`). Raw tokens are shown once at creation; the database stores only the prefix and SHA-256 hash.

Send tokens in the `Authorization` header:

```sh
Authorization: Bearer flm_...
```

| Scope | Allowed operations |
| --- | --- |
| `read` | List folders, list/search documents, inspect document metadata and file manifests |
| `write` | Everything in `read`, plus create folders, publish/update/delete documents, and toggle visibility |

## Endpoints

### Folders

- `GET /api/v1/folders` *(scope: `read`)* — lists all folders and their document counts:
  ```json
  {
    "folders": [
      { "id": "...", "slug": "reports", "name": "Reports", "doc_count": 3 }
    ]
  }
  ```
- `POST /api/v1/folders` *(scope: `write`)* — creates a folder (`slug` is optional and derived from `name` if omitted):
  ```sh
  curl -fsS -X POST https://flimsi.example.com/api/v1/folders \
    -H "Authorization: Bearer flm_..." \
    -H "Content-Type: application/json" \
    -d '{"name": "Architecture", "slug": "architecture"}'
  ```

### List & search documents

- `GET /api/v1/docs` *(scope: `read`)* — optional query parameters:
  - `folder`: filter by folder slug (`_unfiled` for unfiled documents)
  - `visibility`: `private` or `public`
  - `q`: SQLite FTS5 full-text search across slug, title, summary, and body text

### Get document details

- `GET /api/v1/docs/{slug}` *(scope: `read`)* — returns `doc` metadata and the current revision's `files` manifest (`rel_path`, `content_type`, `size_bytes`, `sha256`).

### Publish or update a document (`PUT /api/v1/docs/{slug}`)

`PUT /api/v1/docs/{slug}` *(scope: `write`)* creates the document on first publish or appends a new revision if `{slug}` already exists. Documents default to `visibility: "private"` on creation; when updating an existing document, omitting `visibility` preserves the current visibility.

**Option A: JSON single-file or multi-file bundle (`application/json`)**

Pass either `content` (+ optional `filename`) for a single Markdown/HTML document, or `files` (map of relative paths to file text) + optional `entry_path` for multi-file bundles:

```sh
curl -fsS -X PUT https://flimsi.example.com/api/v1/docs/q4-brief \
  -H "Authorization: Bearer flm_..." \
  -H "Content-Type: application/json" \
  -d '{
    "title": "Q4 Brief",
    "summary": "Quarterly status report",
    "folder": "reports",
    "visibility": "private",
    "entry_path": "index.html",
    "files": {
      "index.html": "<!doctype html><link rel=\"stylesheet\" href=\"style.css\"><h1>Q4</h1>",
      "style.css": "body { font-family: sans-serif; }"
    }
  }'
```

**Option B: File or `.zip` upload (`multipart/form-data`)**

Upload a `.md`, `.html`, or `.zip` archive in the `file` form field alongside optional `title`, `summary`, `folder`, `visibility`, `entry_path`, and `pinned` fields:

```sh
curl -fsS -X PUT https://flimsi.example.com/api/v1/docs/q4-brief \
  -H "Authorization: Bearer flm_..." \
  -F file=@bundle.zip \
  -F title="Q4 Brief" \
  -F folder=reports \
  -F visibility=private
```

### Update metadata & visibility (`PATCH /api/v1/docs/{slug}`)

`PATCH /api/v1/docs/{slug}` *(scope: `write`)* updates any subset of `title`, `summary`, `folder`, `visibility`, or `pinned` without creating a new revision:

```sh
curl -fsS -X PATCH https://flimsi.example.com/api/v1/docs/q4-brief \
  -H "Authorization: Bearer flm_..." \
  -H "Content-Type: application/json" \
  -d '{"visibility": "public", "pinned": true}'
```

### Delete a document (`DELETE /api/v1/docs/{slug}`)

`DELETE /api/v1/docs/{slug}` *(scope: `write`)* removes the document and all of its revisions and files (`{"deleted": true}`).

## Error responses

Errors return JSON with an `error` machine code, human-readable `message`, and optional `field`:

```json
{
  "error": "validation_error",
  "message": "slug must be lowercase letters, numbers, and hyphens (1-80 chars)",
  "field": "slug"
}
```

Status codes: `400` malformed request, `401` missing/invalid token, `403` insufficient scope, `404` not found, `409` conflict (duplicate folder slug), `413` bundle exceeds `FLIMSI_MAX_BUNDLE_MB`, `422` validation or bundle error.
