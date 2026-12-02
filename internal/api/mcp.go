package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/chinny-labs/flimsi/internal/buildinfo"
	"github.com/chinny-labs/flimsi/internal/service"
	"github.com/chinny-labs/flimsi/internal/store"
)

// MCPPath is where the streamable HTTP MCP server is mounted.
const MCPPath = "/mcp"

type principalKey struct{}

// MCPHandler serves the Model Context Protocol over streamable HTTP.
// It uses the same Bearer tokens and scopes as /api/v1.
func (a *API) MCPHandler() http.Handler {
	inner := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p, _ := r.Context().Value(principalKey{}).(*principal)
		if p == nil {
			return nil
		}
		return a.mcpServer(p)
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, Logger: a.log})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		p, ok := a.authenticate(w, r)
		if !ok {
			return
		}
		ctx := context.WithValue(r.Context(), principalKey{}, p)
		inner.ServeHTTP(w, r.WithContext(ctx))
	})
}

func boolp(b bool) *bool { return &b }

func (a *API) toolError(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	c := classify(err)
	if c.status == http.StatusInternalServerError {
		a.log.Error("mcp tool failed", "err", err)
		return errors.New("internal: something went wrong; it was logged")
	}
	msg := c.code + ": " + c.msg
	if c.field != "" {
		msg += " (field: " + c.field + ")"
	}
	return errors.New(msg)
}

func (a *API) toolErrOrNil(err error) error {
	if err == nil {
		return nil
	}
	return a.toolError(err)
}

type listDocsIn struct {
	Folder     string `json:"folder,omitempty" jsonschema:"filter by folder slug"`
	Visibility string `json:"visibility,omitempty" jsonschema:"private or public"`
	Query      string `json:"query,omitempty" jsonschema:"full-text search query"`
}

type searchDocsIn struct {
	Query string `json:"query" jsonschema:"full-text search terms"`
}

type slugArg struct {
	Slug string `json:"slug" jsonschema:"document slug"`
}

type createFolderIn struct {
	Name string `json:"name" jsonschema:"human-readable folder name"`
	Slug string `json:"slug,omitempty" jsonschema:"optional kebab-case folder slug"`
}

type publishDocIn struct {
	Slug       string            `json:"slug" jsonschema:"kebab-case URL slug for the document"`
	Title      string            `json:"title,omitempty" jsonschema:"display title"`
	Summary    string            `json:"summary,omitempty" jsonschema:"short description"`
	Folder     string            `json:"folder,omitempty" jsonschema:"folder slug"`
	Visibility string            `json:"visibility,omitempty" jsonschema:"private (default) or public"`
	EntryPath  string            `json:"entry_path,omitempty" jsonschema:"entry file path when uploading multiple files"`
	Pinned     *bool             `json:"pinned,omitempty"`
	Content    string            `json:"content,omitempty" jsonschema:"single Markdown or HTML file content"`
	Filename   string            `json:"filename,omitempty" jsonschema:"filename hint like report.html or notes.md"`
	Files      map[string]string `json:"files,omitempty" jsonschema:"map of relative paths to file contents for multi-file HTML bundles"`
}

type setVisibilityIn struct {
	Slug       string `json:"slug" jsonschema:"document slug"`
	Visibility string `json:"visibility" jsonschema:"private or public"`
}

type listOut[T any] struct {
	Items []T `json:"items"`
}

