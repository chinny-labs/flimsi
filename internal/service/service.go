// Package service implements Flimsi's business rules across auth, folders,
// documents, visibility enforcement, and signed HTML render tickets.
package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/chinny-labs/flimsi/internal/auth"
	"github.com/chinny-labs/flimsi/internal/bundle"
	"github.com/chinny-labs/flimsi/internal/store"
)

const (
	ScopeRead       = "read"
	ScopeWrite      = "write"
	SessionTTL      = 30 * 24 * time.Hour
	RenderTicketTTL = 2 * time.Hour
)

var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden")
	ErrNotFound     = store.ErrNotFound
	ErrConflict     = store.ErrConflict
)

// UserError represents a caller-fixable validation error.
type UserError struct {
	Field string
	Msg   string
}

func (e *UserError) Error() string { return e.Msg }

type tokenCtxKey struct{}

// WithToken tags ctx with the API token ID performing a mutation.
func WithToken(ctx context.Context, tokenID string) context.Context {
	return context.WithValue(ctx, tokenCtxKey{}, tokenID)
}

func tokenIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(tokenCtxKey{}).(string)
	return v
}

// Service coordinates store persistence, auth, and bundle validation.
type Service struct {
	st        *store.Store
	log       *slog.Logger
	secretKey []byte
	now       func() time.Time
}

// New constructs a Service. secretKey must be at least 32 bytes.
func New(st *store.Store, log *slog.Logger, secretKey []byte) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		st:        st,
		log:       log,
		secretKey: secretKey,
		now:       func() time.Time { return time.Now().UTC() },
	}
}

func (s *Service) Now() time.Time { return s.now() }

// --- Setup & Auth ------------------------------------------------------------

func (s *Service) NeedsSetup(ctx context.Context) (bool, error) {
	n, err := s.st.CountUsers(ctx)
	return n == 0, err
}

func (s *Service) SetupAdmin(ctx context.Context, username, displayName, password string) (store.User, error) {
	need, err := s.NeedsSetup(ctx)
	if err != nil {
		return store.User{}, err
	}
	if !need {
		return store.User{}, ErrForbidden
	}
	return s.createUser(ctx, username, displayName, password, true)
}

func (s *Service) CreateUser(ctx context.Context, actor store.User, username, displayName, password string, isAdmin bool) (store.User, error) {
	if !actor.IsAdmin {
		return store.User{}, ErrForbidden
	}
	return s.createUser(ctx, username, displayName, password, isAdmin)
}

func (s *Service) createUser(ctx context.Context, username, displayName, password string, isAdmin bool) (store.User, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	if err := bundle.ValidateSlug(username); err != nil {
		return store.User{}, &UserError{Field: "username", Msg: "username must be lowercase letters, numbers, and hyphens"}
	}
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		displayName = username
	}
	if err := auth.CheckPassword(password); err != nil {
		return store.User{}, &UserError{Field: "password", Msg: err.Error()}
	}
	hash, err := auth.Hash(password)
	if err != nil {
		return store.User{}, err
	}
	u := store.User{
		ID:           uuid.NewString(),
		Username:     username,
		DisplayName:  displayName,
		PasswordHash: hash,
		IsAdmin:      isAdmin,
		CreatedAt:    s.now(),
	}
	if err := s.st.CreateUser(ctx, u); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return store.User{}, &UserError{Field: "username", Msg: "username already exists"}
		}
		return store.User{}, err
	}
	return u, nil
}

func (s *Service) AuthenticateUser(ctx context.Context, username, password string) (store.User, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	u, err := s.st.UserByUsername(ctx, username)
	if errors.Is(err, store.ErrNotFound) {
		auth.BurnTime(password)
		return store.User{}, ErrUnauthorized
	}
	if err != nil {
		return store.User{}, err
	}
	if !auth.Verify(password, u.PasswordHash) {
		return store.User{}, ErrUnauthorized
	}
	return u, nil
}

