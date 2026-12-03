// Package web serves Flimsi's HTML UI, static assets, and cookie-isolated
// bundle preview routes.
package web

import (
	"archive/zip"
	"bytes"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/chinny-labs/flimsi/internal/buildinfo"
	"github.com/chinny-labs/flimsi/internal/bundle"
	"github.com/chinny-labs/flimsi/internal/service"
	"github.com/chinny-labs/flimsi/internal/store"
)

//go:embed static/* templates/*.html
var contentFS embed.FS

const (
	sessionCookieName = "flimsi_session"
	shellCSP          = "default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data:; frame-src 'self'; object-src 'none'; base-uri 'none'"
)

type Server struct {
	svc             *service.Service
	log             *slog.Logger
	tmpl            *template.Template
	staticHandler   http.Handler
	insecureCookies bool
	maxBundleBytes  int64

	setupMu    sync.Mutex
	setupToken string
}

type Options struct {
	SetupToken      string
	InsecureCookies bool
	MaxBundleBytes  int64
	Log             *slog.Logger
}

func NewServer(svc *service.Service, opts Options) (*Server, error) {
	tmpl, err := template.ParseFS(contentFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	subStatic, err := fs.Sub(contentFS, "static")
	if err != nil {
		return nil, err
	}
	maxBytes := opts.MaxBundleBytes
	if maxBytes <= 0 {
		maxBytes = bundle.DefaultMaxBytes
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		svc:             svc,
		log:             log,
		tmpl:            tmpl,
		staticHandler:   http.StripPrefix("/static/", http.FileServer(http.FS(subStatic))),
		insecureCookies: opts.InsecureCookies,
		maxBundleBytes:  maxBytes,
		setupToken:      opts.SetupToken,
	}, nil
}

// Handler mounts the web UI, API, optional MCP endpoint, and raw bundle routes.
func (s *Server) Handler(apiHandler, mcpHandler http.Handler) http.Handler {
	webMux := http.NewServeMux()
	webMux.Handle("GET /static/", s.staticHandler)
	webMux.HandleFunc("GET /healthz", s.handleHealthz)
	webMux.HandleFunc("GET /readyz", s.handleReadyz)

	webMux.HandleFunc("GET /setup", s.handleSetupGet)
	webMux.HandleFunc("POST /setup", s.handleSetupPost)
	webMux.HandleFunc("GET /login", s.handleLoginGet)
	webMux.HandleFunc("POST /login", s.handleLoginPost)
	webMux.HandleFunc("POST /logout", s.handleLogout)

	webMux.HandleFunc("GET /", s.withShellCSP(s.handleIndex))
	webMux.HandleFunc("GET /upload", s.withShellCSP(s.requireUser(s.handleUploadGet)))
	webMux.HandleFunc("POST /upload", s.withShellCSP(s.requireUser(s.handleUploadPost)))
	webMux.HandleFunc("POST /folders", s.withShellCSP(s.requireUser(s.handleCreateFolder)))
	webMux.HandleFunc("GET /settings", s.withShellCSP(s.requireUser(s.handleSettingsGet)))
	webMux.HandleFunc("POST /settings/tokens", s.withShellCSP(s.requireUser(s.handleCreateToken)))
	webMux.HandleFunc("POST /settings/tokens/{id}/delete", s.withShellCSP(s.requireUser(s.handleDeleteToken)))
	webMux.HandleFunc("POST /settings/users", s.withShellCSP(s.requireUser(s.handleCreateUser)))
	webMux.HandleFunc("POST /settings/users/{id}/role", s.withShellCSP(s.requireUser(s.handleUpdateUserRole)))
	webMux.HandleFunc("POST /settings/users/{id}/delete", s.withShellCSP(s.requireUser(s.handleDeleteUser)))

	webMux.HandleFunc("GET /d/{slug}", s.withShellCSP(s.handleDocGet))
	webMux.HandleFunc("POST /d/{slug}/visibility", s.withShellCSP(s.requireUser(s.handleDocVisibility)))
	webMux.HandleFunc("POST /d/{slug}/meta", s.withShellCSP(s.requireUser(s.handleDocMeta)))
	webMux.HandleFunc("POST /d/{slug}/delete", s.withShellCSP(s.requireUser(s.handleDocDelete)))
	webMux.HandleFunc("GET /d/{slug}/download", s.handleDocDownload)

	// Isolated HTML bundle file serving (signed ticket, no restrictive CSP).
	webMux.HandleFunc("GET /raw/{ticket}/{path...}", s.handleRawFile)

	// Go 1.26 Sec-Fetch-Site / Origin cross-origin protection for cookie routes.
	csrfMux := http.NewCrossOriginProtection().Handler(webMux)

	root := http.NewServeMux()
	if apiHandler != nil {
		root.Handle("/api/", apiHandler)
	}
	if mcpHandler != nil {
		root.Handle("/mcp", mcpHandler)
	}
	root.Handle("/", csrfMux)
	return root
}

func (s *Server) withShellCSP(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", shellCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		next(w, r)
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if _, err := s.svc.NeedsSetup(r.Context()); err != nil {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ready\n"))
}

// --- Session & Auth helpers --------------------------------------------------

func (s *Server) currentUser(r *http.Request) (store.User, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return store.User{}, false
	}
	u, err := s.svc.AuthenticateSession(r.Context(), c.Value)
	if err != nil {
		return store.User{}, false
	}
	return u, true
}

func (s *Server) requireUser(next func(http.ResponseWriter, *http.Request, store.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		need, err := s.svc.NeedsSetup(r.Context())
		if err == nil && need {
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		u, ok := s.currentUser(r)
		if !ok {
			http.Redirect(w, r, "/login?next="+safeNext(r.URL.RequestURI()), http.StatusSeeOther)
			return
		}
		next(w, r, u)
	}
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   !s.insecureCookies,
		MaxAge:   int(service.SessionTTL.Seconds()),
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   !s.insecureCookies,
		MaxAge:   -1,
	})
}

