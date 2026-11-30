package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	secret32 = "0123456789abcdef0123456789abcdef"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestOAuthAutoEnabled(t *testing.T) {
	c, err := LoadFrom(ModeHTTP, env(map[string]string{
		"KITCHENOWL_URL": "http://kitchenowl:8080/",
		"MCP_PUBLIC_URL": "https://mcp.example.com/",
		"MCP_SECRET_KEY": secret32,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !c.OAuthEnabled || c.KitchenOwlURL != "http://kitchenowl:8080" || c.ResourceURL() != "https://mcp.example.com/mcp" {
		t.Fatalf("unexpected %+v", c)
	}
	if c.DatabaseURL != DefaultDatabaseURL || c.AccessTokenTTL != time.Hour || len(c.AllowedRedirectHosts) == 0 {
		t.Fatalf("defaults not applied: %+v", c)
	}
}

func TestStaticTokenOnly(t *testing.T) {
	c, err := LoadFrom(ModeHTTP, env(map[string]string{
		"KITCHENOWL_URL":   "http://kitchenowl:8080",
		"MCP_API_TOKEN":    secret32,
		"KITCHENOWL_TOKEN": "llt",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.OAuthEnabled {
		t.Fatal("OAuth must be off without public URL")
	}
}

func TestSecretFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(p, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadFrom(ModeStdio, env(map[string]string{
		"KITCHENOWL_URL":        "https://ko.example.com",
		"KITCHENOWL_TOKEN_FILE": p,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.KitchenOwlToken != "from-file" {
		t.Fatalf("got %q", c.KitchenOwlToken)
	}
}

func TestValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		mode Mode
		env  map[string]string
		want string
	}{
		{"no url", ModeStdio, map[string]string{"KITCHENOWL_TOKEN": "x"}, "KITCHENOWL_URL is required"},
		{"bad url", ModeStdio, map[string]string{"KITCHENOWL_URL": "kitchenowl:8080", "KITCHENOWL_TOKEN": "x"}, "must be an http(s) URL"},
		{"stdio no token", ModeStdio, map[string]string{"KITCHENOWL_URL": "http://k"}, "stdio mode needs KITCHENOWL_TOKEN"},
		{"no auth", ModeHTTP, map[string]string{"KITCHENOWL_URL": "http://k"}, "no authentication configured"},
		{"short api token", ModeHTTP, map[string]string{"KITCHENOWL_URL": "http://k", "MCP_API_TOKEN": "short", "KITCHENOWL_TOKEN": "x"}, "at least 32"},
		{"api token w/o ko token", ModeHTTP, map[string]string{"KITCHENOWL_URL": "http://k", "MCP_API_TOKEN": secret32}, "requires KITCHENOWL_TOKEN"},
		{"http public url", ModeHTTP, map[string]string{"KITCHENOWL_URL": "http://k", "MCP_PUBLIC_URL": "http://mcp.example.com", "MCP_SECRET_KEY": secret32}, "must be an https origin"},
		{"public url with path", ModeHTTP, map[string]string{"KITCHENOWL_URL": "http://k", "MCP_PUBLIC_URL": "https://x.com/mcp", "MCP_SECRET_KEY": secret32}, "must be an https origin"},
		{"short secret", ModeHTTP, map[string]string{"KITCHENOWL_URL": "http://k", "MCP_PUBLIC_URL": "https://x.com", "MCP_SECRET_KEY": "short", "OAUTH_ENABLED": "true"}, "MCP_SECRET_KEY"},
		{"half static client", ModeHTTP, map[string]string{"KITCHENOWL_URL": "http://k", "MCP_PUBLIC_URL": "https://x.com", "MCP_SECRET_KEY": secret32, "OAUTH_CLIENT_ID": "id"}, "must be set together"},
		{"bad bool", ModeHTTP, map[string]string{"KITCHENOWL_URL": "http://k", "MCP_TRUST_PROXY": "maybe"}, "MCP_TRUST_PROXY"},
		{"bad duration", ModeHTTP, map[string]string{"KITCHENOWL_URL": "http://k", "OAUTH_ACCESS_TOKEN_TTL": "soon"}, "OAUTH_ACCESS_TOKEN_TTL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadFrom(tc.mode, env(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestLocalhostHTTPPublicURLAllowed(t *testing.T) {
	_, err := LoadFrom(ModeHTTP, env(map[string]string{
		"KITCHENOWL_URL": "http://k", "MCP_PUBLIC_URL": "http://localhost:8080", "MCP_SECRET_KEY": secret32,
	}))
	if err != nil {
		t.Fatal(err)
	}
}