func (s *Service) ResetPassword(ctx context.Context, username, newPassword string) error {
	if err := auth.CheckPassword(newPassword); err != nil {
		return &UserError{Field: "password", Msg: err.Error()}
	}
	u, err := s.st.UserByUsername(ctx, strings.ToLower(strings.TrimSpace(username)))
	if err != nil {
		return err
	}
	hash, err := auth.Hash(newPassword)
	if err != nil {
		return err
	}
	return s.st.UpdateUserPassword(ctx, u.ID, hash)
}

func (s *Service) ListUsers(ctx context.Context) ([]store.User, error) {
	return s.st.ListUsers(ctx)
}

func (s *Service) SetUserAdmin(ctx context.Context, actor store.User, targetUserID string, isAdmin bool) error {
	if !actor.IsAdmin {
		return ErrForbidden
	}
	err := s.st.SetUserAdmin(ctx, targetUserID, isAdmin)
	if errors.Is(err, store.ErrLastAdmin) {
		return &UserError{Field: "role", Msg: "cannot demote the last admin"}
	}
	return err
}

func (s *Service) DeleteUser(ctx context.Context, actor store.User, targetUserID string) error {
	if !actor.IsAdmin {
		return ErrForbidden
	}
	if actor.ID == targetUserID {
		return &UserError{Field: "user", Msg: "cannot delete your own signed-in account"}
	}
	err := s.st.DeleteUser(ctx, targetUserID, actor.ID)
	if errors.Is(err, store.ErrLastAdmin) {
		return &UserError{Field: "user", Msg: "cannot delete the last admin"}
	}
	return err
}

func (s *Service) CreateSession(ctx context.Context, userID string) (string, error) {
	raw := auth.NewToken()
	now := s.now()
	if err := s.st.CreateSession(ctx, store.Session{
		TokenHash: auth.HashToken(raw),
		UserID:    userID,
		ExpiresAt: now.Add(SessionTTL),
		CreatedAt: now,
	}); err != nil {
		return "", err
	}
	return raw, nil
}

func (s *Service) AuthenticateSession(ctx context.Context, rawToken string) (store.User, error) {
	if rawToken == "" {
		return store.User{}, ErrUnauthorized
	}
	hash := auth.HashToken(rawToken)
	sess, u, err := s.st.SessionByHash(ctx, hash)
	if errors.Is(err, store.ErrNotFound) {
		return store.User{}, ErrUnauthorized
	}
	if err != nil {
		return store.User{}, err
	}
	if s.now().After(sess.ExpiresAt) {
		_ = s.st.DeleteSession(ctx, hash)
		return store.User{}, ErrUnauthorized
	}
	return u, nil
}

func (s *Service) Logout(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	return s.st.DeleteSession(ctx, auth.HashToken(rawToken))
}

// --- API Tokens --------------------------------------------------------------

func (s *Service) CreateAPIToken(ctx context.Context, actor store.User, name, scope string) (raw string, meta store.APIToken, err error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", store.APIToken{}, &UserError{Field: "name", Msg: "token name is required"}
	}
	if scope != ScopeRead && scope != ScopeWrite {
		return "", store.APIToken{}, &UserError{Field: "scope", Msg: "scope must be read or write"}
	}
	raw, prefix := auth.NewAPIToken()
	tok := store.APIToken{
		ID:          uuid.NewString(),
		UserID:      actor.ID,
		Name:        name,
		TokenPrefix: prefix,
		TokenHash:   auth.HashToken(raw),
		Scope:       scope,
		CreatedAt:   s.now(),
	}
	if err := s.st.CreateToken(ctx, tok); err != nil {
		return "", store.APIToken{}, err
	}
	return raw, tok, nil
}

func (s *Service) AuthenticateAPIToken(ctx context.Context, raw string) (store.APIToken, store.User, error) {
	if !strings.HasPrefix(raw, "flm_") {
		return store.APIToken{}, store.User{}, ErrUnauthorized
	}
	tok, u, err := s.st.TokenByHash(ctx, auth.HashToken(raw))
	if errors.Is(err, store.ErrNotFound) {
		return store.APIToken{}, store.User{}, ErrUnauthorized
	}
	if err != nil {
		return store.APIToken{}, store.User{}, err
	}
	_ = s.st.TouchToken(ctx, tok.ID, s.now())
	return tok, u, nil
}

