// Package store owns all SQLite persistence, schema migrations, and FTS5 indexing.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/chinny-labs/flimsi/internal/bundle"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

var (
	ErrNotFound  = errors.New("not found")
	ErrConflict  = errors.New("already exists")
	ErrLastAdmin = errors.New("cannot modify the last admin")
)

type User struct {
	ID           string
	Username     string
	DisplayName  string
	PasswordHash string
	IsAdmin      bool
	CreatedAt    time.Time
}

type Session struct {
	TokenHash string
	UserID    string
	ExpiresAt time.Time
	CreatedAt time.Time
}

type APIToken struct {
	ID          string
	UserID      string
	Name        string
	TokenPrefix string
	TokenHash   string
	Scope       string
	LastUsedAt  *time.Time
	CreatedAt   time.Time
}

type Folder struct {
	ID        string
	Slug      string
	Name      string
	DocCount  int
	CreatedAt time.Time
}

type Doc struct {
	ID         string
	Slug       string
	Title      string
	Summary    string
	FolderID   string
	FolderSlug string
	FolderName string
	Kind       string
	Visibility string
	EntryPath  string
	CurrentRev int
	Pinned     bool
	CreatedBy  string
	AuthorName string
	TotalBytes int64
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

type Revision struct {
	ID         string
	DocID      string
	RevNum     int
	TotalBytes int64
	CreatedBy  string
	AuthorName string
	ViaTokenID string
	CreatedAt  time.Time
}

type FileMeta struct {
	RelPath     string
	ContentType string
	SizeBytes   int64
	SHA256      string
}

type ListDocsFilter struct {
	FolderSlug string
	Visibility string
	Query      string
}

type UpsertDocParams struct {
	DocID      string
	RevID      string
	Slug       string
	Title      string
	Summary    string
	FolderID   string
	Visibility string
	Pinned     *bool
	UserID     string
	ViaTokenID string
	Parsed     bundle.Parsed
	Now        time.Time
}

// Store wraps a SQLite database handle.
type Store struct {
	db *sql.DB
}

// Open opens (or creates) the SQLite database at dbURL and runs migrations.
func Open(ctx context.Context, dbURL string) (*Store, error) {
	dsn := normalizeSQLitePath(dbURL)
	if dsn != ":memory:" && !strings.HasPrefix(dsn, "file:") {
		if dir := filepath.Dir(dsn); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, fmt.Errorf("create db dir: %w", err)
			}
		}
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	fullDSN := dsn + sep + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", fullDSN)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func normalizeSQLitePath(raw string) string {
	switch {
	case strings.HasPrefix(raw, "sqlite:///"):
		return "/" + strings.TrimPrefix(raw, "sqlite:///")
	case strings.HasPrefix(raw, "sqlite://"):
		return strings.TrimPrefix(raw, "sqlite://")
	default:
		return raw
	}
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version TEXT PRIMARY KEY,
			applied_at TEXT NOT NULL
		)`); err != nil {
		return err
	}
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		var exists int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, e.Name()).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			continue
		}
		b, err := migrationFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return err
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(b)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %s: %w", e.Name(), err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)`, e.Name(), formatTime(time.Now().UTC())); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// --- Users & Sessions --------------------------------------------------------

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

func (s *Store) CreateUser(ctx context.Context, u User) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO users(id, username, display_name, password_hash, is_admin, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		u.ID, u.Username, u.DisplayName, u.PasswordHash, boolInt(u.IsAdmin), formatTime(u.CreatedAt))
	return mapConstraint(err)
}

func (s *Store) UserByUsername(ctx context.Context, username string) (User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx,
		`SELECT id, username, display_name, password_hash, is_admin, created_at FROM users WHERE username = ?`, username))
}

func (s *Store) UserByID(ctx context.Context, id string) (User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx,
		`SELECT id, username, display_name, password_hash, is_admin, created_at FROM users WHERE id = ?`, id))
}

func (s *Store) scanUser(row *sql.Row) (User, error) {
	var u User
	var admin int
	var created string
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &admin, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	u.IsAdmin = admin == 1
	u.CreatedAt = parseTime(created)
	return u, nil
}

func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, username, display_name, password_hash, is_admin, created_at FROM users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		var admin int
		var created string
		if err := rows.Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &admin, &created); err != nil {
			return nil, err
		}
		u.IsAdmin = admin == 1
		u.CreatedAt = parseTime(created)
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) UpdateUserPassword(ctx context.Context, userID, hash string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, userID)
	if err != nil {
		return err
	}
	return checkAffected(res)
}

