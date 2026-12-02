// Package api serves the Bearer-token JSON API (/api/v1) and MCP server (/mcp).
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/chinny-labs/flimsi/internal/bundle"
	"github.com/chinny-labs/flimsi/internal/service"
	"github.com/chinny-labs/flimsi/internal/store"
)

type API struct {
	svc            *service.Service
	maxBundleBytes int64
	baseURL        string
	log            *slog.Logger
}

func New(svc *service.Service, maxBundleBytes int64, baseURL string, log *slog.Logger) *API {
	if maxBundleBytes <= 0 {
		maxBundleBytes = bundle.DefaultMaxBytes
	}
	if log == nil {
		log = slog.Default()
	}
	return &API{
		svc:            svc,
		maxBundleBytes: maxBundleBytes,
		baseURL:        strings.TrimRight(baseURL, "/"),
		log:            log,
	}
}

type principal struct {
	Token store.APIToken
	User  store.User
}

func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/folders", a.withScope(service.ScopeRead, a.listFolders))
	mux.HandleFunc("POST /api/v1/folders", a.withScope(service.ScopeWrite, a.createFolder))
	mux.HandleFunc("GET /api/v1/docs", a.withScope(service.ScopeRead, a.listDocs))
	mux.HandleFunc("GET /api/v1/docs/{slug}", a.withScope(service.ScopeRead, a.getDoc))
	mux.HandleFunc("PUT /api/v1/docs/{slug}", a.withScope(service.ScopeWrite, a.putDoc))
	mux.HandleFunc("PATCH /api/v1/docs/{slug}", a.withScope(service.ScopeWrite, a.patchDoc))
	mux.HandleFunc("DELETE /api/v1/docs/{slug}", a.withScope(service.ScopeWrite, a.deleteDoc))
	return mux
}

func (a *API) authenticate(w http.ResponseWriter, r *http.Request) (*principal, bool) {
	hdr := r.Header.Get("Authorization")
	if !strings.HasPrefix(hdr, "Bearer ") {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
		return nil, false
	}
	raw := strings.TrimSpace(strings.TrimPrefix(hdr, "Bearer "))
	tok, user, err := a.svc.AuthenticateAPIToken(r.Context(), raw)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "invalid bearer token")
		return nil, false
	}
	return &principal{Token: tok, User: user}, true
}

func (a *API) withScope(scope string, next func(http.ResponseWriter, *http.Request, *principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		p, ok := a.authenticate(w, r)
		if !ok {
			return
		}
		if !service.HasScope(p.Token, scope) {
			writeErr(w, http.StatusForbidden, "forbidden", "token lacks required scope: "+scope)
			return
		}
		ctx := service.WithToken(r.Context(), p.Token.ID)
		next(w, r.WithContext(ctx), p)
	}
}

// --- DTOs --------------------------------------------------------------------

type folderDTO struct {
	ID       string `json:"id"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	DocCount int    `json:"doc_count"`
}

type docDTO struct {
	ID         string `json:"id"`
	Slug       string `json:"slug"`
	Title      string `json:"title"`
	Summary    string `json:"summary"`
	Folder     string `json:"folder,omitempty"`
	Kind       string `json:"kind"`
	Visibility string `json:"visibility"`
	EntryPath  string `json:"entry_path"`
	CurrentRev int    `json:"current_rev"`
	Pinned     bool   `json:"pinned"`
	TotalBytes int64  `json:"total_bytes"`
	URL        string `json:"url"`
	UpdatedAt  string `json:"updated_at"`
}

type fileDTO struct {
	RelPath     string `json:"rel_path"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	SHA256      string `json:"sha256"`
}

type docDetailDTO struct {
	Doc   docDTO    `json:"doc"`
	Files []fileDTO `json:"files"`
}

func (a *API) toDocDTO(d store.Doc) docDTO {
	u := "/d/" + d.Slug
	if a.baseURL != "" {
		u = a.baseURL + u
	}
	return docDTO{
		ID:         d.ID,
		Slug:       d.Slug,
		Title:      d.Title,
		Summary:    d.Summary,
		Folder:     d.FolderSlug,
		Kind:       d.Kind,
		Visibility: d.Visibility,
		EntryPath:  d.EntryPath,
		CurrentRev: d.CurrentRev,
		Pinned:     d.Pinned,
		TotalBytes: d.TotalBytes,
		URL:        u,
		UpdatedAt:  d.UpdatedAt.Format("2006-01-02T15:04:05Z07:00"),
	}
}

