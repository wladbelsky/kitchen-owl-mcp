package config

import (
	"slices"
	"testing"
)

func TestExtraRedirectHostsAreAppended(t *testing.T) {
	base := map[string]string{"KITCHENOWL_URL": "http://ko:8080", "MCP_PUBLIC_URL": "https://mcp.example.com", "MCP_SECRET_KEY": secret32}

	base["OAUTH_EXTRA_REDIRECT_HOSTS"] = "chat.example.com, other.example"
	c, err := LoadFrom(ModeHTTP, env(base))
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"claude.ai", "grok.com", "chatgpt.com", "chat.example.com", "other.example"} {
		if !slices.Contains(c.AllowedRedirectHosts, h) {
			t.Errorf("%s missing from %v", h, c.AllowedRedirectHosts)
		}
	}
	if len(DefaultRedirectHosts) == len(c.AllowedRedirectHosts) {
		t.Fatal("defaults must not be modified in place")
	}

	// an explicit list replaces the defaults; extras still apply
	base["OAUTH_ALLOWED_REDIRECT_HOSTS"] = "claude.ai"
	if c, err = LoadFrom(ModeHTTP, env(base)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.AllowedRedirectHosts, []string{"claude.ai", "chat.example.com", "other.example"}) {
		t.Fatalf("got %v", c.AllowedRedirectHosts)
	}
}
