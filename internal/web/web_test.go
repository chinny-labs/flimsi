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
		"username":     {"jeff"},
		"display_name": {"Jeff"},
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
	_ = mw.WriteField("title", "School Report")
	_ = mw.WriteField("slug", "school-report")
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

	// 3. Anonymous GET /d/school-report redirects to login when private.
	req = httptest.NewRequest(http.MethodGet, "/d/school-report", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Fatalf("expected redirect to /login for private doc, got %d (%s)", rec.Code, rec.Header().Get("Location"))
	}

	// 4. Logged-in user flips doc to public.
	visForm := url.Values{"visibility": {bundle.VisibilityPublic}}
	req = httptest.NewRequest(http.MethodPost, "/d/school-report/visibility", strings.NewReader(visForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on visibility flip, got %d", rec.Code)
	}

	// 5. Anonymous GET /d/school-report now returns 200 with sandboxed iframe (no allow-same-origin).
	req = httptest.NewRequest(http.MethodGet, "/d/school-report", nil)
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

	// 6. Flip back to private -> anonymous /d/school-report redirects AND old public ticket is immediately 403!
	visForm = url.Values{"visibility": {bundle.VisibilityPrivate}}
	req = httptest.NewRequest(http.MethodPost, "/d/school-report/visibility", strings.NewReader(visForm.Encode()))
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
