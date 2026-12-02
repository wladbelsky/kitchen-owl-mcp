package oauth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/store"
)

const (
	maxRegistrationBytes = 64 << 10
	cimdCacheTTL         = 10 * time.Minute
)

type registrationRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	Scope                   string   `json:"scope"`
}

// handleRegister implements RFC 7591 dynamic client registration.
func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.registerLim.allow(ClientIP(r, s.cfg.TrustProxy)) {
		writeOAuthError(w, &oauthError{Code: "slow_down", Description: "too many registrations", status: http.StatusTooManyRequests})
		return
	}
	var req registrationRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxRegistrationBytes)).Decode(&req); err != nil {
		writeOAuthError(w, &oauthError{Code: "invalid_client_metadata", Description: "body must be a JSON object", status: http.StatusBadRequest})
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > 10 {
		writeOAuthError(w, &oauthError{Code: "invalid_redirect_uri", Description: "1 to 10 redirect_uris are required", status: http.StatusBadRequest})
		return
	}
	for _, u := range req.RedirectURIs {
		if err := s.checkRedirectHost(u); err != nil {
			// logged so operators can see which host a new client needs (clients often only say "connection failed")
			s.log.Warn("client registration rejected", "client_name", truncate(req.ClientName, 100), "redirect_uri", truncate(u, 300), "err", err)
			writeOAuthError(w, &oauthError{Code: "invalid_redirect_uri", Description: err.Error(), status: http.StatusBadRequest})
			return
		}
	}
	for _, gt := range req.GrantTypes {
		if gt != "authorization_code" && gt != "refresh_token" {
			writeOAuthError(w, &oauthError{Code: "invalid_client_metadata", Description: "unsupported grant_type " + gt, status: http.StatusBadRequest})
			return
		}
	}
	method := req.TokenEndpointAuthMethod
	if method == "" {
		method = "client_secret_basic" // RFC 7591 default
		if len(req.RedirectURIs) > 0 {
			method = "none" // MCP clients are typically public; PKCE is mandatory anyway
		}
	}
	name := truncate(strings.TrimSpace(req.ClientName), 100) // by runes: names may be non-ASCII
	if name == "" {
		name = "Unnamed MCP client"
	}
	c := &store.Client{ID: "mcp-" + store.RandomToken(16), Name: name, RedirectURIs: req.RedirectURIs, CreatedAt: s.cfg.Now()}
	resp := map[string]any{
		"client_id":                  c.ID,
		"client_id_issued_at":        c.CreatedAt.Unix(),
		"client_name":                c.Name,
		"redirect_uris":              c.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": method,
		"scope":                      Scope,
	}
	switch method {
	case "none":
	case "client_secret_post", "client_secret_basic":
		secret := store.RandomToken(32)
		c.SecretHash = store.HashToken(secret)
		resp["client_secret"] = secret
		resp["client_secret_expires_at"] = 0
	default:
		writeOAuthError(w, &oauthError{Code: "invalid_client_metadata", Description: "unsupported token_endpoint_auth_method " + method, status: http.StatusBadRequest})
		return
	}
	if err := s.cfg.Store.CreateClient(r.Context(), c); err != nil {
		s.log.Error("storing client failed", "err", err)
		writeOAuthError(w, &oauthError{Code: "server_error", status: http.StatusInternalServerError})
		return
	}
	s.log.Info("client registered", "client_id", c.ID, "name", c.Name, "redirect_uris", c.RedirectURIs)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, resp)
}

func isLoopbackHost(h string) bool { return h == "localhost" || h == "127.0.0.1" || h == "::1" }

// checkRedirectHost validates a redirect URI against the host allow-list:
// https on an allowed host, or http on an allowed loopback host (any port).
func (s *Server) checkRedirectHost(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("invalid redirect_uri %q", raw)
	}
	host := strings.ToLower(u.Hostname())
	allowed := false
	for _, h := range s.cfg.AllowedRedirectHosts {
		h = strings.ToLower(strings.Trim(h, "[]"))
		if h == host {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("redirect_uri host %q is not allowed (OAUTH_ALLOWED_REDIRECT_HOSTS)", host)
	}
	switch {
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && isLoopbackHost(host):
		return nil
	}
	return fmt.Errorf("redirect_uri %q must use https (http only for loopback)", raw)
}

// redirectAllowed checks a redirect URI for a client. Registered URIs must match
// exactly, except that loopback URIs may use any port (RFC 8252 §7.3).
func (s *Server) redirectAllowed(c *store.Client, raw string) bool {
	if s.checkRedirectHost(raw) != nil {
		return false
	}
	if len(c.RedirectURIs) == 0 { // pre-registered client: allow-list only
		return true
	}
	u, _ := url.Parse(raw)
	for _, reg := range c.RedirectURIs {
		if reg == raw {
			return true
		}
		ru, err := url.Parse(reg)
		if err == nil && isLoopbackHost(ru.Hostname()) && isLoopbackHost(u.Hostname()) &&
			ru.Scheme == u.Scheme && ru.Hostname() == u.Hostname() && ru.Path == u.Path && ru.RawQuery == u.RawQuery {
			return true
		}
	}
	return false
}