func (s *Store) SetUserAdmin(ctx context.Context, userID string, isAdmin bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var curAdmin int
	err = tx.QueryRowContext(ctx, `SELECT is_admin FROM users WHERE id = ?`, userID).Scan(&curAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if curAdmin == 1 && !isAdmin {
		var adminCount int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE is_admin = 1`).Scan(&adminCount); err != nil {
			return err
		}
		if adminCount <= 1 {
			return ErrLastAdmin
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET is_admin = ? WHERE id = ?`, boolInt(isAdmin), userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeleteUser(ctx context.Context, userID, reassignToUserID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var curAdmin int
	err = tx.QueryRowContext(ctx, `SELECT is_admin FROM users WHERE id = ?`, userID).Scan(&curAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if curAdmin == 1 {
		var adminCount int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE is_admin = 1`).Scan(&adminCount); err != nil {
			return err
		}
		if adminCount <= 1 {
			return ErrLastAdmin
		}
	}
	// Preserve documents and revisions by transferring authorship before removing the user row.
	if _, err := tx.ExecContext(ctx, `UPDATE docs SET created_by = ? WHERE created_by = ?`, reassignToUserID, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE doc_revisions SET created_by = ? WHERE created_by = ?`, reassignToUserID, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CreateSession(ctx context.Context, sess Session) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions(token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		sess.TokenHash, sess.UserID, formatTime(sess.ExpiresAt), formatTime(sess.CreatedAt))
	return err
}

func (s *Store) SessionByHash(ctx context.Context, tokenHash string) (Session, User, error) {
	var sess Session
	var u User
	var exp, sc, uc string
	var admin int
	err := s.db.QueryRowContext(ctx, `
		SELECT s.token_hash, s.user_id, s.expires_at, s.created_at,
		       u.id, u.username, u.display_name, u.password_hash, u.is_admin, u.created_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?`, tokenHash).Scan(
		&sess.TokenHash, &sess.UserID, &exp, &sc,
		&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &admin, &uc,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, User{}, ErrNotFound
	}
	if err != nil {
		return Session{}, User{}, err
	}
	sess.ExpiresAt = parseTime(exp)
	sess.CreatedAt = parseTime(sc)
	u.IsAdmin = admin == 1
	u.CreatedAt = parseTime(uc)
	return sess, u, nil
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

func (s *Store) DeleteExpiredSessions(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, formatTime(now))
	return err
}

// --- API Tokens --------------------------------------------------------------

func (s *Store) CreateToken(ctx context.Context, tok APIToken) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO api_tokens(id, user_id, name, token_prefix, token_hash, scope, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		tok.ID, tok.UserID, tok.Name, tok.TokenPrefix, tok.TokenHash, tok.Scope, formatTime(tok.CreatedAt))
	return mapConstraint(err)
}

func (s *Store) TokenByHash(ctx context.Context, hash string) (APIToken, User, error) {
	var tok APIToken
	var u User
	var lastUsed sql.NullString
	var tc, uc string
	var admin int
	err := s.db.QueryRowContext(ctx, `
		SELECT t.id, t.user_id, t.name, t.token_prefix, t.token_hash, t.scope, t.last_used_at, t.created_at,
		       u.id, u.username, u.display_name, u.password_hash, u.is_admin, u.created_at
		FROM api_tokens t
		JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = ?`, hash).Scan(
		&tok.ID, &tok.UserID, &tok.Name, &tok.TokenPrefix, &tok.TokenHash, &tok.Scope, &lastUsed, &tc,
		&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &admin, &uc,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, User{}, ErrNotFound
	}
	if err != nil {
		return APIToken{}, User{}, err
	}
	if lastUsed.Valid {
		t := parseTime(lastUsed.String)
		tok.LastUsedAt = &t
	}
	tok.CreatedAt = parseTime(tc)
	u.IsAdmin = admin == 1
	u.CreatedAt = parseTime(uc)
	return tok, u, nil
}

func (s *Store) TouchToken(ctx context.Context, tokenID string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, formatTime(now), tokenID)
	return err
}

func (s *Store) ListTokensByUser(ctx context.Context, userID string) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, name, token_prefix, token_hash, scope, last_used_at, created_at
		FROM api_tokens WHERE user_id = ? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		var tok APIToken
		var lastUsed sql.NullString
		var created string
		if err := rows.Scan(&tok.ID, &tok.UserID, &tok.Name, &tok.TokenPrefix, &tok.TokenHash, &tok.Scope, &lastUsed, &created); err != nil {
			return nil, err
		}
		if lastUsed.Valid {
			t := parseTime(lastUsed.String)
			tok.LastUsedAt = &t
		}
		tok.CreatedAt = parseTime(created)
		out = append(out, tok)
	}
	return out, rows.Err()
}

func (s *Store) DeleteToken(ctx context.Context, userID, tokenID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ? AND user_id = ?`, tokenID, userID)
	if err != nil {
		return err
	}
	return checkAffected(res)
}

// --- Folders -----------------------------------------------------------------

func (s *Store) CreateFolder(ctx context.Context, f Folder) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO folders(id, slug, name, created_at) VALUES (?, ?, ?, ?)`,
		f.ID, f.Slug, f.Name, formatTime(f.CreatedAt))
	return mapConstraint(err)
}

