package oauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/store"
)

//go:embed templates/*.html
var templatesFS embed.FS

var templates = template.Must(template.ParseFS(templatesFS, "templates/*.html"))

const csrfCookie = "kitchenowl_mcp_csrf"

// authRequest holds validated authorization request parameters.
type authRequest struct {
	ClientID      string
	ClientName    string
	RedirectURI   string
	State         string
	CodeChallenge string
	Scope         string
	Resource      string
}

type loginPage struct {
	Req          authRequest
	RedirectHost string
	CSRF         string
	Error        string
	Username     string
	TokenMode    bool
	KitchenOwl   string
}

type errorPage struct{ Message string }

// securityHeaders sets a strict CSP. redirectOrigin is added to form-action:
// browsers (Chrome) also apply form-action to the redirect that follows a form
// POST, so without it the final redirect back to the client (e.g.
// https://claude.ai/api/mcp/auth_callback) is silently blocked.
func securityHeaders(w http.ResponseWriter, redirectOrigin string) {
	formAction := "'self'"
	if redirectOrigin != "" {
		formAction += " " + redirectOrigin
	}
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action "+formAction+"; frame-ancestors 'none'; base-uri 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
}

func (s *Server) renderError(w http.ResponseWriter, status int, msg string) {
	securityHeaders(w, "")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = templates.ExecuteTemplate(w, "error.html", errorPage{Message: msg})
}

// parseAuthRequest validates the request parameters. Errors are split into
// those that must be shown to the user (client/redirect problems) and those
// that can be returned to the client via redirect.
func (s *Server) parseAuthRequest(ctx context.Context, q url.Values) (*authRequest, *oauthError, error) {
	c, err := s.lookupClient(ctx, q.Get("client_id"))
	if err != nil {
		return nil, nil, err
	}
	redirect := q.Get("redirect_uri")
	if redirect == "" && len(c.RedirectURIs) == 1 {
		redirect = c.RedirectURIs[0]
	}
	if redirect == "" || !s.redirectAllowed(c, redirect) {
		return nil, nil, fmt.Errorf("redirect_uri %q is not registered for this client", redirect)
	}
	req := &authRequest{ClientID: c.ID, ClientName: c.Name, RedirectURI: redirect, State: q.Get("state"),
		CodeChallenge: q.Get("code_challenge"), Scope: Scope, Resource: q.Get("resource")}
	if q.Get("response_type") != "code" {
		return req, &oauthError{Code: "unsupported_response_type", Description: "only response_type=code is supported"}, nil
	}
	if req.CodeChallenge == "" || q.Get("code_challenge_method") != "S256" {
		return req, errInvalidRequest("PKCE with code_challenge_method=S256 is required"), nil
	}
	if len(req.CodeChallenge) < 43 || len(req.CodeChallenge) > 128 {
		return req, errInvalidRequest("invalid code_challenge"), nil
	}
	if req.Resource != "" && !s.resourceMatches(req.Resource) {
		return req, &oauthError{Code: "invalid_target", Description: "unknown resource; expected " + s.cfg.Resource}, nil
	}
	if req.Resource == "" {
		req.Resource = s.cfg.Resource
	}
	return req, nil, nil
}

func (s *Server) resourceMatches(r string) bool {
	r = strings.TrimRight(r, "/")
	return r == s.cfg.Resource || r == s.cfg.Issuer
}

