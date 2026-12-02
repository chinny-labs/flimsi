// Package config loads Flimsi's configuration from environment variables.
// An optional /data/config.env file supplies defaults; real environment variables
// always win. Any variable may instead be given as NAME_FILE pointing at a file
// that holds the value (for Docker and Kubernetes secrets).
package config

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

// DefaultEnvFile is read when present before checking os.LookupEnv.
const DefaultEnvFile = "/data/config.env"

// Config holds the parsed runtime settings.
type Config struct {
	DatabaseURL     string
	SecretKey       []byte
	BaseURL         string
	Listen          string
	TrustedProxies  []netip.Prefix
	InsecureCookies bool
	MCPEnabled      bool
	MaxBundleBytes  int64
	LogFormat       string
	Timezone        string
}

// Load reads configuration from os.LookupEnv, using envFile as defaults.
func Load(envFile string) (Config, error) {
	fileVals, err := readEnvFile(envFile)
	if err != nil {
		return Config{}, err
	}
	return parse(func(k string) (string, bool) {
		if v, ok := os.LookupEnv(k); ok {
			return v, true
		}
		v, ok := fileVals[k]
		return v, ok
	})
}

// Parse builds a Config from an arbitrary lookup function.
func Parse(lookup func(string) (string, bool)) (Config, error) { return parse(lookup) }

func parse(lookup func(string) (string, bool)) (Config, error) {
	get := func(name, def string) (string, error) {
		if v, ok := lookup(name); ok && v != "" {
			return v, nil
		}
		if path, ok := lookup(name + "_FILE"); ok && path != "" {
			b, err := os.ReadFile(path) //nolint:gosec // operator supplies NAME_FILE path
			if err != nil {
				return "", fmt.Errorf("%s_FILE: %w", name, err)
			}
			return strings.TrimSpace(string(b)), nil
		}
		return def, nil
	}

	var errs []error
	str := func(name, def string) string {
		v, err := get(name, def)
		if err != nil {
			errs = append(errs, err)
		}
		return v
	}

	c := Config{
		DatabaseURL: str("FLIMSI_DATABASE_URL", "sqlite:///data/flimsi.db"),
		BaseURL:     strings.TrimRight(str("FLIMSI_BASE_URL", ""), "/"),
		Listen:      str("FLIMSI_LISTEN", ":8080"),
		LogFormat:   str("FLIMSI_LOG_FORMAT", "json"),
		Timezone:    str("TZ", "UTC"),
	}

	if c.LogFormat != "json" && c.LogFormat != "text" {
		errs = append(errs, fmt.Errorf("FLIMSI_LOG_FORMAT must be json or text, got %q", c.LogFormat))
	}
	if _, err := time.LoadLocation(c.Timezone); err != nil {
		errs = append(errs, fmt.Errorf("TZ: %w", err))
	}

	mbRaw := str("FLIMSI_MAX_BUNDLE_MB", "25")
	if mb, err := strconv.Atoi(mbRaw); err != nil || mb < 1 || mb > 200 {
		errs = append(errs, fmt.Errorf("FLIMSI_MAX_BUNDLE_MB must be between 1 and 200, got %q", mbRaw))
	} else {
		c.MaxBundleBytes = int64(mb) << 20
	}

	insecure := str("FLIMSI_INSECURE_COOKIES", "false")
	if b, err := strconv.ParseBool(insecure); err != nil {
		errs = append(errs, fmt.Errorf("FLIMSI_INSECURE_COOKIES: %w", err))
	} else {
		c.InsecureCookies = b
	}

	mcpOn := str("FLIMSI_MCP_ENABLED", "false")
	if b, err := strconv.ParseBool(mcpOn); err != nil {
		errs = append(errs, fmt.Errorf("FLIMSI_MCP_ENABLED: %w", err))
	} else {
		c.MCPEnabled = b
	}

	for _, s := range strings.FieldsFunc(str("FLIMSI_TRUSTED_PROXIES", ""), func(r rune) bool { return r == ',' || r == ' ' }) {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			if a, aerr := netip.ParseAddr(s); aerr == nil {
				p = netip.PrefixFrom(a, a.BitLen())
			} else {
				errs = append(errs, fmt.Errorf("FLIMSI_TRUSTED_PROXIES: %w", err))
				continue
			}
		}
		c.TrustedProxies = append(c.TrustedProxies, p)
	}

	if key := str("FLIMSI_SECRET_KEY", ""); key != "" {
		b, err := base64.StdEncoding.DecodeString(key)
		if err != nil {
			b, err = base64.RawStdEncoding.DecodeString(key)
		}
		switch {
		case err != nil:
			errs = append(errs, errors.New("FLIMSI_SECRET_KEY must be base64 (try: openssl rand -base64 32)"))
		case len(b) < 32:
			errs = append(errs, fmt.Errorf("FLIMSI_SECRET_KEY must decode to at least 32 bytes, got %d", len(b)))
		default:
			c.SecretKey = b
		}
	}

	return c, errors.Join(errs...)
}

func readEnvFile(path string) (map[string]string, error) {
	vals := map[string]string{}
	if path == "" {
		return vals, nil
	}
	f, err := os.Open(path) //nolint:gosec // fixed config path
	if errors.Is(err, os.ErrNotExist) {
		return vals, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected KEY=VALUE", path, n)
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		}
		vals[strings.TrimSpace(k)] = v
	}
	return vals, sc.Err()
}