func (s *Store) FolderBySlug(ctx context.Context, slug string) (Folder, error) {
	var f Folder
	var created string
	err := s.db.QueryRowContext(ctx, `
		SELECT f.id, f.slug, f.name, COUNT(d.id), f.created_at
		FROM folders f LEFT JOIN docs d ON d.folder_id = f.id
		WHERE f.slug = ?
		GROUP BY f.id`, slug).Scan(&f.ID, &f.Slug, &f.Name, &f.DocCount, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Folder{}, ErrNotFound
	}
	if err != nil {
		return Folder{}, err
	}
	f.CreatedAt = parseTime(created)
	return f, nil
}

func (s *Store) ListFolders(ctx context.Context) ([]Folder, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, f.slug, f.name, COUNT(d.id), f.created_at
		FROM folders f
		LEFT JOIN docs d ON d.folder_id = f.id
		GROUP BY f.id
		ORDER BY f.name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Folder
	for rows.Next() {
		var f Folder
		var created string
		if err := rows.Scan(&f.ID, &f.Slug, &f.Name, &f.DocCount, &created); err != nil {
			return nil, err
		}
		f.CreatedAt = parseTime(created)
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) DeleteFolder(ctx context.Context, slug string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM folders WHERE slug = ?`, slug)
	if err != nil {
		return err
	}
	return checkAffected(res)
}

// --- Docs & Revisions --------------------------------------------------------

func (s *Store) UpsertDoc(ctx context.Context, p UpsertDocParams) (Doc, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Doc{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var docID string
	var curRev int
	err = tx.QueryRowContext(ctx, `SELECT id, current_rev FROM docs WHERE slug = ?`, p.Slug).Scan(&docID, &curRev)
	var folderNull sql.NullString
	if p.FolderID != "" {
		folderNull = sql.NullString{String: p.FolderID, Valid: true}
	}
	nowStr := formatTime(p.Now)
	var newRev int
	switch {
	case errors.Is(err, sql.ErrNoRows):
		docID = p.DocID
		newRev = 1
		pinned := 0
		if p.Pinned != nil && *p.Pinned {
			pinned = 1
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO docs(id, slug, title, summary, folder_id, kind, visibility, entry_path, current_rev, pinned, created_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?)`,
			docID, p.Slug, p.Title, p.Summary, folderNull, p.Parsed.Kind, p.Visibility, p.Parsed.EntryPath, pinned, p.UserID, nowStr, nowStr); err != nil {
			return Doc{}, mapConstraint(err)
		}
	case err != nil:
		return Doc{}, err
	default:
		newRev = curRev + 1
		if _, err := tx.ExecContext(ctx, `
			UPDATE docs
			SET title = ?, summary = ?, folder_id = ?, kind = ?, visibility = ?, entry_path = ?, current_rev = ?, updated_at = ?
			WHERE id = ?`,
			p.Title, p.Summary, folderNull, p.Parsed.Kind, p.Visibility, p.Parsed.EntryPath, newRev, nowStr, docID); err != nil {
			return Doc{}, err
		}
		if p.Pinned != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE docs SET pinned = ? WHERE id = ?`, boolInt(*p.Pinned), docID); err != nil {
				return Doc{}, err
			}
		}
	}

	var tokenNull sql.NullString
	if p.ViaTokenID != "" {
		tokenNull = sql.NullString{String: p.ViaTokenID, Valid: true}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO doc_revisions(id, doc_id, rev_num, total_bytes, created_by, via_token_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		p.RevID, docID, newRev, p.Parsed.TotalBytes, p.UserID, tokenNull, nowStr); err != nil {
		return Doc{}, err
	}

	for _, f := range p.Parsed.Files {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO doc_files(revision_id, rel_path, content_type, size_bytes, sha256, body)
			VALUES (?, ?, ?, ?, ?, ?)`,
			p.RevID, f.RelPath, f.ContentType, f.SizeBytes, f.SHA256, f.Body); err != nil {
			return Doc{}, err
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM docs_fts WHERE doc_id = ?`, docID); err != nil {
		return Doc{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO docs_fts(doc_id, slug, title, summary, body_text) VALUES (?, ?, ?, ?, ?)`,
		docID, p.Slug, p.Title, p.Summary, p.Parsed.BodyText); err != nil {
		return Doc{}, err
	}

	if err := tx.Commit(); err != nil {
		return Doc{}, err
	}
	return s.DocByID(ctx, docID)
}