func safeNext(raw string) string {
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return "/"
	}
	return raw
}

// --- Setup & Login -----------------------------------------------------------

type baseView struct {
	PageTitle    string
	Nav          string
	ActiveFolder string
	ActiveVis    string
	User         store.User
	LoggedIn     bool
	Folders      []store.Folder
	Version      string
	SourceURL    string
	Flash        string
	Error        string
}

func (s *Server) baseData(r *http.Request, title, nav string, u store.User, loggedIn bool) baseView {
	var folders []store.Folder
	if loggedIn {
		folders, _ = s.svc.ListFolders(r.Context())
	}
	return baseView{
		PageTitle: title,
		Nav:       nav,
		User:      u,
		LoggedIn:  loggedIn,
		Folders:   folders,
		Version:   buildinfo.Version,
		SourceURL: buildinfo.SourceURL(),
	}
}

func (s *Server) handleSetupGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", shellCSP)
	need, err := s.svc.NeedsSetup(r.Context())
	if err != nil {
		s.serverErr(w, err)
		return
	}
	if !need {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.render(w, http.StatusOK, "setup.html", s.baseData(r, "Setup", "", store.User{}, false))
}

func (s *Server) handleSetupPost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", shellCSP)
	need, err := s.svc.NeedsSetup(r.Context())
	if err != nil {
		s.serverErr(w, err)
		return
	}
	if !need {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	submitted := strings.TrimSpace(r.FormValue("setup_token"))
	s.setupMu.Lock()
	expected := s.setupToken
	s.setupMu.Unlock()

	if expected == "" || subtle.ConstantTimeCompare([]byte(submitted), []byte(expected)) != 1 {
		v := s.baseData(r, "Setup", "", store.User{}, false)
		v.Error = "Invalid setup token. Check the server logs."
		s.render(w, http.StatusForbidden, "setup.html", v)
		return
	}
	u, err := s.svc.SetupAdmin(r.Context(), r.FormValue("username"), r.FormValue("display_name"), r.FormValue("password"))
	if err != nil {
		v := s.baseData(r, "Setup", "", store.User{}, false)
		v.Error = err.Error()
		s.render(w, http.StatusUnprocessableEntity, "setup.html", v)
		return
	}
	s.setupMu.Lock()
	s.setupToken = ""
	s.setupMu.Unlock()

	sess, err := s.svc.CreateSession(r.Context(), u.ID)
	if err != nil {
		s.serverErr(w, err)
		return
	}
	s.setSessionCookie(w, sess)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLoginGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", shellCSP)
	if need, _ := s.svc.NeedsSetup(r.Context()); need {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	v := struct {
		baseView
		Next string
	}{
		baseView: s.baseData(r, "Sign in", "", store.User{}, false),
		Next:     safeNext(r.URL.Query().Get("next")),
	}
	s.render(w, http.StatusOK, "login.html", v)
}

func (s *Server) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", shellCSP)
	next := safeNext(r.FormValue("next"))
	u, err := s.svc.AuthenticateUser(r.Context(), r.FormValue("username"), r.FormValue("password"))
	if err != nil {
		v := struct {
			baseView
			Next string
		}{
			baseView: s.baseData(r, "Sign in", "", store.User{}, false),
			Next:     next,
		}
		v.Error = "Invalid username or password."
		s.render(w, http.StatusUnauthorized, "login.html", v)
		return
	}
	sess, err := s.svc.CreateSession(r.Context(), u.ID)
	if err != nil {
		s.serverErr(w, err)
		return
	}
	s.setSessionCookie(w, sess)
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		_ = s.svc.Logout(r.Context(), c.Value)
	}
	s.clearSessionCookie(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// --- Workspace & Publishing --------------------------------------------------

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if need, err := s.svc.NeedsSetup(r.Context()); err == nil && need {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	u, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	q := r.URL.Query()
	folderSlug := q.Get("folder")
	vis := q.Get("visibility")
	search := q.Get("q")

	docs, err := s.svc.ListDocs(r.Context(), store.ListDocsFilter{
		FolderSlug: folderSlug,
		Visibility: vis,
		Query:      search,
	})
	if err != nil {
		s.serverErr(w, err)
		return
	}

	nav := "all"
	heading := "All documents"
	switch {
	case vis == bundle.VisibilityPrivate:
		nav = "private"
		heading = "Private documents"
	case vis == bundle.VisibilityPublic:
		nav = "public"
		heading = "Public documents"
	case folderSlug == "_unfiled":
		nav = ""
		heading = "Unfiled documents"
	case folderSlug != "":
		nav = ""
		heading = "Folder: " + folderSlug
	}
	if search != "" {
		heading = "Search: " + search
	}

	bv := s.baseData(r, "Workspace", nav, u, true)
	bv.ActiveFolder = folderSlug
	bv.ActiveVis = vis
	bv.Flash = q.Get("flash")

	s.render(w, http.StatusOK, "index.html", struct {
		baseView
		Heading string
		Query   string
		Docs    []store.Doc
	}{
		baseView: bv,
		Heading:  heading,
		Query:    search,
		Docs:     docs,
	})
}

type uploadView struct {
	baseView
	Title      string
	Slug       string
	Summary    string
	Folder     string
	Visibility string
	EntryPath  string
	Content    string
}

func (s *Server) handleUploadGet(w http.ResponseWriter, r *http.Request, u store.User) {
	v := uploadView{
		baseView:   s.baseData(r, "Publish brief", "upload", u, true),
		Visibility: bundle.VisibilityPrivate,
	}
	s.render(w, http.StatusOK, "upload.html", v)
}

func (s *Server) handleUploadPost(w http.ResponseWriter, r *http.Request, u store.User) {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxBundleBytes+(1<<20))
	if err := r.ParseMultipartForm(s.maxBundleBytes); err != nil {
		v := uploadView{baseView: s.baseData(r, "Publish brief", "upload", u, true)}
		v.Error = "Upload too large or invalid form."
		s.render(w, http.StatusBadRequest, "upload.html", v)
		return
	}

	title := r.FormValue("title")
	slug := r.FormValue("slug")
	summary := r.FormValue("summary")
	folder := r.FormValue("folder")
	vis := r.FormValue("visibility")
	entryHint := r.FormValue("entry_path")
	content := r.FormValue("content")
	pasteKind := r.FormValue("paste_kind")

	renderErr := func(msg string) {
		v := uploadView{
			baseView:   s.baseData(r, "Publish brief", "upload", u, true),
			Title:      title,
			Slug:       slug,
			Summary:    summary,
			Folder:     folder,
			Visibility: vis,
			EntryPath:  entryHint,
			Content:    content,
		}
		v.Error = msg
		s.render(w, http.StatusUnprocessableEntity, "upload.html", v)
	}

	var parsed bundle.Parsed
	file, hdr, fileErr := r.FormFile("file")
	switch {
	case fileErr == nil:
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, s.maxBundleBytes+1))
		if err != nil {
			renderErr("Could not read uploaded file.")
			return
		}
		if int64(len(data)) > s.maxBundleBytes {
			renderErr(bundle.ErrTooBig.Error())
			return
		}
		if strings.EqualFold(filepath.Ext(hdr.Filename), ".zip") {
			parsed, err = bundle.ParseZip(bytes.NewReader(data), int64(len(data)), entryHint, s.maxBundleBytes)
		} else {
			parsed, err = bundle.ParseSingle(hdr.Filename, data, s.maxBundleBytes)
		}
		if err != nil {
			renderErr(err.Error())
			return
		}
		if strings.TrimSpace(title) == "" {
			title = bundle.TitleFromName(hdr.Filename)
		}
		if strings.TrimSpace(slug) == "" {
			slug = bundle.Slugify(hdr.Filename)
		}
	case strings.TrimSpace(content) != "":
		fname := "index.md"
		if pasteKind == bundle.KindHTML {
			fname = "index.html"
		}
		var err error
		parsed, err = bundle.ParseSingle(fname, []byte(content), s.maxBundleBytes)
		if err != nil {
			renderErr(err.Error())
			return
		}
	default:
		renderErr("Select a file (.md, .html, or .zip) or paste content.")
		return
	}

	doc, err := s.svc.PublishDoc(r.Context(), u, service.PublishInput{
		Slug:       slug,
		Title:      title,
		Summary:    summary,
		FolderSlug: folder,
		Visibility: vis,
		Parsed:     parsed,
	})
	if err != nil {
		renderErr(err.Error())
		return
	}
	http.Redirect(w, r, "/d/"+doc.Slug, http.StatusSeeOther)
}