func (a *API) mcpServer(p *principal) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "flimsi", Version: buildinfo.Version}, &mcp.ServerOptions{
		Instructions: "Flimsi publishes and shares Markdown and HTML documents. " +
			"Documents default to visibility=private unless set to public. " +
			"Use publish_doc with either content (single .md/.html) or files (multi-file HTML + CSS bundle).",
	})
	ctxFor := func(ctx context.Context) context.Context { return service.WithToken(ctx, p.Token.ID) }
	read := &mcp.ToolAnnotations{ReadOnlyHint: true}
	idemWrite := &mcp.ToolAnnotations{DestructiveHint: boolp(false), IdempotentHint: true}

	if service.HasScope(p.Token, service.ScopeRead) {
		mcp.AddTool(s, &mcp.Tool{Name: "list_folders", Description: "List all workspace folders and document counts.", Annotations: read},
			func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listOut[folderDTO], error) {
				fs, err := a.svc.ListFolders(ctxFor(ctx))
				out := make([]folderDTO, 0, len(fs))
				for _, f := range fs {
					out = append(out, toFolderDTO(f))
				}
				return nil, listOut[folderDTO]{Items: out}, a.toolErrOrNil(err)
			})
		mcp.AddTool(s, &mcp.Tool{Name: "list_docs", Description: "List documents, optionally filtered by folder, visibility, or search query.", Annotations: read},
			func(ctx context.Context, _ *mcp.CallToolRequest, in listDocsIn) (*mcp.CallToolResult, listOut[docDTO], error) {
				docs, err := a.svc.ListDocs(ctxFor(ctx), store.ListDocsFilter{
					FolderSlug: in.Folder,
					Visibility: in.Visibility,
					Query:      in.Query,
				})
				out := make([]docDTO, 0, len(docs))
				for _, d := range docs {
					out = append(out, a.toDocDTO(d))
				}
				return nil, listOut[docDTO]{Items: out}, a.toolErrOrNil(err)
			})
		mcp.AddTool(s, &mcp.Tool{Name: "search_docs", Description: "Full-text search across Markdown and HTML documents.", Annotations: read},
			func(ctx context.Context, _ *mcp.CallToolRequest, in searchDocsIn) (*mcp.CallToolResult, listOut[docDTO], error) {
				docs, err := a.svc.ListDocs(ctxFor(ctx), store.ListDocsFilter{Query: in.Query})
				out := make([]docDTO, 0, len(docs))
				for _, d := range docs {
					out = append(out, a.toDocDTO(d))
				}
				return nil, listOut[docDTO]{Items: out}, a.toolErrOrNil(err)
			})
		mcp.AddTool(s, &mcp.Tool{Name: "get_doc", Description: "Get metadata and file listing for a document by slug.", Annotations: read},
			func(ctx context.Context, _ *mcp.CallToolRequest, in slugArg) (*mcp.CallToolResult, docDetailDTO, error) {
				c := ctxFor(ctx)
				d, err := a.svc.DocBySlug(c, in.Slug)
				if err != nil {
					return nil, docDetailDTO{}, a.toolError(err)
				}
				fs, err := a.svc.ListRevisionFiles(c, d.ID, d.CurrentRev)
				if err != nil {
					return nil, docDetailDTO{}, a.toolError(err)
				}
				files := make([]fileDTO, 0, len(fs))
				for _, f := range fs {
					files = append(files, fileDTO{
						RelPath: f.RelPath, ContentType: f.ContentType, SizeBytes: f.SizeBytes, SHA256: f.SHA256,
					})
				}
				return nil, docDetailDTO{Doc: a.toDocDTO(d), Files: files}, nil
			})
	}

	if service.HasScope(p.Token, service.ScopeWrite) {
		mcp.AddTool(s, &mcp.Tool{Name: "create_folder", Description: "Create a folder for organizing documents.", Annotations: idemWrite},
			func(ctx context.Context, _ *mcp.CallToolRequest, in createFolderIn) (*mcp.CallToolResult, folderDTO, error) {
				f, err := a.svc.CreateFolder(ctxFor(ctx), in.Slug, in.Name)
				return nil, toFolderDTO(f), a.toolErrOrNil(err)
			})
		mcp.AddTool(s, &mcp.Tool{Name: "publish_doc", Description: "Create or update a Markdown or HTML document (single file or multi-file bundle). Defaults to private visibility.", Annotations: idemWrite},
			func(ctx context.Context, _ *mcp.CallToolRequest, in publishDocIn) (*mcp.CallToolResult, docDTO, error) {
				parsed, err := parseJSONBundle(in.Filename, in.EntryPath, in.Content, in.Files, a.maxBundleBytes)
				if err != nil {
					return nil, docDTO{}, a.toolError(&service.UserError{Field: "content", Msg: err.Error()})
				}
				d, err := a.svc.PublishDoc(ctxFor(ctx), p.User, service.PublishInput{
					Slug:       in.Slug,
					Title:      in.Title,
					Summary:    in.Summary,
					FolderSlug: in.Folder,
					Visibility: in.Visibility,
					Pinned:     in.Pinned,
					Parsed:     parsed,
				})
				return nil, a.toDocDTO(d), a.toolErrOrNil(err)
			})
		mcp.AddTool(s, &mcp.Tool{Name: "set_visibility", Description: "Toggle a document between private (login required) and public (anonymous viewing).", Annotations: idemWrite},
			func(ctx context.Context, _ *mcp.CallToolRequest, in setVisibilityIn) (*mcp.CallToolResult, docDTO, error) {
				d, err := a.svc.SetVisibility(ctxFor(ctx), in.Slug, in.Visibility)
				return nil, a.toDocDTO(d), a.toolErrOrNil(err)
			})
		mcp.AddTool(s, &mcp.Tool{Name: "delete_doc", Description: "Delete a document and all of its revisions.", Annotations: &mcp.ToolAnnotations{DestructiveHint: boolp(true)}},
			func(ctx context.Context, _ *mcp.CallToolRequest, in slugArg) (*mcp.CallToolResult, map[string]bool, error) {
				err := a.svc.DeleteDoc(ctxFor(ctx), in.Slug)
				return nil, map[string]bool{"deleted": err == nil}, a.toolErrOrNil(err)
			})
	}
	return s
}
