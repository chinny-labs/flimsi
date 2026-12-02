// Package bundle validates, parses, and renders Markdown and HTML document
// bundles without touching the database or HTTP layer.
package bundle

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

const (
	KindMarkdown      = "markdown"
	KindHTML          = "html"
	VisibilityPrivate = "private"
	VisibilityPublic  = "public"

	DefaultMaxBytes = 25 << 20 // 25 MiB uncompressed
	MaxFiles        = 250
)

var (
	slugRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,79}$`)
	ErrTooBig  = errors.New("bundle exceeds maximum size")
	ErrEmpty   = errors.New("bundle contains no files")
	ErrBadPath = errors.New("invalid relative file path")
	ErrNoEntry = errors.New("bundle must contain at least one .html or .md entry file")
)

// File is one normalized file inside a document revision.
type File struct {
	RelPath     string
	ContentType string
	SizeBytes   int64
	SHA256      string
	Body        []byte
}

// Parsed is the validated result of parsing a single file, map, or zip archive.
type Parsed struct {
	Kind       string
	EntryPath  string
	TotalBytes int64
	BodyText   string
	Files      []File
}

// TOCItem represents one heading extracted from rendered Markdown.
type TOCItem struct {
	Level int
	ID    string
	Text  string
}

// ValidateSlug checks that s is a lowercase kebab-case slug (1..80 chars).
func ValidateSlug(s string) error {
	if !slugRe.MatchString(s) {
		return errors.New("slug must be lowercase letters, numbers, and hyphens (1-80 chars)")
	}
	return nil
}

// Slugify converts an arbitrary title or filename into a valid slug.
func Slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	ext := path.Ext(s)
	switch ext {
	case ".md", ".markdown", ".html", ".htm", ".zip":
		s = strings.TrimSuffix(s, ext)
	}
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == '_' || unicode.IsSpace(r) || r == '.':
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
		if b.Len() >= 80 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "document"
	}
	return out
}

// TitleFromName creates a human-friendly title from a filename or slug.
func TitleFromName(name string) string {
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	ext := path.Ext(base)
	base = strings.TrimSuffix(base, ext)
	base = strings.NewReplacer("-", " ", "_", " ").Replace(base)
	words := strings.Fields(base)
	for i, w := range words {
		if len(w) > 0 {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	if len(words) == 0 {
		return "Untitled Document"
	}
	return strings.Join(words, " ")
}

// CleanRelPath normalizes and validates an archive/bundle relative path.
func CleanRelPath(raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, '\\') || strings.ContainsRune(raw, '\x00') {
		return "", ErrBadPath
	}
	if strings.HasPrefix(raw, "/") {
		return "", ErrBadPath
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." || seg == "." || seg == "" {
			return "", ErrBadPath
		}
	}
	cleaned := path.Clean(raw)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", ErrBadPath
	}
	return cleaned, nil
}

// ParseSingle packages a single Markdown or HTML file into a Parsed bundle.
func ParseSingle(filename string, data []byte, maxBytes int64) (Parsed, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if int64(len(data)) > maxBytes {
		return Parsed{}, ErrTooBig
	}
	if len(data) == 0 {
		return Parsed{}, ErrEmpty
	}
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	var entry string
	switch ext {
	case ".md", ".markdown":
		entry = "index.md"
	case ".html", ".htm":
		entry = "index.html"
	default:
		if looksLikeHTML(data) {
			entry = "index.html"
		} else {
			entry = "index.md"
		}
	}
	return ParseFiles(map[string][]byte{entry: data}, entry, maxBytes)
}

// ParseZip reads and validates a zip archive of HTML/Markdown and companion assets.
func ParseZip(r io.ReaderAt, size int64, entryHint string, maxBytes int64) (Parsed, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if size <= 0 {
		return Parsed{}, ErrEmpty
	}
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return Parsed{}, fmt.Errorf("open zip: %w", err)
	}
	files := make(map[string][]byte, len(zr.File))
	var total int64
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() || zf.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		// Skip common OS metadata clutter in zips.
		if strings.HasPrefix(zf.Name, "__MACOSX/") || path.Base(zf.Name) == ".DS_Store" {
			continue
		}
		if len(files) >= MaxFiles {
			return Parsed{}, fmt.Errorf("bundle exceeds %d files", MaxFiles)
		}
		rel, err := CleanRelPath(zf.Name)
		if err != nil {
			return Parsed{}, fmt.Errorf("%q: %w", zf.Name, err)
		}
		rc, err := zf.Open()
		if err != nil {
			return Parsed{}, fmt.Errorf("read %q: %w", rel, err)
		}
		lr := io.LimitReader(rc, maxBytes-total+1)
		body, err := io.ReadAll(lr)
		rc.Close()
		if err != nil {
			return Parsed{}, fmt.Errorf("read %q: %w", rel, err)
		}
		total += int64(len(body))
		if total > maxBytes {
			return Parsed{}, ErrTooBig
		}
		files[rel] = body
	}
	return ParseFiles(files, entryHint, maxBytes)
}

// ParseFiles validates an in-memory map of relative paths to file bytes.
func ParseFiles(rawFiles map[string][]byte, entryHint string, maxBytes int64) (Parsed, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if len(rawFiles) == 0 {
		return Parsed{}, ErrEmpty
	}
	if len(rawFiles) > MaxFiles {
		return Parsed{}, fmt.Errorf("bundle exceeds %d files", MaxFiles)
	}
	cleanMap := make(map[string][]byte, len(rawFiles))
	keys := make([]string, 0, len(rawFiles))
	var total int64
	for k, v := range rawFiles {
		rel, err := CleanRelPath(k)
		if err != nil {
			return Parsed{}, fmt.Errorf("%q: %w", k, err)
		}
		total += int64(len(v))
		if total > maxBytes {
			return Parsed{}, ErrTooBig
		}
		cleanMap[rel] = v
		keys = append(keys, rel)
	}
	sort.Strings(keys)

	entry, kind, err := detectEntry(cleanMap, keys, entryHint)
	if err != nil {
		return Parsed{}, err
	}

	out := Parsed{
		Kind:       kind,
		EntryPath:  entry,
		TotalBytes: total,
		BodyText:   ExtractText(kind, cleanMap[entry]),
		Files:      make([]File, 0, len(keys)),
	}
	for _, k := range keys {
		body := cleanMap[k]
		sum := sha256.Sum256(body)
		out.Files = append(out.Files, File{
			RelPath:     k,
			ContentType: detectContentType(k, body),
			SizeBytes:   int64(len(body)),
			SHA256:      hex.EncodeToString(sum[:]),
			Body:        body,
		})
	}
	return out, nil
}

func detectEntry(files map[string][]byte, sortedKeys []string, hint string) (string, string, error) {
	if hint != "" {
		rel, err := CleanRelPath(hint)
		if err != nil {
			return "", "", fmt.Errorf("entry_path %q: %w", hint, err)
		}
		if _, ok := files[rel]; !ok {
			return "", "", fmt.Errorf("entry_path %q not found in bundle", rel)
		}
		return rel, kindForExt(rel), nil
	}
	for _, candidate := range []string{"index.html", "index.htm"} {
		if _, ok := files[candidate]; ok {
			return candidate, KindHTML, nil
		}
	}
	var topHTML []string
	var allHTML []string
	var topMD []string
	var allMD []string
	for _, k := range sortedKeys {
		ext := strings.ToLower(path.Ext(k))
		isTop := !strings.Contains(k, "/")
		switch ext {
		case ".html", ".htm":
			allHTML = append(allHTML, k)
			if isTop {
				topHTML = append(topHTML, k)
			}
		case ".md", ".markdown":
			allMD = append(allMD, k)
			if isTop {
				topMD = append(topMD, k)
			}
		}
	}
	if len(topHTML) == 1 {
		return topHTML[0], KindHTML, nil
	}
	for _, candidate := range []string{"index.md", "README.md", "readme.md"} {
		if _, ok := files[candidate]; ok {
			return candidate, KindMarkdown, nil
		}
	}
	if len(topMD) == 1 {
		return topMD[0], KindMarkdown, nil
	}
	if len(allHTML) > 0 {
		return allHTML[0], KindHTML, nil
	}
	if len(allMD) > 0 {
		return allMD[0], KindMarkdown, nil
	}
	return "", "", ErrNoEntry
}

func kindForExt(rel string) string {
	switch strings.ToLower(path.Ext(rel)) {
	case ".html", ".htm":
		return KindHTML
	default:
		return KindMarkdown
	}
}

func detectContentType(rel string, body []byte) string {
	ext := strings.ToLower(path.Ext(rel))
	switch ext {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

func looksLikeHTML(b []byte) bool {
	s := strings.ToLower(strings.TrimSpace(string(b[:min(len(b), 512)])))
	return strings.HasPrefix(s, "<!doctype html") ||
		strings.HasPrefix(s, "<html") ||
		strings.Contains(s, "<body") ||
		strings.Contains(s, "<section ")
}

var mdEngine = goldmark.New(
	goldmark.WithExtensions(extension.GFM, extension.Typographer),
	goldmark.WithParserOptions(parser.WithAutoHeadingID()),
)

// RenderMarkdown converts Markdown bytes to safe HTML (no raw inline HTML)
// and extracts H1-H3 headings for a table of contents.
func RenderMarkdown(src []byte) (template.HTML, []TOCItem, error) {
	reader := text.NewReader(src)
	doc := mdEngine.Parser().Parse(reader)

	var toc []TOCItem
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		h, ok := n.(*ast.Heading)
		if !ok || h.Level < 1 || h.Level > 3 {
			return ast.WalkContinue, nil
		}
		id := ""
		if v, ok := h.AttributeString("id"); ok {
			switch tv := v.(type) {
			case []byte:
				id = string(tv)
			case string:
				id = tv
			}
		}
		txt := extractNodeText(h, src)
		if txt != "" {
			toc = append(toc, TOCItem{Level: h.Level, ID: id, Text: txt})
		}
		return ast.WalkSkipChildren, nil
	})

	var buf bytes.Buffer
	if err := mdEngine.Renderer().Render(&buf, src, doc); err != nil {
		return "", nil, err
	}
	return template.HTML(buf.String()), toc, nil //nolint:gosec // goldmark runs without html.WithUnsafe()
}

func extractNodeText(n ast.Node, src []byte) string {
	var b strings.Builder
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if t, ok := c.(*ast.Text); ok {
			b.Write(t.Segment.Value(src))
		} else {
			b.WriteString(extractNodeText(c, src))
		}
	}
	return strings.TrimSpace(b.String())
}

// ExtractText extracts normalized plain text from Markdown or HTML for FTS5 indexing.
func ExtractText(kind string, body []byte) string {
	const maxIndexChars = 64 * 1024
	if kind == KindMarkdown {
		s := string(body)
		if len(s) > maxIndexChars {
			s = s[:maxIndexChars]
		}
		return strings.Join(strings.Fields(s), " ")
	}
	// Strip <script>...</script>, <style>...</style>, and tags for HTML.
	s := string(body)
	var b strings.Builder
	b.Grow(min(len(s), maxIndexChars))
	inTag := false
	skipUntil := ""
	lower := strings.ToLower(s)
	for i := 0; i < len(s) && b.Len() < maxIndexChars; i++ {
		if skipUntil != "" {
			if strings.HasPrefix(lower[i:], skipUntil) {
				i += len(skipUntil) - 1
				skipUntil = ""
			}
			continue
		}
		if s[i] == '<' {
			if strings.HasPrefix(lower[i:], "<script") {
				skipUntil = "</script>"
				continue
			}
			if strings.HasPrefix(lower[i:], "<style") {
				skipUntil = "</style>"
				continue
			}
			inTag = true
			b.WriteByte(' ')
			continue
		}
		if s[i] == '>' {
			inTag = false
			continue
		}
		if !inTag {
			b.WriteByte(s[i])
		}
	}
	return strings.Join(strings.Fields(html.UnescapeString(b.String())), " ")
}
