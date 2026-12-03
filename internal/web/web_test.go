package web

import (
	"archive/zip"
	"bytes"
	"context"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/chinny-labs/flimsi/internal/bundle"
	"github.com/chinny-labs/flimsi/internal/service"
	"github.com/chinny-labs/flimsi/internal/store"
)

func TestShellTemplatesHaveNoInlineStyleOrScript(t *testing.T) {
	err := fs.WalkDir(contentFS, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := contentFS.ReadFile(p)
		if err != nil {
			return err
		}
		s := strings.ToLower(string(b))
		if strings.Contains(s, "style=") {
			t.Fatalf("template %s contains inline style= which strict CSP blocks", p)
		}
		if strings.Contains(s, "<script") {
			t.Fatalf("template %s contains inline <script> which strict CSP blocks", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSetupUploadAndPrivatePublicIsolation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "flimsi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := service.New(st, nil, []byte("0123456789abcdef0123456789abcdef"))
	srv, err := NewServer(svc, Options{
		SetupToken:      "one-time-setup-tok",
		InsecureCookies: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler(nil, nil)

	// 1. Setup admin via token.
	form := url.Values{
		"setup_token":  {"one-time-setup-tok"},
		"username":     {"alex"},
		"display_name": {"Alex"},
		"password":     {"super-secret-pass"},
	}
	req := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on setup, got %d: %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie after setup")
	}

	// 2. Upload multi-file zip bundle (private by default).
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	for name, body := range map[string]string{
		"report.html": "<html><head><link rel='stylesheet' href='tokens.css'></head><body><h1>Report</h1></body></html>",
		"tokens.css":  ":root{--bg:#080b12;}",
	} {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(body))
	}
	zw.Close()

	var mbuf bytes.Buffer
	mw := multipart.NewWriter(&mbuf)
	_ = mw.WriteField("title", "Architecture Brief")
	_ = mw.WriteField("slug", "arch-brief")
	_ = mw.WriteField("visibility", "private")
	fw, _ := mw.CreateFormFile("file", "report.zip")
	_, _ = fw.Write(zbuf.Bytes())
	mw.Close()

	req = httptest.NewRequest(http.MethodPost, "/upload", &mbuf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on upload, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Anonymous GET /d/arch-brief redirects to login when private.
	req = httptest.NewRequest(http.MethodGet, "/d/arch-brief", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Fatalf("expected redirect to /login for private doc, got %d (%s)", rec.Code, rec.Header().Get("Location"))
	}

	// 4. Logged-in user flips doc to public.
	visForm := url.Values{"visibility": {bundle.VisibilityPublic}}
	req = httptest.NewRequest(http.MethodPost, "/d/arch-brief/visibility", strings.NewReader(visForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on visibility flip, got %d", rec.Code)
	}

	// 5. Anonymous GET /d/arch-brief now returns 200 with sandboxed iframe (no allow-same-origin).
	req = httptest.NewRequest(http.MethodGet, "/d/arch-brief", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for public doc, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `sandbox="allow-scripts"`) || strings.Contains(body, "allow-same-origin") {
		t.Fatalf("iframe sandbox must isolate cookie origin: %s", body)
	}
	if strings.Contains(body, "Tokens &amp; Users") {
		t.Fatal("anonymous public view leaked workspace sidebar")
	}

	// Extract /raw/{ticket}/report.html and verify companion tokens.css loads with 200.
	m := regexp.MustCompile(`/raw/([^/]+)/report\.html`).FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("missing /raw/{ticket}/report.html in %s", body)
	}
	ticket := m[1]
	req = httptest.NewRequest(http.MethodGet, "/raw/"+ticket+"/tokens.css", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "--bg:#080b12") {
		t.Fatalf("expected 200 css from raw ticket, got %d: %s", rec.Code, rec.Body.String())
	}

	// 6. Flip back to private -> anonymous /d/arch-brief redirects AND old public ticket is immediately 403!
	visForm = url.Values{"visibility": {bundle.VisibilityPrivate}}
	req = httptest.NewRequest(http.MethodPost, "/d/arch-brief/visibility", strings.NewReader(visForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	req = httptest.NewRequest(http.MethodGet, "/raw/"+ticket+"/tokens.css", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for revoked public ticket, got %d", rec.Code)
	}
}

func TestAdminCanCreateMemberAndAdminUsers(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "flimsi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := service.New(st, nil, []byte("0123456789abcdef0123456789abcdef"))
	srv, err := NewServer(svc, Options{
		SetupToken:      "setup-tok",
		InsecureCookies: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler(nil, nil)

	postForm := func(path string, form url.Values, cookies []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Setup initial admin (alex).
	rec := postForm("/setup", url.Values{
		"setup_token":  {"setup-tok"},
		"username":     {"alex"},
		"display_name": {"Alex"},
		"password":     {"super-secret-pass"},
	}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup failed: %d", rec.Code)
	}
	adminCookies := rec.Result().Cookies()

	// 2. Reject invalid role value.
	rec = postForm("/settings/users", url.Values{
		"username":     {"badrole"},
		"display_name": {"Bad Role"},
		"password":     {"member-secret-pass"},
		"role":         {"owner"},
	}, adminCookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid role, got %d", rec.Code)
	}

	// 3. Create a Member (sam) and verify Sam cannot create users or see Workspace Users.
	rec = postForm("/settings/users", url.Values{
		"username":     {"sam"},
		"display_name": {"Sam"},
		"password":     {"member-secret-pass"},
		"role":         {"member"},
	}, adminCookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 creating member, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = postForm("/login", url.Values{
		"username": {"sam"},
		"password": {"member-secret-pass"},
	}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("sam login failed: %d", rec.Code)
	}
	samCookies := rec.Result().Cookies()

	getReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	for _, c := range samCookies {
		getReq.AddCookie(c)
	}
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if strings.Contains(getRec.Body.String(), "Workspace Users") {
		t.Fatal("member should not see Workspace Users section")
	}

	rec = postForm("/settings/users", url.Values{
		"username": {"sneaky"},
		"password": {"sneaky-secret-pass"},
		"role":     {"admin"},
	}, samCookies)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when member posts to /settings/users, got %d", rec.Code)
	}

	// 4. Create a second Admin (taylor) with role=admin and verify Taylor has full admin privileges.
	rec = postForm("/settings/users", url.Values{
		"username":     {"taylor"},
		"display_name": {"Taylor"},
		"password":     {"taylor-secret-pass"},
		"role":         {"admin"},
	}, adminCookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 creating admin, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = postForm("/login", url.Values{
		"username": {"taylor"},
		"password": {"taylor-secret-pass"},
	}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("taylor login failed: %d", rec.Code)
	}
	taylorCookies := rec.Result().Cookies()

	getReq = httptest.NewRequest(http.MethodGet, "/settings", nil)
	for _, c := range taylorCookies {
		getReq.AddCookie(c)
	}
	getRec = httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if !strings.Contains(getRec.Body.String(), "Workspace Users") {
		t.Fatal("granted admin should see Workspace Users section")
	}

	rec = postForm("/settings/users", url.Values{
		"username":     {"jordan"},
		"display_name": {"Jordan"},
		"password":     {"jordan-secret-pass"},
		"role":         {"member"},
	}, taylorCookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected granted admin to create user (303), got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAdminCanPromoteDemoteAndDeleteUsers(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "flimsi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := service.New(st, nil, []byte("0123456789abcdef0123456789abcdef"))
	srv, err := NewServer(svc, Options{
		SetupToken:      "setup-tok",
		InsecureCookies: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler(nil, nil)

	postForm := func(path string, form url.Values, cookies []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Setup sole admin (alex) and a member (sam).
	rec := postForm("/setup", url.Values{
		"setup_token":  {"setup-tok"},
		"username":     {"alex"},
		"display_name": {"Alex"},
		"password":     {"super-secret-pass"},
	}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup failed: %d", rec.Code)
	}
	alexCookies := rec.Result().Cookies()

	rec = postForm("/settings/users", url.Values{
		"username":     {"sam"},
		"display_name": {"Sam"},
		"password":     {"member-secret-pass"},
		"role":         {"member"},
	}, alexCookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("creating sam failed: %d", rec.Code)
	}

	users, err := svc.ListUsers(ctx)
	if err != nil || len(users) != 2 {
		t.Fatalf("expected 2 users, got %d (err=%v)", len(users), err)
	}
	var alex, sam store.User
	for _, u := range users {
		if u.Username == "alex" {
			alex = u
		} else if u.Username == "sam" {
			sam = u
		}
	}

	// 2. Sole admin cannot demote or delete themselves.
	rec = postForm("/settings/users/"+alex.ID+"/role", url.Values{"role": {"member"}}, alexCookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 when demoting last admin, got %d", rec.Code)
	}
	rec = postForm("/settings/users/"+alex.ID+"/delete", url.Values{}, alexCookies)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 when self-deleting, got %d", rec.Code)
	}

	// 3. Log in as member Sam; Sam cannot promote/demote/delete users.
	rec = postForm("/login", url.Values{"username": {"sam"}, "password": {"member-secret-pass"}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("sam login failed: %d", rec.Code)
	}
	samCookies := rec.Result().Cookies()

	rec = postForm("/settings/users/"+sam.ID+"/role", url.Values{"role": {"admin"}}, samCookies)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when non-admin tries to promote self, got %d", rec.Code)
	}
	rec = postForm("/settings/users/"+alex.ID+"/delete", url.Values{}, samCookies)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when non-admin tries to delete user, got %d", rec.Code)
	}

	// 4. Sam publishes a document before being promoted, demoted, and deleted.
	parsed, err := bundle.ParseSingle("memo.md", []byte("# Team Memo\n\nStill preserved after deletion."), bundle.DefaultMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PublishDoc(ctx, sam, service.PublishInput{
		Slug:   "team-memo",
		Title:  "Team Memo",
		Parsed: parsed,
	}); err != nil {
		t.Fatal(err)
	}

	// 5. Alex promotes Sam to admin -> Sam now sees Workspace Users.
	rec = postForm("/settings/users/"+sam.ID+"/role", url.Values{"role": {"admin"}}, alexCookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 promoting sam, got %d: %s", rec.Code, rec.Body.String())
	}
	getSettings := func(cookies []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/settings", nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		return r
	}
	if r := getSettings(samCookies); !strings.Contains(r.Body.String(), "Workspace Users") {
		t.Fatal("promoted user should see Workspace Users section")
	}

	// 6. Alex demotes Sam back to member -> Sam loses admin UI and ability.
	rec = postForm("/settings/users/"+sam.ID+"/role", url.Values{"role": {"member"}}, alexCookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 demoting sam, got %d: %s", rec.Code, rec.Body.String())
	}
	if r := getSettings(samCookies); strings.Contains(r.Body.String(), "Workspace Users") {
		t.Fatal("demoted user should no longer see Workspace Users section")
	}

	// 7. Alex deletes Sam -> Sam's session stops working AND Sam's document remains viewable.
	rec = postForm("/settings/users/"+sam.ID+"/delete", url.Values{}, alexCookies)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 deleting sam, got %d: %s", rec.Code, rec.Body.String())
	}

	r := getSettings(samCookies)
	if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Header().Get("Location"), "/login") {
		t.Fatalf("deleted user session should redirect to /login, got %d (%s)", r.Code, r.Header().Get("Location"))
	}

	docReq := httptest.NewRequest(http.MethodGet, "/d/team-memo", nil)
	for _, c := range alexCookies {
		docReq.AddCookie(c)
	}
	docRec := httptest.NewRecorder()
	h.ServeHTTP(docRec, docReq)
	if docRec.Code != http.StatusOK || !strings.Contains(docRec.Body.String(), "Still preserved after deletion.") {
		t.Fatalf("document authored by deleted user should stay intact, got %d", docRec.Code)
	}
}
