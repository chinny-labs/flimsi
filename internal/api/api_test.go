package api

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/chinny-labs/flimsi/internal/bundle"
	"github.com/chinny-labs/flimsi/internal/service"
	"github.com/chinny-labs/flimsi/internal/store"
)

func TestAPIAuthScopesAndPublish(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "flimsi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := service.New(st, nil, []byte("0123456789abcdef0123456789abcdef"))
	admin, err := svc.SetupAdmin(ctx, "jeff", "Jeff", "super-secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	readTok, _, err := svc.CreateAPIToken(ctx, admin, "reader", service.ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	writeTok, _, err := svc.CreateAPIToken(ctx, admin, "publisher", service.ScopeWrite)
	if err != nil {
		t.Fatal(err)
	}

	a := New(svc, bundle.DefaultMaxBytes, "https://flimsi.example.com", nil)
	h := a.Handler()

	// Unauthenticated fails 401.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/docs", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// Read token cannot write (403).
	payload := `{"title":"Hello","content":"# Hi"}`
	req = httptest.NewRequest(http.MethodPut, "/api/v1/docs/hello", bytes.NewBufferString(payload))
	req.Header.Set("Authorization", "Bearer "+readTok)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for read token write, got %d", rec.Code)
	}

	// Write token publishes multi-file HTML bundle.
	bundlePayload := `{"title":"School Report","visibility":"private","files":{"report.html":"<html><body>OK</body></html>","tokens.css":":root{}"}}`
	req = httptest.NewRequest(http.MethodPut, "/api/v1/docs/school-report", bytes.NewBufferString(bundlePayload))
	req.Header.Set("Authorization", "Bearer "+writeTok)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var dto docDTO
	if err := json.NewDecoder(rec.Body).Decode(&dto); err != nil {
		t.Fatal(err)
	}
	if dto.EntryPath != "report.html" || dto.Visibility != "private" || dto.URL != "https://flimsi.example.com/d/school-report" {
		t.Fatalf("unexpected dto: %+v", dto)
	}

	// Multipart upload also works.
	var mbuf bytes.Buffer
	mw := multipart.NewWriter(&mbuf)
	_ = mw.WriteField("title", "Notes")
	_ = mw.WriteField("visibility", "public")
	fw, _ := mw.CreateFormFile("file", "notes.md")
	_, _ = fw.Write([]byte("# Test Notes\n\nBody"))
	mw.Close()

	req = httptest.NewRequest(http.MethodPut, "/api/v1/docs/notes", &mbuf)
	req.Header.Set("Authorization", "Bearer "+writeTok)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 multipart, got %d: %s", rec.Code, rec.Body.String())
	}
}