func redirectWith(w http.ResponseWriter, r *http.Request, redirectURI string, params url.Values) {
	u, _ := url.Parse(redirectURI)
	q := u.Query()
	for k, vs := range params {
		for _, v := range vs {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	w.Header().Set("Cache-Control", "no-store")
	// redirectURI was validated against the client registration / allow-list
	http.Redirect(w, r, u.String(), http.StatusFound) //nolint:gosec // see above
}

func (s *Server) redirectError(w http.ResponseWriter, r *http.Request, req *authRequest, e *oauthError) {
	p := url.Values{"error": {e.Code}, "iss": {s.cfg.Issuer}}
	if e.Description != "" {
		p.Set("error_description", e.Description)
	}
	if req.State != "" {
		p.Set("state", req.State)
	}
	redirectWith(w, r, req.RedirectURI, p)
}

func (s *Server) csrfValue(nonce string) string {
	m := hmac.New(sha256.New, s.csrfKey)
	m.Write([]byte(nonce))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (s *Server) secureCookies() bool { return strings.HasPrefix(s.cfg.Issuer, "https://") }

func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.authorizeGet(w, r)
	case http.MethodPost:
		s.authorizePost(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) authorizeGet(w http.ResponseWriter, r *http.Request) {
	req, oerr, err := s.parseAuthRequest(r.Context(), r.URL.Query())
	if err != nil {
		s.renderError(w, http.StatusBadRequest, err.Error())
		return
	}
	if oerr != nil {
		s.redirectError(w, r, req, oerr)
		return
	}
	nonce := store.RandomToken(24)
	// Secure is only omitted for http://localhost development issuers.
	http.SetCookie(w, &http.Cookie{Name: csrfCookie, Value: nonce, Path: "/oauth/authorize", HttpOnly: true, //nolint:gosec // see above
		Secure: s.secureCookies(), SameSite: http.SameSiteStrictMode, MaxAge: int(authCodeTTL.Seconds())})
	s.renderLogin(w, http.StatusOK, loginPage{Req: *req, CSRF: s.csrfValue(nonce)})
}

func (s *Server) renderLogin(w http.ResponseWriter, status int, p loginPage) {
	redirectOrigin := ""
	if u, err := url.Parse(p.Req.RedirectURI); err == nil {
		p.RedirectHost = u.Host
		redirectOrigin = u.Scheme + "://" + u.Host // validated against the allow-list
	}
	// show the KitchenOwl host only if it is a public-looking name, not an
	// internal Docker service name like "kitchenowl:8080"
	if u, err := url.Parse(s.cfg.KitchenOwl.BaseURL()); err == nil && strings.Contains(u.Hostname(), ".") {
		p.KitchenOwl = u.Host
	}
	securityHeaders(w, redirectOrigin)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := templates.ExecuteTemplate(w, "login.html", p); err != nil {
		s.log.Error("render login", "err", err)
	}
}

func (s *Server) authorizePost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		s.renderError(w, http.StatusBadRequest, "invalid form")
		return
	}
	cookie, err := r.Cookie(csrfCookie)
	if err != nil || !hmac.Equal([]byte(s.csrfValue(cookie.Value)), []byte(r.PostForm.Get("csrf"))) {
		s.renderError(w, http.StatusForbidden, "Your session expired or the request was forged. Go back to Claude and start the connection again.")
		return
	}
	// re-validate everything from the (hidden) form fields
	q := url.Values{}
	for _, k := range []string{"client_id", "redirect_uri", "state", "code_challenge", "resource"} {
		q.Set(k, r.PostForm.Get(k))
	}
	q.Set("response_type", "code")
	q.Set("code_challenge_method", "S256")
	req, oerr, err := s.parseAuthRequest(r.Context(), q)
	if err != nil {
		s.renderError(w, http.StatusBadRequest, err.Error())
		return
	}
	if oerr != nil {
		s.redirectError(w, r, req, oerr)
		return
	}
	if r.PostForm.Get("action") == "deny" {
		s.redirectError(w, r, req, &oauthError{Code: "access_denied", Description: "the user denied access"})
		return
	}

	page := loginPage{Req: *req, CSRF: r.PostForm.Get("csrf"), Username: strings.TrimSpace(r.PostForm.Get("username")),
		TokenMode: r.PostForm.Get("mode") == "token"}
	if !s.loginLimit.allow(ClientIP(r, s.cfg.TrustProxy)) {
		page.Error = "Too many attempts. Wait a minute and try again."
		s.renderLogin(w, http.StatusTooManyRequests, page)
		return
	}

	user, token, owns, err := s.kitchenOwlLogin(r.Context(), r.PostForm, req.ClientName)
	if err != nil {
		s.log.Info("authorization login failed", "ip", ClientIP(r, s.cfg.TrustProxy), "username", page.Username, "err", err)
		page.Error = userMessage(err)
		s.renderLogin(w, http.StatusOK, page)
		return
	}
	code, err := s.issueCode(r.Context(), req, user, token, owns)
	if err != nil {
		s.log.Error("issuing authorization code failed", "err", err)
		if owns { // the long-lived token never expires: do not leave it behind
			if rerr := s.revokeKitchenOwlToken(context.WithoutCancel(r.Context()), token); rerr != nil {
				s.log.Warn("revoking the just-created KitchenOwl token failed; remove it in KitchenOwl settings", "user", user.Username, "err", rerr)
			}
		}
		s.renderError(w, http.StatusInternalServerError, "Internal error while completing the authorization.")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: csrfCookie, Value: "", Path: "/oauth/authorize", MaxAge: -1, HttpOnly: true, //nolint:gosec // deletes the cookie
		Secure: s.secureCookies(), SameSite: http.SameSiteStrictMode})
	s.log.Info("authorization granted", "user", user.Username, "client", req.ClientID, "client_name", req.ClientName)
	p := url.Values{"code": {code}, "iss": {s.cfg.Issuer}}
	if req.State != "" {
		p.Set("state", req.State)
	}
	redirectWith(w, r, req.RedirectURI, p)
}

type userError struct{ msg string }

func (e *userError) Error() string { return e.msg }

