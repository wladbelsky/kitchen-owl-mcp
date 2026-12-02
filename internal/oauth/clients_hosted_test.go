package oauth

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/config"
)

// Redirect URIs that hosted assistants register (see config.DefaultRedirectHosts).
var hostedClients = map[string][]string{
	"ChatGPT":    {"https://chatgpt.com/connector_platform_oauth_redirect", "https://chatgpt.com/connector/oauth/abc123"},
	"Grok":       {"https://grok.com/connectors-oauth-exchange-code/"},
	"Le Chat":    {"https://callback.mistral.ai/v1/integrations_auth/oauth2_callback"},
	"Perplexity": {"https://www.perplexity.ai/rest/connections/oauth_callback", "https://enterprise.perplexity.ai/rest/connections/oauth_callback"},
	"Gemini": { // all six arrive in a single registration
		"https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-52daa21ec0e98956d5f21956",
		"https://oauth-redirect.googleusercontent.com/a/user_bound_custom-mcp-52daa21ec0e98956d5f21956",
		"https://oauth-redirect-sandbox.googleusercontent.com/r/user_bound_custom-mcp-52daa21ec0e98956d5f21956",
		"https://oauth-redirect-sandbox.googleusercontent.com/a/user_bound_custom-mcp-52daa21ec0e98956d5f21956",
		"https://oauth-redirect-test.googleusercontent.com/r/user_bound_custom-mcp-52daa21ec0e98956d5f21956",
		"https://oauth-redirect-test.googleusercontent.com/a/user_bound_custom-mcp-52daa21ec0e98956d5f21956",
	},
	"Gemini Enterprise": {"https://vertexaisearch.cloud.google.com/oauth-redirect"},
	"Copilot Studio":    {"https://global.consent.azure-apim.net/redirect/cr123-5fkitchenowl-5f0123456789abcdef"},
	"VS Code":           {"https://vscode.dev/redirect", "http://127.0.0.1:33418/"},
	"Cursor":            {"https://www.cursor.com/agents/mcp/oauth/callback", "http://localhost:8787/callback"},
}

func TestHostedAssistantsCanRegister(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.AllowedRedirectHosts = config.DefaultRedirectHosts })
	for name, uris := range hostedClients {
		resp, body := h.postJSON("/oauth/register", map[string]any{"client_name": name, "redirect_uris": uris})
		if resp.StatusCode != http.StatusCreated {
			t.Errorf("%s: %d %v", name, resp.StatusCode, body)
			continue
		}
		c, err := h.srv.lookupClient(context.Background(), body["client_id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range uris {
			if !h.srv.redirectAllowed(c, u) {
				t.Errorf("%s: %s not allowed at /authorize", name, u)
			}
		}
	}
	// plain http on a hosted domain and look-alike hosts stay rejected
	for _, u := range []string{"http://grok.com/connectors-oauth-exchange-code/", "https://evil-grok.com/cb", "https://grok.com.evil.example/cb"} {
		if h.srv.checkRedirectHost(u) == nil {
			t.Errorf("%s must be rejected", u)
		}
	}
}

type docTransport map[string]string

func (d docTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body, ok := d[r.URL.String()]
	if !ok {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestMetadataDocumentAuthMethods(t *testing.T) {
	docs := docTransport{
		"https://chatgpt.com/oauth/client.json": `{"client_id":"https://chatgpt.com/oauth/client.json","client_name":"ChatGPT",
			"redirect_uris":["https://chatgpt.com/connector_platform_oauth_redirect"],"token_endpoint_auth_method":"private_key_jwt",
			"jwks_uri":"https://chatgpt.com/oauth/jwks.json"}`,
		"https://chatgpt.com/oauth/secret.json": `{"client_id":"https://chatgpt.com/oauth/secret.json",
			"redirect_uris":["https://chatgpt.com/cb"],"token_endpoint_auth_method":"client_secret_basic"}`,
	}
	h := newHarness(t, func(c *Config) {
		c.AllowedRedirectHosts = config.DefaultRedirectHosts
		c.HTTPClient = &http.Client{Transport: docs}
	})
	c, err := h.srv.lookupClient(context.Background(), "https://chatgpt.com/oauth/client.json")
	if err != nil {
		t.Fatalf("private_key_jwt document must be accepted as a public client: %v", err)
	}
	if c.SecretHash != "" || c.Name != "ChatGPT" || !h.srv.redirectAllowed(c, "https://chatgpt.com/connector_platform_oauth_redirect") {
		t.Fatalf("unexpected client %+v", c)
	}
	if _, err := h.srv.lookupClient(context.Background(), "https://chatgpt.com/oauth/secret.json"); err == nil {
		t.Fatal("shared-secret methods are forbidden in metadata documents")
	}
}
