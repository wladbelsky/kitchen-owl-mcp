package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl/kofake"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/store"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/store/sqlite"
)

const redirectURI = "https://claude.ai/api/mcp/auth_callback"

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type harness struct {
	t     *testing.T
	alice int
	ko    *kofake.Server
	srv   *Server
	web   *httptest.Server
	http  *http.Client
	clock *clock
}

func newHarness(t *testing.T, mutate func(*Config)) *harness {
	t.Helper()
	ko := kofake.New()
	t.Cleanup(ko.Close)
	alice := ko.AddUser("alice", "secret", "Alice")
	ko.AddHousehold("Home", alice)

	st, err := sqlite.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	clk := &clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	mux := http.NewServeMux()
	web := httptest.NewServer(mux)
	t.Cleanup(web.Close)
	cfg := Config{
		Issuer: web.URL, Resource: web.URL + "/mcp", KitchenOwl: kitchenowl.New(ko.URL, ""), Store: st,
		SecretKey: []byte("0123456789abcdef0123456789abcdef"), AllowedRedirectHosts: []string{"claude.ai", "localhost", "127.0.0.1"},
		Now: clk.Now,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	srv, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv.Register(mux)
	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &harness{t: t, alice: alice, ko: ko, srv: srv, web: web, http: hc, clock: clk}
}

func (h *harness) postJSON(path string, body any) (*http.Response, map[string]any) {
	h.t.Helper()
	b, _ := json.Marshal(body)
	resp, err := h.http.Post(h.web.URL+path, "application/json", strings.NewReader(string(b)))
	if err != nil {
		h.t.Fatal(err)
	}
	return resp, decode(h.t, resp)
}

func (h *harness) postForm(path string, form url.Values) *http.Response {
	h.t.Helper()
	resp, err := h.http.PostForm(h.web.URL+path, form)
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func decode(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	var m map[string]any
	b, _ := io.ReadAll(resp.Body)
	if len(b) > 0 {
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("decode %q: %v", b, err)
		}
	}
	return m
}

func (h *harness) register(redirects ...string) string {
	h.t.Helper()
	if len(redirects) == 0 {
		redirects = []string{redirectURI}
	}
	resp, body := h.postJSON("/oauth/register", map[string]any{"client_name": "Claude", "redirect_uris": redirects, "token_endpoint_auth_method": "none"})
	if resp.StatusCode != http.StatusCreated {
		h.t.Fatalf("register: %d %v", resp.StatusCode, body)
	}
	return body["client_id"].(string)
}

const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk-long-enough-verifier"

var csrfRe = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// authorize performs GET /oauth/authorize and returns the CSRF token from the form.
func (h *harness) authorize(clientID string, extra url.Values) (string, *http.Response) {
	h.t.Helper()
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirectURI},
		"state": {"xyz"}, "code_challenge": {pkceS256(verifier)}, "code_challenge_method": {"S256"}, "resource": {h.web.URL + "/mcp"}}
	for k, v := range extra {
		q[k] = v
	}
	resp, err := h.http.Get(h.web.URL + "/oauth/authorize?" + q.Encode())
	if err != nil {
		h.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	m := csrfRe.FindSubmatch(b)
	if m == nil {
		return "", resp
	}
	return string(m[1]), resp
}

func (h *harness) loginForm(clientID, csrf string) url.Values {
	return url.Values{"csrf": {csrf}, "client_id": {clientID}, "redirect_uri": {redirectURI}, "state": {"xyz"},
		"code_challenge": {pkceS256(verifier)}, "resource": {h.web.URL + "/mcp"}, "mode": {"password"},
		"username": {"alice"}, "password": {"secret"}, "action": {"approve"}}
}

