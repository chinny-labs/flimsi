CREATE TABLE users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    is_admin INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);

CREATE TABLE sessions (
    token_hash TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE INDEX idx_sessions_user ON sessions(user_id);

CREATE TABLE api_tokens (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    token_prefix TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    scope TEXT NOT NULL CHECK (scope IN ('read', 'write')),
    last_used_at TEXT,
    created_at TEXT NOT NULL
);

CREATE INDEX idx_api_tokens_user ON api_tokens(user_id);

CREATE TABLE folders (
    id TEXT PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE docs (
    id TEXT PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE,
    title TEXT NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    folder_id TEXT REFERENCES folders(id) ON DELETE SET NULL,
    kind TEXT NOT NULL CHECK (kind IN ('markdown', 'html')),
    visibility TEXT NOT NULL CHECK (visibility IN ('private', 'public')) DEFAULT 'private',
    entry_path TEXT NOT NULL,
    current_rev INTEGER NOT NULL DEFAULT 1,
    pinned INTEGER NOT NULL DEFAULT 0,
    created_by TEXT NOT NULL REFERENCES users(id),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX idx_docs_folder ON docs(folder_id);
CREATE INDEX idx_docs_visibility ON docs(visibility);

CREATE TABLE doc_revisions (
    id TEXT PRIMARY KEY,
    doc_id TEXT NOT NULL REFERENCES docs(id) ON DELETE CASCADE,
    rev_num INTEGER NOT NULL,
    total_bytes INTEGER NOT NULL,
    created_by TEXT NOT NULL REFERENCES users(id),
    via_token_id TEXT REFERENCES api_tokens(id) ON DELETE SET NULL,
    created_at TEXT NOT NULL,
    UNIQUE(doc_id, rev_num)
);

CREATE TABLE doc_files (
    revision_id TEXT NOT NULL REFERENCES doc_revisions(id) ON DELETE CASCADE,
    rel_path TEXT NOT NULL,
    content_type TEXT NOT NULL,
    size_bytes INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    body BLOB NOT NULL,
    PRIMARY KEY(revision_id, rel_path)
);

CREATE VIRTUAL TABLE docs_fts USING fts5(
    doc_id UNINDEXED,
    slug,
    title,
    summary,
    body_text
);
