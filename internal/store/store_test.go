package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/chinny-labs/flimsi/internal/bundle"
)

func TestStoreDocsFTSRevisionsAndBackup(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(ctx, filepath.Join(dir, "flimsi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	u := User{
		ID:           "u1",
		Username:     "alex",
		DisplayName:  "Alex",
		PasswordHash: "hash",
		IsAdmin:      true,
		CreatedAt:    now,
	}
	if err := st.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}

	f := Folder{ID: "f1", Slug: "engineering", Name: "Engineering", CreatedAt: now}
	if err := st.CreateFolder(ctx, f); err != nil {
		t.Fatal(err)
	}

	parsed1, err := bundle.ParseFiles(map[string][]byte{
		"report.html": []byte("<html><body><h1>Q4 Architecture Brief</h1><p>Latency analysis</p></body></html>"),
		"tokens.css":  []byte(":root{--fg:#fff;}"),
	}, "", bundle.DefaultMaxBytes)
	if err != nil {
		t.Fatal(err)
	}

	doc, err := st.UpsertDoc(ctx, UpsertDocParams{
		DocID:      "d1",
		RevID:      "r1",
		Slug:       "arch-brief",
		Title:      "Architecture Brief",
		Summary:    "Quarterly system overview",
		FolderID:   f.ID,
		Visibility: bundle.VisibilityPrivate,
		UserID:     u.ID,
		Parsed:     parsed1,
		Now:        now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if doc.CurrentRev != 1 || doc.EntryPath != "report.html" || doc.Visibility != bundle.VisibilityPrivate {
		t.Fatalf("unexpected doc: %+v", doc)
	}

	// Second revision bumps rev_num and updates FTS5 text.
	parsed2, err := bundle.ParseFiles(map[string][]byte{
		"report.html": []byte("<html><body><h1>Updated Nov Cutoff</h1></body></html>"),
	}, "", bundle.DefaultMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	doc, err = st.UpsertDoc(ctx, UpsertDocParams{
		DocID:      "d1-ignored",
		RevID:      "r2",
		Slug:       "arch-brief",
		Title:      "Architecture Brief v2",
		Summary:    "Updated summary",
		FolderID:   f.ID,
		Visibility: bundle.VisibilityPublic,
		UserID:     u.ID,
		Parsed:     parsed2,
		Now:        now.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if doc.CurrentRev != 2 || doc.Visibility != bundle.VisibilityPublic {
		t.Fatalf("expected rev 2 public, got %+v", doc)
	}

	// Search FTS5.
	hits, err := st.ListDocs(ctx, ListDocsFilter{Query: "Cutoff"})
	if err != nil || len(hits) != 1 || hits[0].Slug != "arch-brief" {
		t.Fatalf("expected 1 FTS hit, got %+v err=%v", hits, err)
	}

	// Verify old revision file still accessible, new revision updated.
	_, body, err := st.RevisionFile(ctx, doc.ID, 1, "tokens.css")
	if err != nil || string(body) != ":root{--fg:#fff;}" {
		t.Fatalf("expected rev 1 tokens.css, got %q err=%v", body, err)
	}

	// Verify backup via VACUUM INTO.
	backupPath := filepath.Join(dir, "backups", "snap.db")
	if err := st.Backup(ctx, backupPath); err != nil {
		t.Fatalf("backup failed: %v", err)
	}
	st2, err := Open(ctx, backupPath)
	if err != nil {
		t.Fatalf("open backup failed: %v", err)
	}
	defer st2.Close()
	gotDoc, err := st2.DocBySlug(ctx, "arch-brief")
	if err != nil || gotDoc.CurrentRev != 2 {
		t.Fatalf("backup missing doc: %+v err=%v", gotDoc, err)
	}
}