func HasScope(tok store.APIToken, need string) bool {
	if tok.Scope == ScopeWrite {
		return true
	}
	return tok.Scope == need
}

func (s *Service) ListAPITokens(ctx context.Context, userID string) ([]store.APIToken, error) {
	return s.st.ListTokensByUser(ctx, userID)
}

func (s *Service) DeleteAPIToken(ctx context.Context, userID, tokenID string) error {
	return s.st.DeleteToken(ctx, userID, tokenID)
}

// --- Folders -----------------------------------------------------------------

func (s *Service) CreateFolder(ctx context.Context, slug, name string) (store.Folder, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return store.Folder{}, &UserError{Field: "name", Msg: "folder name is required"}
	}
	if strings.TrimSpace(slug) == "" {
		slug = bundle.Slugify(name)
	} else {
		slug = strings.ToLower(strings.TrimSpace(slug))
	}
	if err := bundle.ValidateSlug(slug); err != nil {
		return store.Folder{}, &UserError{Field: "slug", Msg: err.Error()}
	}
	f := store.Folder{
		ID:        uuid.NewString(),
		Slug:      slug,
		Name:      name,
		CreatedAt: s.now(),
	}
	if err := s.st.CreateFolder(ctx, f); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return store.Folder{}, &UserError{Field: "slug", Msg: "folder slug already exists"}
		}
		return store.Folder{}, err
	}
	return f, nil
}

func (s *Service) ListFolders(ctx context.Context) ([]store.Folder, error) {
	return s.st.ListFolders(ctx)
}

func (s *Service) DeleteFolder(ctx context.Context, slug string) error {
	return s.st.DeleteFolder(ctx, slug)
}

// --- Documents ---------------------------------------------------------------

type PublishInput struct {
	Slug       string
	Title      string
	Summary    string
	FolderSlug string
	Visibility string // "" preserves existing on update, or defaults to private on create
	Pinned     *bool
	Parsed     bundle.Parsed
}

func (s *Service) PublishDoc(ctx context.Context, actor store.User, in PublishInput) (store.Doc, error) {
	slug := strings.ToLower(strings.TrimSpace(in.Slug))
	if slug == "" {
		slug = bundle.Slugify(in.Title)
	}
	if err := bundle.ValidateSlug(slug); err != nil {
		return store.Doc{}, &UserError{Field: "slug", Msg: err.Error()}
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = bundle.TitleFromName(slug)
	}
	summary := strings.TrimSpace(in.Summary)

	existing, err := s.st.DocBySlug(ctx, slug)
	isUpdate := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.Doc{}, err
	}

	vis := strings.ToLower(strings.TrimSpace(in.Visibility))
	switch vis {
	case "":
		if isUpdate {
			vis = existing.Visibility
		} else {
			vis = bundle.VisibilityPrivate
		}
	case bundle.VisibilityPrivate, bundle.VisibilityPublic:
	default:
		return store.Doc{}, &UserError{Field: "visibility", Msg: "visibility must be private or public"}
	}

	var folderID string
	if fs := strings.TrimSpace(in.FolderSlug); fs != "" && fs != "_unfiled" {
		f, err := s.st.FolderBySlug(ctx, fs)
		if errors.Is(err, store.ErrNotFound) {
			return store.Doc{}, &UserError{Field: "folder", Msg: "folder not found"}
		}
		if err != nil {
			return store.Doc{}, err
		}
		folderID = f.ID
	} else if fs == "" && isUpdate {
		folderID = existing.FolderID
	}

	if summary == "" && isUpdate {
		summary = existing.Summary
	}

	return s.st.UpsertDoc(ctx, store.UpsertDocParams{
		DocID:      uuid.NewString(),
		RevID:      uuid.NewString(),
		Slug:       slug,
		Title:      title,
		Summary:    summary,
		FolderID:   folderID,
		Visibility: vis,
		Pinned:     in.Pinned,
		UserID:     actor.ID,
		ViaTokenID: tokenIDFrom(ctx),
		Parsed:     in.Parsed,
		Now:        s.now(),
	})
}

func (s *Service) ListDocs(ctx context.Context, filter store.ListDocsFilter) ([]store.Doc, error) {
	return s.st.ListDocs(ctx, filter)
}

