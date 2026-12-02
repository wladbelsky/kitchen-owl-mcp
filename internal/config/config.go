// Package config loads kitchenowl-mcp settings from environment variables.
// Every secret variable also supports a *_FILE variant (Docker secrets).
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Mode selects the MCP transport.
type Mode string

// Transports.
const (
	ModeHTTP  Mode = "http"
	ModeStdio Mode = "stdio"
)

// Config is the complete runtime configuration.
type Config struct {
	Mode Mode

	// KitchenOwl
	KitchenOwlURL    string
	KitchenOwlToken  string // long-lived token: used by static-token auth and stdio mode
	DefaultHousehold int

	// HTTP server
	ListenAddr   string
	PublicURL    string // external base URL, e.g. https://mcp.example.com
	TrustProxy   bool   // honour X-Forwarded-For for client IPs (rate limiting, logs)
	AuthDisabled bool   // DANGEROUS: no auth at all (local testing only)

	// Static bearer token auth (Claude Code, API)
	APIToken string

	// Built-in OAuth 2.1 authorization server (claude.ai, Claude Code)
	OAuthEnabled         bool
	SecretKey            string
	DatabaseURL          string
	AllowedRedirectHosts []string
	AllowedUsers         []string
	StaticClientID       string
	StaticClientSecret   string
	AccessTokenTTL       time.Duration
	RefreshTokenTTL      time.Duration

	LogLevel  slog.Level
	LogFormat string // "text" or "json"
}

// Defaults.
const (
	DefaultListenAddr  = ":8080"
	DefaultDatabaseURL = "sqlite:///data/kitchenowl-mcp.db"
)

// DefaultRedirectHosts are the redirect URI hosts accepted for dynamically
// registered (DCR) and metadata-document (CIMD) clients: the hosted MCP
// connectors of popular assistants plus loopback for local clients. Only https
// is accepted on them (http only on loopback). Callback URLs as reported
// (2026-12, see README "Supported clients"):
var DefaultRedirectHosts = []string{
	// Claude (claude.ai, apps): https://claude.ai/api/mcp/auth_callback
	"claude.ai", "claude.com",
	// ChatGPT: https://chatgpt.com/connector_platform_oauth_redirect or
	// https://chatgpt.com/connector/oauth/{callback_id}
	"chatgpt.com",
	// Grok: https://grok.com/connectors-oauth-exchange-code/
	"grok.com",
	// Mistral Le Chat: https://callback.mistral.ai/v1/integrations_auth/oauth2_callback
	"callback.mistral.ai",
	// Perplexity: https://www.perplexity.ai/rest/connections/oauth_callback (+ enterprise.)
	"www.perplexity.ai", "enterprise.perplexity.ai",
	// Gemini app: https://oauth-redirect{,-sandbox,-test}.googleusercontent.com/{r,a}/<id>;
	// it registers all six URIs in one DCR request, so every host must be allowed
	"oauth-redirect.googleusercontent.com", "oauth-redirect-sandbox.googleusercontent.com",
	"oauth-redirect-test.googleusercontent.com",
	// Gemini Enterprise: https://vertexaisearch.cloud.google.com/oauth-redirect
	"vertexaisearch.cloud.google.com",
	// Microsoft Copilot Studio: https://global.consent.azure-apim.net/redirect/...
	"global.consent.azure-apim.net",
	// VS Code (web) and Cursor (web / cloud agents)
	"vscode.dev", "cursor.com", "www.cursor.com",
	// loopback: Claude Code, Codex, Gemini CLI, Cursor/VS Code/Windsurf desktop
	"localhost", "127.0.0.1", "[::1]",
}

// Load reads the configuration from the process environment.
func Load(mode Mode) (*Config, error) { return LoadFrom(mode, os.Getenv) }

