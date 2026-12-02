package bundle

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestSlugAndCleanRelPath(t *testing.T) {
	if got := Slugify("Sage Hill vs. Irvine Report.html"); got != "sage-hill-vs-irvine-report" {
		t.Fatalf("unexpected slug: %q", got)
	}
	if err := ValidateSlug("bad slug!"); err == nil {
		t.Fatal("expected invalid slug error")
	}
	for _, bad := range []string{"", "../etc/passwd", "/abs/path", `win\path`, "a//b"} {
		if _, err := CleanRelPath(bad); !errors.Is(err, ErrBadPath) {
			t.Fatalf("expected ErrBadPath for %q, got %v", bad, err)
		}
	}
	if got, err := CleanRelPath("assets/tokens.css"); err != nil || got != "assets/tokens.css" {
		t.Fatalf("unexpected clean path: %q %v", got, err)
	}
}

func TestParseZipAutoDetectsSoleHTMLWithAssets(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := map[string]string{
		"__MACOSX/._ignore":               "junk",
		"sage-hill-vs-irvine-report.html": "<html><head><link rel='stylesheet' href='tokens.css'></head><body><h1>School Choice</h1><style>.x{}</style></body></html>",
		"tokens.css":                      ":root{--fg:#fff;}",
		"components.css":                  ".card{padding:8px;}",
	}
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	p, err := ParseZip(bytes.NewReader(buf.Bytes()), int64(buf.Len()), "", DefaultMaxBytes)
	if err != nil {
		t.Fatalf("ParseZip failed: %v", err)
	}
	if p.Kind != KindHTML || p.EntryPath != "sage-hill-vs-irvine-report.html" {
		t.Fatalf("unexpected entry: kind=%s entry=%s", p.Kind, p.EntryPath)
	}
	if len(p.Files) != 3 {
		t.Fatalf("expected 3 files (skipping __MACOSX), got %d", len(p.Files))
	}
	if !strings.Contains(p.BodyText, "School Choice") || strings.Contains(p.BodyText, ".x{}") {
		t.Fatalf("unexpected extracted text: %q", p.BodyText)
	}
}

func TestRenderMarkdownSanitizesAndExtractsTOC(t *testing.T) {
	md := []byte("# Overview\n\n<script>alert(1)</script>\n\n## Cost Breakdown\n\n| A | B |\n|---|---|\n| 1 | 2 |\n")
	out, toc, err := RenderMarkdown(md)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "<script>") {
		t.Fatalf("raw script tag was not stripped/omitted: %s", s)
	}
	if !strings.Contains(s, "<table>") {
		t.Fatalf("expected GFM table in %s", s)
	}
	if len(toc) != 2 || toc[0].Text != "Overview" || toc[1].Text != "Cost Breakdown" {
		t.Fatalf("unexpected TOC: %+v", toc)
	}
}