func (s *Service) DocBySlug(ctx context.Context, slug string) (store.Doc, error) {
	return s.st.DocBySlug(ctx, slug)
}

func (s *Service) UpdateDocMeta(ctx context.Context, slug, title, summary, folderSlug, visibility string, pinned bool) (store.Doc, error) {
	doc, err := s.st.DocBySlug(ctx, slug)
	if err != nil {
		return store.Doc{}, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return store.Doc{}, &UserError{Field: "title", Msg: "title is required"}
	}
	vis := strings.ToLower(strings.TrimSpace(visibility))
	if vis != bundle.VisibilityPrivate && vis != bundle.VisibilityPublic {
		return store.Doc{}, &UserError{Field: "visibility", Msg: "visibility must be private or public"}
	}
	var folderID string
	if fs := strings.TrimSpace(folderSlug); fs != "" && fs != "_unfiled" {
		f, err := s.st.FolderBySlug(ctx, fs)
		if errors.Is(err, store.ErrNotFound) {
			return store.Doc{}, &UserError{Field: "folder", Msg: "folder not found"}
		}
		if err != nil {
			return store.Doc{}, err
		}
		folderID = f.ID
	}
	return s.st.UpdateDocMeta(ctx, doc.ID, title, strings.TrimSpace(summary), folderID, vis, pinned, s.now())
}

func (s *Service) SetVisibility(ctx context.Context, slug, visibility string) (store.Doc, error) {
	doc, err := s.st.DocBySlug(ctx, slug)
	if err != nil {
		return store.Doc{}, err
	}
	return s.UpdateDocMeta(ctx, slug, doc.Title, doc.Summary, doc.FolderSlug, visibility, doc.Pinned)
}

func (s *Service) DeleteDoc(ctx context.Context, slug string) error {
	doc, err := s.st.DocBySlug(ctx, slug)
	if err != nil {
		return err
	}
	return s.st.DeleteDoc(ctx, doc.ID)
}

func (s *Service) ListRevisions(ctx context.Context, docID string) ([]store.Revision, error) {
	return s.st.ListRevisions(ctx, docID)
}

func (s *Service) ListRevisionFiles(ctx context.Context, docID string, rev int) ([]store.FileMeta, error) {
	return s.st.ListRevisionFiles(ctx, docID, rev)
}

func (s *Service) RevisionFile(ctx context.Context, docID string, rev int, relPath string) (store.FileMeta, []byte, error) {
	clean, err := bundle.CleanRelPath(relPath)
	if err != nil {
		return store.FileMeta{}, nil, ErrNotFound
	}
	return s.st.RevisionFile(ctx, docID, rev, clean)
}

// MintRenderTicket creates a short-lived signed URL ticket bound to the doc's
// ID, revision, and current visibility.
func (s *Service) MintRenderTicket(doc store.Doc) string {
	return auth.SignRenderTicket(s.secretKey, doc.ID, doc.CurrentRev, doc.Visibility, s.now(), RenderTicketTTL)
}

// ServeBundleFile validates a signed render ticket, confirms the live doc still
// matches the ticket's visibility (so flipping public -> private immediately
// revokes old public tickets), and returns the requested file.
func (s *Service) ServeBundleFile(ctx context.Context, ticket, relPath string) (store.FileMeta, []byte, error) {
	rt, err := auth.VerifyRenderTicket(s.secretKey, ticket, s.now())
	if err != nil {
		return store.FileMeta{}, nil, ErrForbidden
	}
	doc, err := s.st.DocByID(ctx, rt.DocID)
	if err != nil {
		return store.FileMeta{}, nil, err
	}
	if doc.Visibility != rt.Visibility {
		return store.FileMeta{}, nil, ErrForbidden
	}
	clean, err := bundle.CleanRelPath(relPath)
	if err != nil {
		return store.FileMeta{}, nil, ErrNotFound
	}
	return s.st.RevisionFile(ctx, doc.ID, rt.Rev, clean)
}

func (s *Service) Backup(ctx context.Context, destPath string) error {
	return s.st.Backup(ctx, destPath)
}