// login runs the whole browser part and returns the authorization code.
func (h *harness) login(clientID string) string {
	h.t.Helper()
	csrf, resp := h.authorize(clientID, nil)
	if resp.StatusCode != 200 || csrf == "" {
		h.t.Fatalf("authorize page: %d", resp.StatusCode)
	}
	resp = h.postForm("/oauth/authorize", h.loginForm(clientID, csrf))
	if resp.StatusCode != http.StatusFound {
		b, _ := io.ReadAll(resp.Body)
		h.t.Fatalf("login: %d %s", resp.StatusCode, b)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if !strings.HasPrefix(loc.String(), redirectURI) || loc.Query().Get("state") != "xyz" || loc.Query().Get("iss") != h.web.URL {
		h.t.Fatalf("bad redirect %s", loc)
	}
	return loc.Query().Get("code")
}

func (h *harness) exchange(clientID, code string) (*http.Response, map[string]any) {
	resp := h.postForm("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"redirect_uri": {redirectURI}, "code_verifier": {verifier}, "resource": {h.web.URL + "/mcp"}})
	return resp, decode(h.t, resp)
}

func TestMetadata(t *testing.T) {
	h := newHarness(t, nil)
	resp, err := http.Get(h.web.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, resp)
	if m["issuer"] != h.web.URL || m["token_endpoint"] != h.web.URL+"/oauth/token" || m["registration_endpoint"] == nil {
		t.Fatalf("metadata %v", m)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("metadata must allow CORS")
	}
}

func TestRegistrationValidation(t *testing.T) {
	h := newHarness(t, nil)
	for _, bad := range [][]string{{"https://evil.example/cb"}, {"http://claude.ai/cb"}, {"https://claude.ai/cb#frag"}, {}} {
		resp, body := h.postJSON("/oauth/register", map[string]any{"redirect_uris": bad})
		if resp.StatusCode != 400 {
			t.Errorf("%v: expected 400, got %d %v", bad, resp.StatusCode, body)
		}
	}
	resp, body := h.postJSON("/oauth/register", map[string]any{"redirect_uris": []string{redirectURI}, "token_endpoint_auth_method": "client_secret_post"})
	if resp.StatusCode != 201 || body["client_secret"] == nil {
		t.Fatalf("confidential registration: %d %v", resp.StatusCode, body)
	}
}

func TestFullFlowRefreshAndRevoke(t *testing.T) {
	h := newHarness(t, nil)
	clientID := h.register()
	code := h.login(clientID)

	resp, tok := h.exchange(clientID, code)
	if resp.StatusCode != 200 || tok["token_type"] != "Bearer" || tok["refresh_token"] == nil {
		t.Fatalf("token: %d %v", resp.StatusCode, tok)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("token response must not be cached")
	}
	// codes are single use
	if resp, _ := h.exchange(clientID, code); resp.StatusCode != 400 {
		t.Fatalf("code reuse: %d", resp.StatusCode)
	}

	sess, err := h.srv.VerifyAccessToken(context.Background(), tok["access_token"].(string))
	if err != nil || sess.Username != "alice" {
		t.Fatalf("verify: %v %+v", err, sess)
	}
	if !h.ko.HasToken(sess.KitchenOwlToken) {
		t.Fatal("the long-lived KitchenOwl token must be valid")
	}
	if n := countLogins(h.ko); n != 1 {
		t.Fatalf("expected one login, got %d", n)
	}
	// the temporary login session must have been logged out again (only the llt remains)
	if !contains(h.ko.Requests, "DELETE /api/auth") {
		t.Fatal("temporary session was not logged out")
	}

	// refresh rotation
	rt := tok["refresh_token"].(string)
	resp = h.postForm("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {clientID}})
	tok2 := decode(t, resp)
	if resp.StatusCode != 200 || tok2["access_token"] == tok["access_token"] {
		t.Fatalf("refresh: %d %v", resp.StatusCode, tok2)
	}
	resp = h.postForm("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {clientID}})
	if resp.StatusCode != 400 {
		t.Fatalf("old refresh token must be rejected, got %d", resp.StatusCode)
	}

	// access token expiry
	h.clock.Advance(2 * time.Hour)
	if _, err := h.srv.VerifyAccessToken(context.Background(), tok2["access_token"].(string)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expired access token accepted: %v", err)
	}

	// revoke ends the grant and the KitchenOwl token
	resp = h.postForm("/oauth/revoke", url.Values{"token": {tok2["refresh_token"].(string)}, "client_id": {clientID}})
	if resp.StatusCode != 200 {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	if h.ko.HasToken(sess.KitchenOwlToken) {
		t.Fatal("KitchenOwl token must be revoked with the grant")
	}
	resp = h.postForm("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok2["refresh_token"].(string)}, "client_id": {clientID}})
	if resp.StatusCode != 400 {
		t.Fatalf("revoked refresh token accepted: %d", resp.StatusCode)
	}
}

func countLogins(ko *kofake.Server) int {
	n := 0
	for _, r := range ko.Requests {
		if r == "POST /api/auth" {
			n++
		}
	}
	return n
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func TestLoginErrorsAndDeny(t *testing.T) {
	h := newHarness(t, nil)
	clientID := h.register()
	csrf, _ := h.authorize(clientID, nil)

	form := h.loginForm(clientID, csrf)
	form.Set("password", "wrong")
	resp := h.postForm("/oauth/authorize", form)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "Wrong username or password") {
		t.Fatalf("wrong password: %d %s", resp.StatusCode, b)
	}

	form = h.loginForm(clientID, csrf)
	form.Set("action", "deny")
	resp = h.postForm("/oauth/authorize", form)
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != 302 || loc.Query().Get("error") != "access_denied" || loc.Query().Get("state") != "xyz" {
		t.Fatalf("deny: %d %s", resp.StatusCode, loc)
	}

	form = h.loginForm(clientID, "forged")
	if resp := h.postForm("/oauth/authorize", form); resp.StatusCode != 403 {
		t.Fatalf("csrf: %d", resp.StatusCode)
	}
}

func TestAuthorizeRequestValidation(t *testing.T) {
	h := newHarness(t, nil)
	clientID := h.register()

	// unknown client / bad redirect: error page, no redirect
	if _, resp := h.authorize("nope", nil); resp.StatusCode != 400 {
		t.Fatalf("unknown client: %d", resp.StatusCode)
	}
	if _, resp := h.authorize(clientID, url.Values{"redirect_uri": {"https://claude.ai/other"}}); resp.StatusCode != 400 {
		t.Fatalf("unregistered redirect: %d", resp.StatusCode)
	}
	// protocol errors are redirected back to the client
	for name, extra := range map[string]url.Values{
		"invalid_request":           {"code_challenge_method": {"plain"}},
		"unsupported_response_type": {"response_type": {"token"}},
		"invalid_target":            {"resource": {"https://other.example/mcp"}},
	} {
		_, resp := h.authorize(clientID, extra)
		loc, _ := url.Parse(resp.Header.Get("Location"))
		if resp.StatusCode != 302 || loc.Query().Get("error") != name {
			t.Errorf("%s: %d %s", name, resp.StatusCode, loc)
		}
	}
}

func TestPKCEFailureBurnsGrant(t *testing.T) {
	h := newHarness(t, nil)
	clientID := h.register()
	code := h.login(clientID)
	resp := h.postForm("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"redirect_uri": {redirectURI}, "code_verifier": {"wrong-verifier-wrong-verifier-wrong-verifier-123"}})
	if body := decode(t, resp); resp.StatusCode != 400 || body["error"] != "invalid_grant" {
		t.Fatalf("pkce: %d %v", resp.StatusCode, body)
	}
}

func TestAllowedUsers(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.AllowedUsers = []string{"bob"} })
	clientID := h.register()
	csrf, _ := h.authorize(clientID, nil)
	resp := h.postForm("/oauth/authorize", h.loginForm(clientID, csrf))
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "not allowed") {
		t.Fatalf("expected rejection, got %d", resp.StatusCode)
	}
}

func TestTokenModeDoesNotRevokeUserToken(t *testing.T) {
	h := newHarness(t, nil)
	uid := h.ko.AddUser("sso", "x", "SSO user")
	h.ko.AddToken("users-own-llt", uid)
	clientID := h.register()
	csrf, _ := h.authorize(clientID, nil)
	form := h.loginForm(clientID, csrf)
	form.Set("mode", "token")
	form.Set("token", "users-own-llt")
	resp := h.postForm("/oauth/authorize", form)
	if resp.StatusCode != 302 {
		t.Fatalf("token login: %d", resp.StatusCode)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	_, tok := h.exchange(clientID, loc.Query().Get("code"))
	sess, err := h.srv.VerifyAccessToken(context.Background(), tok["access_token"].(string))
	if err != nil || sess.Username != "sso" || sess.KitchenOwlToken != "users-own-llt" {
		t.Fatalf("verify: %v %+v", err, sess)
	}
	h.postForm("/oauth/revoke", url.Values{"token": {tok["access_token"].(string)}, "client_id": {clientID}})
	if !h.ko.HasToken("users-own-llt") {
		t.Fatal("a user-supplied token must not be revoked")
	}
	if _, err := h.srv.VerifyAccessToken(context.Background(), tok["access_token"].(string)); err == nil {
		t.Fatal("access token must be revoked")
	}
}

func TestStaticClient(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.StaticClientID, c.StaticClientSecret = "claude-static", "s3cret-s3cret" })
	code := h.login("claude-static")
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI}, "code_verifier": {verifier}}
	req, _ := http.NewRequest(http.MethodPost, h.web.URL+"/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth("claude-static", "wrong")
	resp, _ := h.http.Do(req)
	if resp.StatusCode != 401 {
		t.Fatalf("wrong secret: %d", resp.StatusCode)
	}
	// the code was not consumed by the failed client authentication
	req, _ = http.NewRequest(http.MethodPost, h.web.URL+"/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth("claude-static", "s3cret-s3cret")
	resp, _ = h.http.Do(req)
	if body := decode(t, resp); resp.StatusCode != 200 {
		t.Fatalf("static client: %d %v", resp.StatusCode, body)
	}
}

func TestLoopbackRedirectAnyPort(t *testing.T) {
	h := newHarness(t, nil)
	clientID := h.register("http://localhost:33418/callback")
	c, _ := h.srv.lookupClient(context.Background(), clientID)
	if !h.srv.redirectAllowed(c, "http://localhost:51234/callback") {
		t.Fatal("loopback port must be flexible")
	}
	if h.srv.redirectAllowed(c, "http://localhost:51234/other") {
		t.Fatal("loopback path must match")
	}
}

func TestClientMetadataDocumentHostRestrictions(t *testing.T) {
	h := newHarness(t, nil)
	for _, id := range []string{"https://evil.example/client.json", "https://localhost/client.json", "https://claude.ai/"} {
		if _, err := h.srv.lookupClient(context.Background(), id); err == nil {
			t.Errorf("%s must be rejected", id)
		}
	}
}

func TestJanitorRevokesStaleGrants(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.RefreshTokenTTL = 2 * time.Hour })
	clientID := h.register()
	_, tok := h.exchange(clientID, h.login(clientID))
	sess, _ := h.srv.VerifyAccessToken(context.Background(), tok["access_token"].(string))

	h.srv.Cleanup(context.Background())
	if !h.ko.HasToken(sess.KitchenOwlToken) {
		t.Fatal("active grant must survive cleanup")
	}
	h.clock.Advance(3 * time.Hour)
	h.srv.Cleanup(context.Background())
	if h.ko.HasToken(sess.KitchenOwlToken) {
		t.Fatal("stale grant's KitchenOwl token must be revoked")
	}
}

func TestLoginRateLimit(t *testing.T) {
	h := newHarness(t, nil)
	clientID := h.register()
	csrf, _ := h.authorize(clientID, nil)
	form := h.loginForm(clientID, csrf)
	form.Set("password", "wrong")
	var last int
	for i := 0; i < 7; i++ {
		last = h.postForm("/oauth/authorize", form).StatusCode
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after many attempts, got %d", last)
	}
}

// Chrome applies CSP form-action to the redirect after the login POST, so the
// client's redirect origin must be allowed or the browser silently stays on the page.
func TestLoginPageCSPAllowsRedirectOrigin(t *testing.T) {
	h := newHarness(t, nil)
	_, resp := h.authorize(h.register(), nil)
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "form-action 'self' https://claude.ai;") {
		t.Fatalf("CSP must allow the redirect origin in form-action: %q", csp)
	}
	if !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("CSP lost frame-ancestors: %q", csp)
	}
}