func userMessage(err error) string {
	var ue *userError
	if errors.As(err, &ue) {
		return ue.msg
	}
	return "Could not reach KitchenOwl. Try again later."
}

// kitchenOwlLogin authenticates the user against KitchenOwl and returns a
// long-lived token for the MCP server. owns reports whether we created it.
func (s *Server) kitchenOwlLogin(ctx context.Context, form url.Values, clientName string) (*kitchenowl.User, string, bool, error) {
	ko := s.cfg.KitchenOwl
	if form.Get("mode") == "token" {
		token := strings.TrimSpace(form.Get("token"))
		if token == "" {
			return nil, "", false, &userError{"Paste a KitchenOwl long-lived token."}
		}
		if jwtExpires(token) {
			return nil, "", false, &userError{"This is a short-lived session token (it expires in minutes). Create a long-lived token in your KitchenOwl profile settings and paste that instead."}
		}
		u, err := ko.WithToken(token).CurrentUser(ctx)
		if err != nil {
			if kitchenowl.IsStatus(err, http.StatusUnauthorized) || kitchenowl.IsStatus(err, http.StatusUnprocessableEntity) {
				return nil, "", false, &userError{"KitchenOwl rejected this token."}
			}
			return nil, "", false, err
		}
		if !s.userAllowed(u.Username) {
			return nil, "", false, &userError{"This KitchenOwl user is not allowed to use this MCP server."}
		}
		return u, token, false, nil
	}

	username, password := strings.TrimSpace(form.Get("username")), form.Get("password")
	if username == "" || password == "" {
		return nil, "", false, &userError{"Enter your KitchenOwl username and password."}
	}
	sess, err := ko.Login(ctx, username, password, "kitchenowl-mcp login")
	if err != nil {
		switch {
		case kitchenowl.IsStatus(err, http.StatusUnauthorized), kitchenowl.IsStatus(err, http.StatusBadRequest):
			return nil, "", false, &userError{"Wrong username or password."}
		case kitchenowl.IsStatus(err, http.StatusNotFound), kitchenowl.IsStatus(err, http.StatusMethodNotAllowed):
			return nil, "", false, &userError{"Password login is disabled on this KitchenOwl server. Use a long-lived token instead."}
		}
		return nil, "", false, err
	}
	sc := ko.WithToken(sess.AccessToken)
	defer func() { // the short session is not needed any more
		if err := sc.Logout(context.WithoutCancel(ctx)); err != nil {
			s.log.Debug("logout of temporary KitchenOwl session failed", "err", err)
		}
	}()
	user := sess.User
	if user == nil || user.Username == "" {
		if user, err = sc.CurrentUser(ctx); err != nil {
			return nil, "", false, err
		}
	}
	if !s.userAllowed(user.Username) {
		return nil, "", false, &userError{"This KitchenOwl user is not allowed to use this MCP server."}
	}
	device := fmt.Sprintf("MCP: %s (%s)", truncate(clientName, 40), s.cfg.Now().Format("2006-01-02"))
	llt, err := sc.CreateLongLivedToken(ctx, device)
	if err != nil {
		return nil, "", false, err
	}
	return user, llt, true, nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func (s *Server) issueCode(ctx context.Context, req *authRequest, user *kitchenowl.User, token string, owns bool) (string, error) {
	sealed, err := s.sealer.Seal([]byte(token))
	if err != nil {
		return "", err
	}
	now := s.cfg.Now()
	g := &store.Grant{ID: store.RandomToken(16), ClientID: req.ClientID, KitchenOwlUserID: user.ID,
		KitchenOwlUsername: user.Username, EncryptedToken: sealed, OwnsToken: owns, CreatedAt: now, LastUsedAt: now}
	if err := s.cfg.Store.CreateGrant(ctx, g); err != nil {
		return "", err
	}
	code := store.RandomToken(32)
	err = s.cfg.Store.CreateAuthCode(ctx, &store.AuthCode{Hash: store.HashToken(code), GrantID: g.ID, ClientID: req.ClientID,
		RedirectURI: req.RedirectURI, CodeChallenge: req.CodeChallenge, Resource: req.Resource, Scope: req.Scope,
		ExpiresAt: now.Add(authCodeTTL)})
	if err != nil {
		return "", err
	}
	return code, nil
}

// jwtExpires reports whether token is a JWT with an "exp" claim. KitchenOwl
// long-lived tokens are created without expiry; session access tokens expire
// after 15 minutes and would break the connection shortly after authorizing.
// The signature is not checked here: KitchenOwl validates the token itself.
func jwtExpires(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return false
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return false
	}
	exp, ok := claims["exp"]
	return ok && exp != nil
}

// pkceS256 computes the S256 code challenge for a verifier.
func pkceS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
