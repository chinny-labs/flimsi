package service

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/chinny-labs/flimsi/internal/bundle"
	"github.com/chinny-labs/flimsi/internal/store"
)

func TestPublishAndVisibilityRevokesRenderTicket(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "flimsi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st, nil, []byte("0123456789abcdef0123456789abcdef"))
	admin, err := svc.SetupAdmin(ctx, "alex", "Alex", "super-secret-pass")
	if err != nil {
		t.Fatal(err)
	}

	parsed, err := bundle.ParseFiles(map[string][]byte{
		"index.html": []byte("<html><link rel='stylesheet' href='tokens.css'><body>Hi</body></html>"),
		"tokens.css": []byte(":root{--bg:#000}"),
	}, "", bundle.DefaultMaxBytes)
	if err != nil {
		t.Fatal(err)
	}

	// Default visibility is private.
	doc, err := svc.PublishDoc(ctx, admin, PublishInput{
		Slug:   "arch-brief",
		Title:  "Architecture Brief",
		Parsed: parsed,
	})
	if err != nil {
		t.Fatal(err)
	}
	if doc.Visibility != bundle.VisibilityPrivate {
		t.Fatalf("expected default private visibility, got %s", doc.Visibility)
	}

	// Flip to public and mint a public ticket.
	doc, err = svc.SetVisibility(ctx, doc.Slug, bundle.VisibilityPublic)
	if err != nil {
		t.Fatal(err)
	}
	ticket := svc.MintRenderTicket(doc)
	if _, body, err := svc.ServeBundleFile(ctx, ticket, "tokens.css"); err != nil || string(body) != ":root{--bg:#000}" {
		t.Fatalf("expected public ticket to serve css, got %q err=%v", body, err)
	}

	// Flip back to private: the old public ticket must immediately fail!
	if _, err := svc.SetVisibility(ctx, doc.Slug, bundle.VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ServeBundleFile(ctx, ticket, "tokens.css"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden after revoking public visibility, got %v", err)
	}
}