// Revoking while KitchenOwl is unreachable must cut access immediately and
// retry the KitchenOwl revocation later instead of forgetting the token.
func TestRevokeRetriesWhenKitchenOwlDown(t *testing.T) {
	h := newHarness(t, nil)
	clientID := h.register()
	_, tok := h.exchange(clientID, h.login(clientID))
	sess, err := h.srv.VerifyAccessToken(context.Background(), tok["access_token"].(string))
	if err != nil {
		t.Fatal(err)
	}

	h.ko.SetLogoutStatus(http.StatusServiceUnavailable)
	resp := h.postForm("/oauth/revoke", url.Values{"token": {tok["refresh_token"].(string)}, "client_id": {clientID}})
	if resp.StatusCode != 200 {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	if _, err := h.srv.VerifyAccessToken(context.Background(), tok["access_token"].(string)); !errors.Is(err, ErrInvalidToken) {
		t.Fatal("access must be revoked immediately")
	}
	if !h.ko.HasToken(sess.KitchenOwlToken) {
		t.Fatal("precondition: KitchenOwl token still exists upstream")
	}

	// janitor while KitchenOwl is still down: grant is kept for a retry
	h.clock.Advance(2 * time.Hour)
	h.srv.Cleanup(context.Background())
	if _, err := h.srv.cfg.Store.GetGrant(context.Background(), sess.GrantID); err != nil {
		t.Fatalf("grant must be kept until the KitchenOwl token is revoked: %v", err)
	}

	// KitchenOwl is back: the next pass revokes the token and drops the grant
	h.ko.SetLogoutStatus(0)
	h.srv.Cleanup(context.Background())
	if h.ko.HasToken(sess.KitchenOwlToken) {
		t.Fatal("KitchenOwl token must be revoked on retry")
	}
	if _, err := h.srv.cfg.Store.GetGrant(context.Background(), sess.GrantID); err == nil {
		t.Fatal("grant must be deleted after a successful revocation")
	}
}

type failingGrantStore struct{ store.Store }

func (failingGrantStore) CreateGrant(context.Context, *store.Grant) error {
	return errors.New("disk full")
}

// If the authorization cannot be stored, the just-created long-lived token must be revoked.
func TestIssueCodeFailureRevokesLongLivedToken(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Store = failingGrantStore{c.Store} })
	clientID := h.register()
	csrf, _ := h.authorize(clientID, nil)
	resp := h.postForm("/oauth/authorize", h.loginForm(clientID, csrf))
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", resp.StatusCode)
	}
	if n := h.ko.TokenCount(h.alice); n != 0 {
		t.Fatalf("no KitchenOwl token may be left behind, found %d", n)
	}
}