func toFolderDTO(f store.Folder) folderDTO {
	return folderDTO{ID: f.ID, Slug: f.Slug, Name: f.Name, DocCount: f.DocCount}
}

// --- Handlers ----------------------------------------------------------------

func (a *API) listFolders(w http.ResponseWriter, r *http.Request, _ *principal) {
	fs, err := a.svc.ListFolders(r.Context())
	if err != nil {
		a.handleServiceErr(w, err)
		return
	}
	out := make([]folderDTO, 0, len(fs))
	for _, f := range fs {
		out = append(out, toFolderDTO(f))
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": out})
}

func (a *API) createFolder(w http.ResponseWriter, r *http.Request, _ *principal) {
	var in struct {
		Slug string `json:"slug"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
		return
	}
	f, err := a.svc.CreateFolder(r.Context(), in.Slug, in.Name)
	if err != nil {
		a.handleServiceErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, toFolderDTO(f))
}

func (a *API) listDocs(w http.ResponseWriter, r *http.Request, _ *principal) {
	q := r.URL.Query()
	docs, err := a.svc.ListDocs(r.Context(), store.ListDocsFilter{
		FolderSlug: q.Get("folder"),
		Visibility: q.Get("visibility"),
		Query:      q.Get("q"),
	})
	if err != nil {
		a.handleServiceErr(w, err)
		return
	}
	out := make([]docDTO, 0, len(docs))
	for _, d := range docs {
		out = append(out, a.toDocDTO(d))
	}
	writeJSON(w, http.StatusOK, map[string]any{"docs": out})
}

func (a *API) getDoc(w http.ResponseWriter, r *http.Request, _ *principal) {
	slug := r.PathValue("slug")
	d, err := a.svc.DocBySlug(r.Context(), slug)
	if err != nil {
		a.handleServiceErr(w, err)
		return
	}
	files, err := a.svc.ListRevisionFiles(r.Context(), d.ID, d.CurrentRev)
	if err != nil {
		a.handleServiceErr(w, err)
		return
	}
	fd := make([]fileDTO, 0, len(files))
	for _, f := range files {
		fd = append(fd, fileDTO{
			RelPath:     f.RelPath,
			ContentType: f.ContentType,
			SizeBytes:   f.SizeBytes,
			SHA256:      f.SHA256,
		})
	}
	writeJSON(w, http.StatusOK, docDetailDTO{Doc: a.toDocDTO(d), Files: fd})
}

type jsonPutDoc struct {
	Title      string            `json:"title"`
	Summary    string            `json:"summary"`
	Folder     string            `json:"folder"`
	Visibility string            `json:"visibility"`
	EntryPath  string            `json:"entry_path"`
	Pinned     *bool             `json:"pinned"`
	Content    string            `json:"content"`
	Filename   string            `json:"filename"`
	Files      map[string]string `json:"files"`
}

func (a *API) putDoc(w http.ResponseWriter, r *http.Request, p *principal) {
	slug := r.PathValue("slug")
	ct := r.Header.Get("Content-Type")

	var in service.PublishInput
	in.Slug = slug

	if strings.HasPrefix(ct, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, a.maxBundleBytes+(1<<20))
		if err := r.ParseMultipartForm(a.maxBundleBytes); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_multipart", "failed to parse upload")
			return
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			writeErr(w, http.StatusBadRequest, "missing_file", "form field 'file' is required")
			return
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, a.maxBundleBytes+1))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "read_error", "could not read uploaded file")
			return
		}
		if int64(len(data)) > a.maxBundleBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", bundle.ErrTooBig.Error())
			return
		}
		entryHint := r.FormValue("entry_path")
		var parsed bundle.Parsed
		if strings.EqualFold(filepath.Ext(hdr.Filename), ".zip") {
			parsed, err = bundle.ParseZip(bytes.NewReader(data), int64(len(data)), entryHint, a.maxBundleBytes)
		} else {
			parsed, err = bundle.ParseSingle(hdr.Filename, data, a.maxBundleBytes)
		}
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, "invalid_bundle", err.Error())
			return
		}
		in.Title = r.FormValue("title")
		if in.Title == "" {
			in.Title = bundle.TitleFromName(hdr.Filename)
		}
		in.Summary = r.FormValue("summary")
		in.FolderSlug = r.FormValue("folder")
		in.Visibility = r.FormValue("visibility")
		if pval := r.FormValue("pinned"); pval != "" {
			b := pval == "true" || pval == "1"
			in.Pinned = &b
		}
		in.Parsed = parsed
	} else {
		var body jsonPutDoc
		if err := json.NewDecoder(io.LimitReader(r.Body, a.maxBundleBytes+(1<<20))).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_json", "invalid JSON payload")
			return
		}
		parsed, err := parseJSONBundle(body.Filename, body.EntryPath, body.Content, body.Files, a.maxBundleBytes)
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, "invalid_bundle", err.Error())
			return
		}
		in.Title = body.Title
		in.Summary = body.Summary
		in.FolderSlug = body.Folder
		in.Visibility = body.Visibility
		in.Pinned = body.Pinned
		in.Parsed = parsed
	}

	doc, err := a.svc.PublishDoc(r.Context(), p.User, in)
	if err != nil {
		a.handleServiceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.toDocDTO(doc))
}

func parseJSONBundle(filename, entryPath, content string, files map[string]string, maxBytes int64) (bundle.Parsed, error) {
	if len(files) > 0 {
		raw := make(map[string][]byte, len(files))
		for k, v := range files {
			raw[k] = []byte(v)
		}
		return bundle.ParseFiles(raw, entryPath, maxBytes)
	}
	if content == "" {
		return bundle.Parsed{}, bundle.ErrEmpty
	}
	name := filename
	if name == "" {
		name = entryPath
	}
	return bundle.ParseSingle(name, []byte(content), maxBytes)
}

func (a *API) patchDoc(w http.ResponseWriter, r *http.Request, _ *principal) {
	slug := r.PathValue("slug")
	cur, err := a.svc.DocBySlug(r.Context(), slug)
	if err != nil {
		a.handleServiceErr(w, err)
		return
	}
	var in struct {
		Title      *string `json:"title"`
		Summary    *string `json:"summary"`
		Folder     *string `json:"folder"`
		Visibility *string `json:"visibility"`
		Pinned     *bool   `json:"pinned"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
		return
	}
	title := cur.Title
	if in.Title != nil {
		title = *in.Title
	}
	summary := cur.Summary
	if in.Summary != nil {
		summary = *in.Summary
	}
	folder := cur.FolderSlug
	if in.Folder != nil {
		folder = *in.Folder
	}
	vis := cur.Visibility
	if in.Visibility != nil {
		vis = *in.Visibility
	}
	pinned := cur.Pinned
	if in.Pinned != nil {
		pinned = *in.Pinned
	}
	updated, err := a.svc.UpdateDocMeta(r.Context(), slug, title, summary, folder, vis, pinned)
	if err != nil {
		a.handleServiceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.toDocDTO(updated))
}

func (a *API) deleteDoc(w http.ResponseWriter, r *http.Request, _ *principal) {
	if err := a.svc.DeleteDoc(r.Context(), r.PathValue("slug")); err != nil {
		a.handleServiceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// --- Error & JSON helpers ----------------------------------------------------

type classified struct {
	status int
	code   string
	msg    string
	field  string
}

func classify(err error) classified {
	var ue *service.UserError
	if errors.As(err, &ue) {
		return classified{status: http.StatusUnprocessableEntity, code: "validation_error", msg: ue.Msg, field: ue.Field}
	}
	switch {
	case errors.Is(err, service.ErrNotFound):
		return classified{status: http.StatusNotFound, code: "not_found", msg: "resource not found"}
	case errors.Is(err, service.ErrConflict):
		return classified{status: http.StatusConflict, code: "conflict", msg: "already exists"}
	case errors.Is(err, service.ErrForbidden):
		return classified{status: http.StatusForbidden, code: "forbidden", msg: "forbidden"}
	case errors.Is(err, service.ErrUnauthorized):
		return classified{status: http.StatusUnauthorized, code: "unauthorized", msg: "unauthorized"}
	default:
		return classified{status: http.StatusInternalServerError, code: "internal", msg: "internal server error"}
	}
}

func (a *API) handleServiceErr(w http.ResponseWriter, err error) {
	c := classify(err)
	if c.status == http.StatusInternalServerError {
		a.log.Error("api handler error", "err", err)
	}
	writeJSON(w, c.status, map[string]string{"error": c.code, "message": c.msg, "field": c.field})
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": code, "message": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