const docSelectBase = `
	SELECT d.id, d.slug, d.title, d.summary,
	       COALESCE(d.folder_id, ''), COALESCE(f.slug, ''), COALESCE(f.name, ''),
	       d.kind, d.visibility, d.entry_path, d.current_rev, d.pinned,
	       d.created_by, u.display_name, COALESCE(r.total_bytes, 0),
	       d.created_at, d.updated_at
	FROM docs d
	LEFT JOIN folders f ON f.id = d.folder_id
	JOIN users u ON u.id = d.created_by
	LEFT JOIN doc_revisions r ON r.doc_id = d.id AND r.rev_num = d.current_rev
`

func (s *Store) DocBySlug(ctx context.Context, slug string) (Doc, error) {
	return s.scanDoc(s.db.QueryRowContext(ctx, docSelectBase+` WHERE d.slug = ?`, slug))
}

func (s *Store) DocByID(ctx context.Context, id string) (Doc, error) {
	return s.scanDoc(s.db.QueryRowContext(ctx, docSelectBase+` WHERE d.id = ?`, id))
}

func (s *Store) scanDoc(row *sql.Row) (Doc, error) {
	var d Doc
	var pinned int
	var created, updated string
	err := row.Scan(
		&d.ID, &d.Slug, &d.Title, &d.Summary,
		&d.FolderID, &d.FolderSlug, &d.FolderName,
		&d.Kind, &d.Visibility, &d.EntryPath, &d.CurrentRev, &pinned,
		&d.CreatedBy, &d.AuthorName, &d.TotalBytes, &created, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Doc{}, ErrNotFound
	}
	if err != nil {
		return Doc{}, err
	}
	d.Pinned = pinned == 1
	d.CreatedAt = parseTime(created)
	d.UpdatedAt = parseTime(updated)
	return d, nil
}