// A refresh of an old, idle grant racing with the janitor must not lose the grant.
func TestRefreshOfOldGrantSurvivesJanitor(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.AccessTokenTTL = time.Hour; c.RefreshTokenTTL = 72 * time.Hour })
	clientID := h.register()
	_, tok := h.exchange(clientID, h.login(clientID))

	// the grant is old and the access token expired and was cleaned up
	h.clock.Advance(5 * time.Hour)
	h.srv.Cleanup(context.Background())

	// simulate the janitor running right after the old refresh token was
	// consumed: touch + consume happen inside refresh, so emulate the window
	rt := tok["refresh_token"].(string)
	cur, err := h.srv.cfg.Store.GetToken(context.Background(), store.HashToken(rt), store.RefreshToken, h.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	_ = h.srv.cfg.Store.TouchGrant(context.Background(), cur.GrantID, h.clock.Now())
	if _, err := h.srv.cfg.Store.ConsumeToken(context.Background(), store.HashToken(rt), store.RefreshToken, h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	h.srv.Cleanup(context.Background()) // grant has no tokens at this instant
	if _, err := h.srv.cfg.Store.GetGrant(context.Background(), cur.GrantID); err != nil {
		t.Fatalf("a grant used just now must not be treated as stale: %v", err)
	}
}

// The real refresh endpoint works for an old grant and keeps it alive.
func TestRefreshTouchesGrant(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.RefreshTokenTTL = 72 * time.Hour })
	clientID := h.register()
	_, tok := h.exchange(clientID, h.login(clientID))
	h.clock.Advance(5 * time.Hour)
	resp := h.postForm("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok["refresh_token"].(string)}, "client_id": {clientID}})
	if body := decode(t, resp); resp.StatusCode != 200 {
		t.Fatalf("refresh: %d %v", resp.StatusCode, body)
	}
	cur, _ := h.srv.cfg.Store.GetToken(context.Background(), store.HashToken(tok["refresh_token"].(string)), store.RefreshToken, h.clock.Now())
	if cur != nil {
		t.Fatal("old refresh token must be consumed")
	}
}