// lookupClient finds a registered client or resolves a client ID metadata document.
func (s *Server) lookupClient(ctx context.Context, clientID string) (*store.Client, error) {
	if clientID == "" {
		return nil, errors.New("client_id is required")
	}
	if strings.HasPrefix(clientID, "https://") {
		return s.metadataDocumentClient(ctx, clientID)
	}
	c, err := s.cfg.Store.GetClient(ctx, clientID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errors.New("unknown client_id; the client must register first")
	}
	return c, err
}

type cimdEntry struct {
	client  *store.Client
	fetched time.Time
}

// metadataDocumentClient fetches a Client ID Metadata Document (client_id is an
// https URL serving the client's metadata). Only allow-listed hosts are fetched.
func (s *Server) metadataDocumentClient(ctx context.Context, clientID string) (*store.Client, error) {
	u, err := url.Parse(clientID)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path == "" || u.Path == "/" || u.Fragment != "" {
		return nil, errors.New("invalid client_id URL")
	}
	if err := s.checkRedirectHost(clientID); err != nil || isLoopbackHost(u.Hostname()) {
		return nil, fmt.Errorf("client metadata host %q is not allowed", u.Hostname())
	}
	s.cimdMu.Lock()
	e, ok := s.cimd[clientID]
	s.cimdMu.Unlock()
	if ok && s.cfg.Now().Sub(e.fetched) < cimdCacheTTL {
		return e.client, nil
	}

	// clientID is restricted to https on allow-listed, non-loopback hosts (checked above)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil) //nolint:gosec // see above
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.cfg.HTTPClient.Do(req) //nolint:gosec // see above
	if err != nil {
		return nil, fmt.Errorf("fetching client metadata: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching client metadata: HTTP %d", resp.StatusCode)
	}
	var doc struct {
		ClientID     string   `json:"client_id"`
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxRegistrationBytes)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("invalid client metadata document: %w", err)
	}
	if doc.ClientID != clientID {
		return nil, errors.New("client metadata document client_id does not match its URL")
	}
	// Hosted clients (e.g. ChatGPT) may declare private_key_jwt. We don't verify
	// client assertions and treat every metadata-document client as public: the
	// redirect URIs come from the client's own https document on an allow-listed
	// host and PKCE is mandatory, which is what protects the code. Shared-secret
	// methods are forbidden in metadata documents, so those are rejected.
	switch doc.AuthMethod {
	case "", "none", "private_key_jwt":
	default:
		return nil, fmt.Errorf("client metadata token_endpoint_auth_method %q is not supported", doc.AuthMethod)
	}
	if len(doc.RedirectURIs) == 0 {
		return nil, errors.New("client metadata document has no redirect_uris")
	}
	name := strings.TrimSpace(doc.ClientName)
	if name == "" {
		name = u.Hostname()
	}
	c := &store.Client{ID: clientID, Name: name, RedirectURIs: doc.RedirectURIs, CreatedAt: s.cfg.Now()}
	// grants reference clients, so make sure a row exists
	if _, err := s.cfg.Store.GetClient(ctx, clientID); errors.Is(err, store.ErrNotFound) {
		if err := s.cfg.Store.CreateClient(ctx, c); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	s.cimdMu.Lock()
	s.cimd[clientID] = cimdEntry{client: c, fetched: s.cfg.Now()}
	s.cimdMu.Unlock()
	return c, nil
}

// authenticateClient authenticates the client at the token/revocation endpoints.
func (s *Server) authenticateClient(r *http.Request) (*store.Client, *oauthError) {
	id, secret, basic := r.BasicAuth()
	if basic {
		var err error
		if id, err = url.QueryUnescape(id); err != nil {
			return nil, errInvalidClient("malformed basic auth")
		}
		if secret, err = url.QueryUnescape(secret); err != nil {
			return nil, errInvalidClient("malformed basic auth")
		}
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	c, err := s.lookupClient(r.Context(), id)
	if err != nil {
		return nil, errInvalidClient(err.Error())
	}
	if c.SecretHash == "" {
		return c, nil // public client, PKCE protects the code
	}
	var ok bool
	if s.cfg.StaticClientID != "" && c.ID == s.cfg.StaticClientID {
		ok = subtle.ConstantTimeCompare([]byte(secret), []byte(s.cfg.StaticClientSecret)) == 1
	} else {
		ok = subtle.ConstantTimeCompare([]byte(store.HashToken(secret)), []byte(c.SecretHash)) == 1
	}
	if !ok || secret == "" {
		return nil, errInvalidClient("client authentication failed")
	}
	return c, nil
}
