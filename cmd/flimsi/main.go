// Command flimsi runs the self-hosted Markdown & HTML workspace, CLI publisher,
// backup tool, and healthcheck probe.
package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/chinny-labs/flimsi/internal/api"
	"github.com/chinny-labs/flimsi/internal/auth"
	"github.com/chinny-labs/flimsi/internal/buildinfo"
	"github.com/chinny-labs/flimsi/internal/bundle"
	"github.com/chinny-labs/flimsi/internal/config"
	"github.com/chinny-labs/flimsi/internal/service"
	"github.com/chinny-labs/flimsi/internal/store"
	"github.com/chinny-labs/flimsi/internal/web"
)

func main() {
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "healthcheck":
		err = healthcheck()
	case "backup":
		err = backupCmd(args)
	case "admin":
		err = adminCmd(args)
	case "publish":
		err = publishCmd(args)
	case "version", "--version", "-v":
		fmt.Printf("flimsi %s (%s)\n", buildinfo.Version, buildinfo.ShortCommit())
	case "help", "-h", "--help":
		usage(os.Stdout)
	default:
		usage(os.Stderr)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "flimsi:", err)
		os.Exit(1)
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage: flimsi [command]

  serve                              run the web app (default)
  publish <file-or-dir> [flags]      publish a .md, .html, .zip, or directory via API
  healthcheck                        exit 0 if local server answers /healthz
  backup [-o file]                   snapshot the SQLite database via VACUUM INTO
  admin reset-password <username>    reset a user's password
  version                            print version and commit