// LoadFrom reads the configuration using getenv (handy for tests).
func LoadFrom(mode Mode, getenv func(string) string) (*Config, error) {
	var errs []error
	secret := func(name string) string {
		v, err := readSecret(getenv, name)
		if err != nil {
			errs = append(errs, err)
		}
		return v
	}
	c := &Config{
		Mode:                 mode,
		KitchenOwlURL:        strings.TrimRight(strings.TrimSpace(getenv("KITCHENOWL_URL")), "/"),
		KitchenOwlToken:      secret("KITCHENOWL_TOKEN"),
		ListenAddr:           orDefault(getenv("MCP_LISTEN_ADDR"), DefaultListenAddr),
		PublicURL:            strings.TrimRight(strings.TrimSpace(getenv("MCP_PUBLIC_URL")), "/"),
		APIToken:             secret("MCP_API_TOKEN"),
		SecretKey:            secret("MCP_SECRET_KEY"),
		DatabaseURL:          orDefault(getenv("MCP_DATABASE_URL"), DefaultDatabaseURL),
		AllowedRedirectHosts: splitList(getenv("OAUTH_ALLOWED_REDIRECT_HOSTS")),
		AllowedUsers:         splitList(getenv("OAUTH_ALLOWED_USERS")),
		StaticClientID:       strings.TrimSpace(getenv("OAUTH_CLIENT_ID")),
		StaticClientSecret:   secret("OAUTH_CLIENT_SECRET"),
		LogFormat:            strings.ToLower(orDefault(getenv("LOG_FORMAT"), "text")),
	}
	if len(c.AllowedRedirectHosts) == 0 {
		c.AllowedRedirectHosts = DefaultRedirectHosts
	}
	// OAUTH_EXTRA_REDIRECT_HOSTS adds hosts without repeating the whole list
	c.AllowedRedirectHosts = append(slices.Clone(c.AllowedRedirectHosts), splitList(getenv("OAUTH_EXTRA_REDIRECT_HOSTS"))...)

	var err error
	if c.DefaultHousehold, err = intEnv(getenv, "KITCHENOWL_DEFAULT_HOUSEHOLD", 0); err != nil {
		errs = append(errs, err)
	}
	if c.TrustProxy, err = boolEnv(getenv, "MCP_TRUST_PROXY", false); err != nil {
		errs = append(errs, err)
	}
	if c.AuthDisabled, err = boolEnv(getenv, "MCP_AUTH_DISABLED", false); err != nil {
		errs = append(errs, err)
	}
	// OAuth is enabled automatically when its prerequisites are configured.
	if c.OAuthEnabled, err = boolEnv(getenv, "OAUTH_ENABLED", c.PublicURL != "" && c.SecretKey != ""); err != nil {
		errs = append(errs, err)
	}
	if c.AccessTokenTTL, err = durationEnv(getenv, "OAUTH_ACCESS_TOKEN_TTL", time.Hour); err != nil {
		errs = append(errs, err)
	}
	if c.RefreshTokenTTL, err = durationEnv(getenv, "OAUTH_REFRESH_TOKEN_TTL", 30*24*time.Hour); err != nil {
		errs = append(errs, err)
	}
	if err := c.LogLevel.UnmarshalText([]byte(orDefault(getenv("LOG_LEVEL"), "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return c, c.Validate()
}

// Validate checks that the configuration is usable.
func (c *Config) Validate() error {
	var errs []error
	if c.KitchenOwlURL == "" {
		errs = append(errs, errors.New("KITCHENOWL_URL is required (e.g. http://kitchenowl:8080)"))
	} else if u, err := url.Parse(c.KitchenOwlURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, fmt.Errorf("KITCHENOWL_URL must be an http(s) URL, got %q", c.KitchenOwlURL))
	}
	if c.LogFormat != "text" && c.LogFormat != "json" {
		errs = append(errs, fmt.Errorf("LOG_FORMAT must be text or json, got %q", c.LogFormat))
	}

	switch c.Mode {
	case ModeStdio:
		if c.KitchenOwlToken == "" {
			errs = append(errs, errors.New("stdio mode needs KITCHENOWL_TOKEN (a KitchenOwl long-lived token)"))
		}
	case ModeHTTP:
		if c.APIToken != "" {
			if len(c.APIToken) < 32 {
				errs = append(errs, errors.New("MCP_API_TOKEN must be at least 32 characters (try: openssl rand -hex 32)"))
			}
			if c.KitchenOwlToken == "" {
				errs = append(errs, errors.New("MCP_API_TOKEN requires KITCHENOWL_TOKEN (the KitchenOwl long-lived token used for static-token requests)"))
			}
		}
		if c.OAuthEnabled {
			if c.PublicURL == "" {
				errs = append(errs, errors.New("OAuth needs MCP_PUBLIC_URL (e.g. https://mcp.example.com)"))
			} else if u, err := url.Parse(c.PublicURL); err != nil || u.Host == "" || u.Path != "" || !secureOrigin(u) {
				errs = append(errs, fmt.Errorf("MCP_PUBLIC_URL must be an https origin without path (http only for localhost), got %q", c.PublicURL))
			}
			if len(c.SecretKey) < 32 {
				errs = append(errs, errors.New("OAuth needs MCP_SECRET_KEY with at least 32 characters (try: openssl rand -hex 32)"))
			}
			if (c.StaticClientID == "") != (c.StaticClientSecret == "") {
				errs = append(errs, errors.New("OAUTH_CLIENT_ID and OAUTH_CLIENT_SECRET must be set together"))
			}
			if c.AccessTokenTTL < time.Minute || c.RefreshTokenTTL < c.AccessTokenTTL {
				errs = append(errs, errors.New("token TTLs: access >= 1m and refresh >= access required"))
			}
		}
		if !c.OAuthEnabled && c.APIToken == "" && !c.AuthDisabled {
			errs = append(errs, errors.New("no authentication configured: set MCP_PUBLIC_URL + MCP_SECRET_KEY (OAuth) and/or MCP_API_TOKEN + KITCHENOWL_TOKEN (static token); MCP_AUTH_DISABLED=true is for local testing only"))
		}
		if c.AuthDisabled && c.KitchenOwlToken == "" {
			errs = append(errs, errors.New("MCP_AUTH_DISABLED requires KITCHENOWL_TOKEN"))
		}
	default:
		errs = append(errs, fmt.Errorf("unknown mode %q", c.Mode))
	}
	return errors.Join(errs...)
}

// ResourceURL is the canonical URL of the MCP endpoint (OAuth resource identifier).
func (c *Config) ResourceURL() string { return c.PublicURL + "/mcp" }

// secureOrigin allows https, or plain http for loopback development setups.
func secureOrigin(u *url.URL) bool {
	return u.Scheme == "https" || (u.Scheme == "http" && isLoopback(u.Hostname()))
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func readSecret(getenv func(string) string, name string) (string, error) {
	if path := strings.TrimSpace(getenv(name + "_FILE")); path != "" {
		b, err := os.ReadFile(path) //nolint:gosec // reading the operator-supplied secret file is the point
		if err != nil {
			return "", fmt.Errorf("%s_FILE: %w", name, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return strings.TrimSpace(getenv(name)), nil
}

func orDefault(v, def string) string {
	if v = strings.TrimSpace(v); v == "" {
		return def
	}
	return v
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func intEnv(getenv func(string) string, name string, def int) (int, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return def, nil
	}
	i, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return i, nil
}

func boolEnv(getenv func(string) string, name string, def bool) (bool, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s: %w", name, err)
	}
	return b, nil
}

func durationEnv(getenv func(string) string, name string, def time.Duration) (time.Duration, error) {
	v := strings.TrimSpace(getenv(name))
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return d, nil
}