func (s *Server) handleCreateFolder(w http.ResponseWriter, r *http.Request, _ store.User) {
	if _, err := s.svc.CreateFolder(r.Context(), "", r.FormValue("name")); err != nil {
		http.Redirect(w, r, "/?flash="+err.Error(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// --- Document Viewing & Actions ----------------------------------------------

func (s *Server) handleDocGet(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	doc, err := s.svc.DocBySlug(r.Context(), slug)
	if errors.Is(err, service.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.serverErr(w, err)
		return
	}

	u, loggedIn := s.currentUser(r)
	if doc.Visibility != bundle.VisibilityPublic && !loggedIn {
		http.Redirect(w, r, "/login?next=/d/"+slug, http.StatusSeeOther)
		return
	}

	bv := s.baseData(r, doc.Title, "", u, loggedIn)
	bv.ActiveFolder = doc.FolderSlug
	bv.Flash = r.URL.Query().Get("flash")

	var rawEntryURL string
	var renderedMD template.HTML
	var toc []bundle.TOCItem
	if doc.Kind == bundle.KindHTML {
		ticket := s.svc.MintRenderTicket(doc)
		rawEntryURL = "/raw/" + ticket + "/" + doc.EntryPath
	} else {
		_, body, err := s.svc.RevisionFile(r.Context(), doc.ID, doc.CurrentRev, doc.EntryPath)
		if err != nil {
			s.serverErr(w, err)
			return
		}
		renderedMD, toc, err = bundle.RenderMarkdown(body)
		if err != nil {
			s.serverErr(w, err)
			return
		}
	}

	var revs []store.Revision
	var files []store.FileMeta
	if loggedIn {
		revs, _ = s.svc.ListRevisions(r.Context(), doc.ID)
		files, _ = s.svc.ListRevisionFiles(r.Context(), doc.ID, doc.CurrentRev)
	}

	s.render(w, http.StatusOK, "doc.html", struct {
		baseView
		Doc         store.Doc
		RawEntryURL string
		RenderedMD  template.HTML
		TOC         []bundle.TOCItem
		Revisions   []store.Revision
		Files       []store.FileMeta
	}{
		baseView:    bv,
		Doc:         doc,
		RawEntryURL: rawEntryURL,
		RenderedMD:  renderedMD,
		TOC:         toc,
		Revisions:   revs,
		Files:       files,
	})
}

func (s *Server) handleDocVisibility(w http.ResponseWriter, r *http.Request, _ store.User) {
	slug := r.PathValue("slug")
	vis := r.FormValue("visibility")
	if _, err := s.svc.SetVisibility(r.Context(), slug, vis); err != nil {
		s.serverErr(w, err)
		return
	}
	http.Redirect(w, r, "/d/"+slug, http.StatusSeeOther)
}

func (s *Server) handleDocMeta(w http.ResponseWriter, r *http.Request, _ store.User) {
	slug := r.PathValue("slug")
	pinned := r.FormValue("pinned") == "true"
	if _, err := s.svc.UpdateDocMeta(
		r.Context(),
		slug,
		r.FormValue("title"),
		r.FormValue("summary"),
		r.FormValue("folder"),
		r.FormValue("visibility"),
		pinned,
	); err != nil {
		s.serverErr(w, err)
		return
	}
	http.Redirect(w, r, "/d/"+slug, http.StatusSeeOther)
}

func (s *Server) handleDocDelete(w http.ResponseWriter, r *http.Request, _ store.User) {
	slug := r.PathValue("slug")
	if err := s.svc.DeleteDoc(r.Context(), slug); err != nil {
		s.serverErr(w, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleDocDownload(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	doc, err := s.svc.DocBySlug(r.Context(), slug)
	if errors.Is(err, service.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.serverErr(w, err)
		return
	}
	_, loggedIn := s.currentUser(r)
	if doc.Visibility != bundle.VisibilityPublic && !loggedIn {
		http.Redirect(w, r, "/login?next=/d/"+slug, http.StatusSeeOther)
		return
	}
	files, err := s.svc.ListRevisionFiles(r.Context(), doc.ID, doc.CurrentRev)
	if err != nil {
		s.serverErr(w, err)
		return
	}
	if len(files) == 1 {
		fm, body, err := s.svc.RevisionFile(r.Context(), doc.ID, doc.CurrentRev, files[0].RelPath)
		if err != nil {
			s.serverErr(w, err)
			return
		}
		w.Header().Set("Content-Type", fm.ContentType)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, path.Base(fm.RelPath)))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(body)
		return
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, fm := range files {
		_, body, err := s.svc.RevisionFile(r.Context(), doc.ID, doc.CurrentRev, fm.RelPath)
		if err != nil {
			s.serverErr(w, err)
			return
		}
		zf, err := zw.Create(fm.RelPath)
		if err != nil {
			s.serverErr(w, err)
			return
		}
		if _, err := zf.Write(body); err != nil {
			s.serverErr(w, err)
			return
		}
	}
	if err := zw.Close(); err != nil {
		s.serverErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"`, doc.Slug))
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) handleRawFile(w http.ResponseWriter, r *http.Request) {
	ticket := r.PathValue("ticket")
	relPath := r.PathValue("path")
	fm, body, err := s.svc.ServeBundleFile(r.Context(), ticket, relPath)
	if errors.Is(err, service.ErrForbidden) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if errors.Is(err, service.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.serverErr(w, err)
		return
	}
	w.Header().Set("Content-Type", fm.ContentType)
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

// --- Settings (Tokens & Users) -----------------------------------------------

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, u store.User, newToken, flash, errMsg string, status int) {
	tokens, err := s.svc.ListAPITokens(r.Context(), u.ID)
	if err != nil {
		s.serverErr(w, err)
		return
	}
	var users []store.User
	if u.IsAdmin {
		users, _ = s.svc.ListUsers(r.Context())
	}
	bv := s.baseData(r, "Settings", "settings", u, true)
	bv.Flash = flash
	bv.Error = errMsg
	s.render(w, status, "settings.html", struct {
		baseView
		NewToken string
		Tokens   []store.APIToken
		Users    []store.User
	}{
		baseView: bv,
		NewToken: newToken,
		Tokens:   tokens,
		Users:    users,
	})
}

func (s *Server) handleSettingsGet(w http.ResponseWriter, r *http.Request, u store.User) {
	s.renderSettings(w, r, u, "", r.URL.Query().Get("flash"), "", http.StatusOK)
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request, u store.User) {
	raw, _, err := s.svc.CreateAPIToken(r.Context(), u, r.FormValue("name"), r.FormValue("scope"))
	if err != nil {
		s.renderSettings(w, r, u, "", "", err.Error(), http.StatusUnprocessableEntity)
		return
	}
	s.renderSettings(w, r, u, raw, "", "", http.StatusOK)
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request, u store.User) {
	if err := s.svc.DeleteAPIToken(r.Context(), u.ID, r.PathValue("id")); err != nil {
		s.renderSettings(w, r, u, "", "", err.Error(), http.StatusNotFound)
		return
	}
	http.Redirect(w, r, "/settings?flash=Token+revoked", http.StatusSeeOther)
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request, u store.User) {
	role := strings.ToLower(strings.TrimSpace(r.FormValue("role")))
	if role != "" && role != "member" && role != "admin" {
		s.renderSettings(w, r, u, "", "", "role must be member or admin", http.StatusUnprocessableEntity)
		return
	}
	isAdmin := role == "admin"
	_, err := s.svc.CreateUser(r.Context(), u, r.FormValue("username"), r.FormValue("display_name"), r.FormValue("password"), isAdmin)
	if errors.Is(err, service.ErrForbidden) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err != nil {
		s.renderSettings(w, r, u, "", "", err.Error(), http.StatusUnprocessableEntity)
		return
	}
	http.Redirect(w, r, "/settings?flash=User+created", http.StatusSeeOther)
}

func (s *Server) handleUpdateUserRole(w http.ResponseWriter, r *http.Request, u store.User) {
	role := strings.ToLower(strings.TrimSpace(r.FormValue("role")))
	if role != "member" && role != "admin" {
		s.renderSettings(w, r, u, "", "", "role must be member or admin", http.StatusUnprocessableEntity)
		return
	}
	if err := s.svc.SetUserAdmin(r.Context(), u, r.PathValue("id"), role == "admin"); err != nil {
		s.handleUserAdminErr(w, r, u, err)
		return
	}
	http.Redirect(w, r, "/settings?flash=User+role+updated", http.StatusSeeOther)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request, u store.User) {
	if err := s.svc.DeleteUser(r.Context(), u, r.PathValue("id")); err != nil {
		s.handleUserAdminErr(w, r, u, err)
		return
	}
	http.Redirect(w, r, "/settings?flash=User+deleted", http.StatusSeeOther)
}

func (s *Server) handleUserAdminErr(w http.ResponseWriter, r *http.Request, u store.User, err error) {
	switch {
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, service.ErrNotFound):
		s.renderSettings(w, r, u, "", "", "user not found", http.StatusNotFound)
	default:
		s.renderSettings(w, r, u, "", "", err.Error(), http.StatusUnprocessableEntity)
	}
}

func (s *Server) render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		s.serverErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) serverErr(w http.ResponseWriter, err error) {
	s.log.Error("web handler error", "err", err)
	http.Error(w, "internal server error", http.StatusInternalServerError)
}