`)
}

func setup() (config.Config, *slog.Logger, error) {
	cfg, err := config.Load(config.DefaultEnvFile)
	if err != nil {
		return cfg, nil, err
	}
	opts := &slog.HandlerOptions{Level: slog.LevelInfo}
	if os.Getenv("FLIMSI_DEBUG") != "" {
		opts.Level = slog.LevelDebug
	}
	var h slog.Handler = slog.NewJSONHandler(os.Stdout, opts)
	if cfg.LogFormat == "text" {
		h = slog.NewTextHandler(os.Stdout, opts)
	}
	return cfg, slog.New(h), nil
}

func serve() error {
	cfg, log, err := setup()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	secretKey, err := ensureSecretKey(cfg, log)
	if err != nil {
		return err
	}

	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	svc := service.New(st, log, secretKey)
	setupToken := ""
	need, err := svc.NeedsSetup(ctx)
	if err != nil {
		return err
	}
	if need {
		setupToken = auth.NewToken()[:24]
		log.Info("first-run setup is open", "setup_token", setupToken, "path", "/setup")
	}

	webSrv, err := web.NewServer(svc, web.Options{
		SetupToken:      setupToken,
		InsecureCookies: cfg.InsecureCookies,
		MaxBundleBytes:  cfg.MaxBundleBytes,
		Log:             log,
	})
	if err != nil {
		return err
	}
	apiSrv := api.New(svc, cfg.MaxBundleBytes, cfg.BaseURL, log)
	var mcpHandler http.Handler
	if cfg.MCPEnabled {
		mcpHandler = apiSrv.MCPHandler()
		log.Info("MCP server enabled", "path", api.MCPPath)
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           webSrv.Handler(apiSrv.Handler(), mcpHandler),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	log.Info("listening", "addr", ln.Addr().String(), "version", buildinfo.Version)

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutCtx)
	case err := <-errCh:
		return err
	}
}

func ensureSecretKey(cfg config.Config, log *slog.Logger) ([]byte, error) {
	if len(cfg.SecretKey) >= 32 {
		return cfg.SecretKey, nil
	}
	keyPath := "/data/secret.key"
	if b, err := os.ReadFile(keyPath); err == nil && len(b) >= 32 {
		return b, nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o750); err == nil {
		if err := os.WriteFile(keyPath, b, 0o600); err == nil {
			log.Info("generated persistent secret key", "path", keyPath)
			return b, nil
		}
	}
	log.Warn("FLIMSI_SECRET_KEY unset; using ephemeral key (render tickets invalidate on restart)")
	return b, nil
}

func healthcheck() error {
	cfg, _, err := setup()
	if err != nil {
		return err
	}
	_, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil || port == "" {
		port = "8080"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz status %d", resp.StatusCode)
	}
	return nil
}

func backupCmd(args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	out := fs.String("o", "", "backup output path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, _, err := setup()
	if err != nil {
		return err
	}
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	dest := *out
	if dest == "" {
		dest = filepath.Join("/data/backups", "flimsi-"+time.Now().UTC().Format("20060102-150405")+".db")
	}
	if err := st.Backup(ctx, dest); err != nil {
		return err
	}
	fmt.Println("wrote", dest)
	return nil
}

func adminCmd(args []string) error {
	if len(args) < 2 || args[0] != "reset-password" {
		return errors.New("usage: flimsi admin reset-password <username> [--password-stdin]")
	}
	username := args[1]
	fs := flag.NewFlagSet("reset-password", flag.ContinueOnError)
	stdinFlag := fs.Bool("password-stdin", false, "read password from stdin")
	if err := fs.Parse(args[2:]); err != nil {
		return err
	}
	var pw string
	if *stdinFlag {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		pw = strings.TrimSpace(line)
	} else {
		pw = auth.NewToken()[:16]
		fmt.Println("generated password:", pw)
	}
	cfg, log, err := setup()
	if err != nil {
		return err
	}
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	svc := service.New(st, log, make([]byte, 32))
	return svc.ResetPassword(ctx, username, pw)
}

func parseFlagsAnywhere(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	var positional []string
	for fs.NArg() > 0 {
		positional = append(positional, fs.Arg(0))
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			return err
		}
	}
	return fs.Parse(positional)
}

func publishCmd(args []string) error {
	fs := flag.NewFlagSet("publish", flag.ContinueOnError)
	baseURL := fs.String("url", strings.TrimRight(os.Getenv("FLIMSI_URL"), "/"), "Flimsi base URL")
	token := fs.String("token", os.Getenv("FLIMSI_TOKEN"), "API token (flm_...)")
	slug := fs.String("slug", "", "document slug")
	title := fs.String("title", "", "document title")
	summary := fs.String("summary", "", "document summary")
	folder := fs.String("folder", "", "folder slug")
	vis := fs.String("visibility", "", "private or public")
	entry := fs.String("entry", "", "entry file path when publishing a directory or zip")
	if err := parseFlagsAnywhere(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: flimsi publish [flags] <file-or-dir>")
	}
	if *baseURL == "" || *token == "" {
		return errors.New("--url (or FLIMSI_URL) and --token (or FLIMSI_TOKEN) are required")
	}
	target := fs.Arg(0)
	info, err := os.Stat(target)
	if err != nil {
		return err
	}

	var uploadName string
	var uploadBytes []byte
	if info.IsDir() {
		uploadName = filepath.Base(target) + ".zip"
		uploadBytes, err = zipDir(target)
		if err != nil {
			return err
		}
	} else {
		uploadName = filepath.Base(target)
		uploadBytes, err = os.ReadFile(target)
		if err != nil {
			return err
		}
	}

	if *slug == "" {
		*slug = bundle.Slugify(uploadName)
		if *entry != "" && info.IsDir() {
			*slug = bundle.Slugify(*entry)
		}
	}
	if *title == "" {
		if *entry != "" {
			*title = bundle.TitleFromName(*entry)
		} else {
			*title = bundle.TitleFromName(uploadName)
		}
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("title", *title)
	if *summary != "" {
		_ = mw.WriteField("summary", *summary)
	}
	if *folder != "" {
		_ = mw.WriteField("folder", *folder)
	}
	if *vis != "" {
		_ = mw.WriteField("visibility", *vis)
	}
	if *entry != "" {
		_ = mw.WriteField("entry_path", *entry)
	}
	fw, err := mw.CreateFormFile("file", uploadName)
	if err != nil {
		return err
	}
	if _, err := fw.Write(uploadBytes); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}

	endpoint := strings.TrimRight(*baseURL, "/") + "/api/v1/docs/" + *slug
	req, err := http.NewRequest(http.MethodPut, endpoint, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+*token)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("server returned %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	var out struct {
		URL        string `json:"url"`
		Visibility string `json:"visibility"`
		CurrentRev int    `json:"current_rev"`
	}
	if err := json.Unmarshal(respBytes, &out); err != nil {
		fmt.Println(string(respBytes))
		return nil
	}
	fmt.Printf("published %s (rev %d, %s)\n", out.URL, out.CurrentRev, out.Visibility)
	return nil
}

func zipDir(dir string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if name == ".DS_Store" || strings.HasPrefix(name, "._") {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		w, err := zw.Create(rel)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
