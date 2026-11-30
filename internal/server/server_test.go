package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/config"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl/kofake"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/server"
)

const apiToken = "static-token-static-token-static-token-1234"

type bearer struct {
	token string
	base  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func setup(t *testing.T, mutate func(*config.Config)) (*httptest.Server, *kofake.Server) {
	t.Helper()
	ko := kofake.New()
	t.Cleanup(ko.Close)
	uid := ko.AddUser("alice", "secret", "Alice")
	ko.AddToken("alice-llt", uid)
	ko.AddHousehold("Home", uid)

	var h http.Handler
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(web.Close)
	cfg := &config.Config{
		Mode: config.ModeHTTP, KitchenOwlURL: ko.URL, KitchenOwlToken: "alice-llt", APIToken: apiToken,
		PublicURL: web.URL, OAuthEnabled: true, SecretKey: "0123456789abcdef0123456789abcdef",
		DatabaseURL: "sqlite::memory:", AllowedRedirectHosts: config.DefaultRedirectHosts,
	}
	if mutate != nil {
		mutate(cfg)
	}
	srv, err := server.New(context.Background(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	h = srv.Handler()
	return web, ko
}

func connect(t *testing.T, url, token string) *mcp.ClientSession {
	t.Helper()
	tr := &mcp.StreamableClientTransport{Endpoint: url + "/mcp", HTTPClient: &http.Client{Transport: bearer{token, http.DefaultTransport}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestUnauthenticatedGetsChallenge(t *testing.T) {
	web, _ := setup(t, nil)
	resp, err := http.Post(web.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 401 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ch := resp.Header.Get("WWW-Authenticate"); !strings.Contains(ch, "resource_metadata=\""+web.URL+"/.well-known/oauth-protected-resource/mcp\"") {
		t.Fatalf("challenge %q", ch)
	}

	resp, err = http.Get(web.URL + "/.well-known/oauth-protected-resource/mcp")
	if err != nil {
		t.Fatal(err)
	}
	var prm map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&prm)
	_ = resp.Body.Close()
	if prm["resource"] != web.URL+"/mcp" || prm["authorization_servers"].([]any)[0] != web.URL {
		t.Fatalf("prm %v", prm)
	}
}

func TestStaticTokenToolCall(t *testing.T) {
	web, ko := setup(t, nil)
	cs := connect(t, web.URL, apiToken)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "create_recipe", Arguments: map[string]any{"name": "Toast"}})
	if err != nil || res.IsError {
		t.Fatalf("call: %v %+v", err, res)
	}
	if ko.RecipeCount() != 1 {
		t.Fatal("recipe was not created")
	}
	if cs.InitializeResult().Instructions == "" {
		t.Fatal("instructions missing")
	}
}

func TestWrongTokenRejected(t *testing.T) {
	web, _ := setup(t, nil)
	tr := &mcp.StreamableClientTransport{Endpoint: web.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{"nope", http.DefaultTransport}}}
	if _, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(context.Background(), tr, nil); err == nil {
		t.Fatal("expected connection failure")
	}
}

func TestHealthAndReady(t *testing.T) {
	web, _ := setup(t, nil)
	for _, p := range []string{"/healthz", "/readyz", "/.well-known/oauth-authorization-server"} {
		resp, err := http.Get(web.URL + p)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %v %v", p, err, resp.StatusCode)
		}
	}
}

func TestStaticOnlyHasNoOAuthEndpoints(t *testing.T) {
	web, _ := setup(t, func(c *config.Config) { c.OAuthEnabled = false })
	resp, _ := http.Get(web.URL + "/.well-known/oauth-authorization-server")
	if resp.StatusCode != 404 {
		t.Fatalf("oauth metadata must not exist: %d", resp.StatusCode)
	}
	cs := connect(t, web.URL, apiToken)
	if _, err := cs.ListTools(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestHealthURL(t *testing.T) {
	if got := server.HealthURL(":8080"); got != "http://127.0.0.1:8080/healthz" {
		t.Fatal(got)
	}
	if got := server.HealthURL("0.0.0.0:9000"); got != "http://0.0.0.0:9000/healthz" {
		t.Fatal(got)
	}
}

func TestOAuthTokenReachesTools(t *testing.T) {
	web, _ := setup(t, nil)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	redirect := "http://localhost:4567/callback"

	// 1. dynamic client registration
	resp, err := http.Post(web.URL+"/oauth/register", "application/json",
		strings.NewReader(`{"client_name":"Claude Code","redirect_uris":["`+redirect+`"],"token_endpoint_auth_method":"none"}`))
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("register: %v %d", err, resp.StatusCode)
	}
	var reg map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&reg)
	clientID := reg["client_id"].(string)

	// 2. authorization page
	verifier := strings.Repeat("v", 64)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect}, "state": {"s"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "resource": {web.URL + "/mcp"}}
	resp, err = noRedirect.Get(web.URL + "/oauth/authorize?" + q.Encode())
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("authorize: %v %d", err, resp.StatusCode)
	}
	page, _ := io.ReadAll(resp.Body)
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(page)[1]
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		cookie = c
	}

	// 3. login
	form := url.Values{"csrf": {string(csrf)}, "client_id": {clientID}, "redirect_uri": {redirect}, "state": {"s"},
		"code_challenge": {challenge}, "resource": {web.URL + "/mcp"}, "mode": {"password"}, "username": {"alice"},
		"password": {"secret"}, "action": {"approve"}}
	req, _ := http.NewRequest(http.MethodPost, web.URL+"/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	resp, err = noRedirect.Do(req)
	if err != nil || resp.StatusCode != 302 {
		t.Fatalf("login: %v %d", err, resp.StatusCode)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))

	// 4. token exchange
	resp, err = http.PostForm(web.URL+"/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")},
		"client_id": {clientID}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("token: %v %d", err, resp.StatusCode)
	}
	var tok map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&tok)

	// 5. MCP call with the OAuth access token
	cs := connect(t, web.URL, tok["access_token"].(string))
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_households"})
	if err != nil || res.IsError {
		t.Fatalf("tool call: %v %+v", err, res)
	}
	if !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"Home"`) {
		t.Fatalf("unexpected result %+v", res.Content[0])
	}
}

// Users often paste the bare origin into Claude; it must behave like /mcp.
func TestRootURLAlias(t *testing.T) {
	web, _ := setup(t, nil)
	resp, err := http.Post(web.URL+"/", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 401 {
		t.Fatalf("POST / status %d", resp.StatusCode)
	}
	if ch := resp.Header.Get("WWW-Authenticate"); !strings.Contains(ch, `resource_metadata="`+web.URL+`/.well-known/oauth-protected-resource"`) {
		t.Fatalf("challenge %q", ch)
	}
	resp, err = http.Get(web.URL + "/.well-known/oauth-protected-resource")
	if err != nil {
		t.Fatal(err)
	}
	var prm map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&prm)
	_ = resp.Body.Close()
	if prm["resource"] != web.URL+"/" {
		t.Fatalf("root prm %v", prm)
	}

	tr := &mcp.StreamableClientTransport{Endpoint: web.URL + "/", HTTPClient: &http.Client{Transport: bearer{apiToken, http.DefaultTransport}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(context.Background(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	if _, err := cs.ListTools(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	// a browser still gets the info page
	resp, _ = http.Get(web.URL + "/")
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(body), "MCP endpoint") {
		t.Fatalf("info page: %d %s", resp.StatusCode, body)
	}
}