func fakeJWT(claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + enc([]byte(claims)) + ".c2ln"
}

func TestTokenModeRejectsShortLivedJWT(t *testing.T) {
	h := newHarness(t, nil)
	short := fakeJWT(`{"sub":"1","type":"access","exp":1999999999}`)
	h.ko.AddToken(short, h.alice)
	clientID := h.register()
	csrf, _ := h.authorize(clientID, nil)
	form := h.loginForm(clientID, csrf)
	form.Set("mode", "token")
	form.Set("token", short)
	resp := h.postForm("/oauth/authorize", form)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "short-lived session token") {
		t.Fatalf("expected a clear rejection, got %d", resp.StatusCode)
	}

	long := fakeJWT(`{"sub":"1","type":"access"}`) // KitchenOwl LLTs have no exp
	h.ko.AddToken(long, h.alice)
	form.Set("token", long)
	if resp := h.postForm("/oauth/authorize", form); resp.StatusCode != http.StatusFound {
		t.Fatalf("long-lived token must be accepted, got %d", resp.StatusCode)
	}
}

func TestClientNameTruncatedByRunes(t *testing.T) {
	h := newHarness(t, nil)
	name := "A" + strings.Repeat("Клиент", 30) // odd byte offset: a byte cut at 100 splits a rune
	resp, body := h.postJSON("/oauth/register", map[string]any{"client_name": name, "redirect_uris": []string{redirectURI}})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register: %d", resp.StatusCode)
	}
	// check the stored value: JSON encoding would hide invalid UTF-8 in the response
	c, err := h.srv.cfg.Store.GetClient(context.Background(), body["client_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	got := c.Name
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) > 101 {
		t.Fatalf("client_name must be valid UTF-8 and truncated by runes: %q", got)
	}
}