func (s *Store) ListDocs(ctx context.Context, filter ListDocsFilter) ([]Doc, error) {
	var conds []string
	var args []any
	join := ""

	if q := strings.TrimSpace(filter.Query); q != "" {
		ftsQuery := buildFTSQuery(q)
		if ftsQuery != "" {
			join = ` JOIN docs_fts ON docs_fts.doc_id = d.id`
			conds = append(conds, `docs_fts MATCH ?`)
			args = append(args, ftsQuery)
		}
	}
	if filter.FolderSlug == "_unfiled" {
		conds = append(conds, `d.folder_id IS NULL`)
	} else if filter.FolderSlug != "" {
		conds = append(conds, `f.slug = ?`)
		args = append(args, filter.FolderSlug)
	}
	if filter.Visibility != "" {
		conds = append(conds, `d.visibility = ?`)
		args = append(args, filter.Visibility)
	}

	query := docSelectBase + join
	if len(conds) > 0 {
		query += ` WHERE ` + strings.Join(conds, ` AND `)
	}
	query += ` ORDER BY d.pinned DESC, d.updated_at DESC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Doc
	for rows.Next() {
		var d Doc
		var pinned int
		var created, updated string
		if err := rows.Scan(
			&d.ID, &d.Slug, &d.Title, &d.Summary,
			&d.FolderID, &d.FolderSlug, &d.FolderName,
			&d.Kind, &d.Visibility, &d.EntryPath, &d.CurrentRev, &pinned,
			&d.CreatedBy, &d.AuthorName, &d.TotalBytes, &created, &updated,
		); err != nil {
			return nil, err
		}
		d.Pinned = pinned == 1
		d.CreatedAt = parseTime(created)
		d.UpdatedAt = parseTime(updated)
		out = append(out, d)
	}
	return out, rows.Err()
}

func buildFTSQuery(q string) string {
	terms := strings.Fields(q)
	out := make([]string, 0, len(terms))
	for _, t := range terms {
		clean := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				return r
			}
			return -1
		}, t)
		if clean != "" {
			out = append(out, `"`+clean+`"*`)
		}
	}
	return strings.Join(out, " ")
}

func (s *Store) UpdateDocMeta(ctx context.Context, docID, title, summary, folderID, visibility string, pinned bool, now time.Time) (Doc, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Doc{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var folderNull sql.NullString
	if folderID != "" {
		folderNull = sql.NullString{String: folderID, Valid: true}
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE docs
		SET title = ?, summary = ?, folder_id = ?, visibility = ?, pinned = ?, updated_at = ?
		WHERE id = ?`,
		title, summary, folderNull, visibility, boolInt(pinned), formatTime(now), docID)
	if err != nil {
		return Doc{}, err
	}
	if err := checkAffected(res); err != nil {
		return Doc{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE docs_fts SET title = ?, summary = ? WHERE doc_id = ?`, title, summary, docID); err != nil {
		return Doc{}, err
	}
	if err := tx.Commit(); err != nil {
		return Doc{}, err
	}
	return s.DocByID(ctx, docID)
}

func (s *Store) DeleteDoc(ctx context.Context, docID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `DELETE FROM docs WHERE id = ?`, docID)
	if err != nil {
		return err
	}
	if err := checkAffected(res); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM docs_fts WHERE doc_id = ?`, docID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListRevisions(ctx context.Context, docID string) ([]Revision, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.doc_id, r.rev_num, r.total_bytes, r.created_by, u.display_name, COALESCE(r.via_token_id, ''), r.created_at
		FROM doc_revisions r
		JOIN users u ON u.id = r.created_by
		WHERE r.doc_id = ?
		ORDER BY r.rev_num DESC`, docID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Revision
	for rows.Next() {
		var r Revision
		var created string
		if err := rows.Scan(&r.ID, &r.DocID, &r.RevNum, &r.TotalBytes, &r.CreatedBy, &r.AuthorName, &r.ViaTokenID, &created); err != nil {
			return nil, err
		}
		r.CreatedAt = parseTime(created)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ListRevisionFiles(ctx context.Context, docID string, revNum int) ([]FileMeta, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.rel_path, f.content_type, f.size_bytes, f.sha256
		FROM doc_files f
		JOIN doc_revisions r ON r.id = f.revision_id
		WHERE r.doc_id = ? AND r.rev_num = ?
		ORDER BY f.rel_path`, docID, revNum)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FileMeta
	for rows.Next() {
		var fm FileMeta
		if err := rows.Scan(&fm.RelPath, &fm.ContentType, &fm.SizeBytes, &fm.SHA256); err != nil {
			return nil, err
		}
		out = append(out, fm)
	}
	return out, rows.Err()
}

func (s *Store) RevisionFile(ctx context.Context, docID string, revNum int, relPath string) (FileMeta, []byte, error) {
	var fm FileMeta
	var body []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT f.rel_path, f.content_type, f.size_bytes, f.sha256, f.body
		FROM doc_files f
		JOIN doc_revisions r ON r.id = f.revision_id
		WHERE r.doc_id = ? AND r.rev_num = ? AND f.rel_path = ?`, docID, revNum, relPath).
		Scan(&fm.RelPath, &fm.ContentType, &fm.SizeBytes, &fm.SHA256, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return FileMeta{}, nil, ErrNotFound
	}
	if err != nil {
		return FileMeta{}, nil, err
	}
	return fm, body, nil
}

// Backup creates a consistent snapshot of the SQLite database using VACUUM INTO.
func (s *Store) Backup(ctx context.Context, destPath string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o750); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, destPath)
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t, _ = time.Parse(time.RFC3339, s)
	}
	return t
}

func mapConstraint(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return ErrConflict
	}
	return err
}

func checkAffected(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
