package oauth

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/store"
)

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, errInvalidRequest("body must be application/x-www-form-urlencoded"))
		return
	}
	client, oerr := s.authenticateClient(r)
	if oerr != nil {
		writeOAuthError(w, oerr)
		return
	}
	var resp *tokenResponse
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		resp, oerr = s.exchangeCode(r, client)
	case "refresh_token":
		resp, oerr = s.refresh(r, client)
	default:
		oerr = &oauthError{Code: "unsupported_grant_type", Description: "use authorization_code or refresh_token", status: http.StatusBadRequest}
	}
	if oerr != nil {
		s.log.Info("token request rejected", "client", client.ID, "error", oerr.Code, "description", oerr.Description)
		writeOAuthError(w, oerr)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) exchangeCode(r *http.Request, client *store.Client) (*tokenResponse, *oauthError) {
	ctx := r.Context()
	f := r.PostForm
	code, verifier := f.Get("code"), f.Get("code_verifier")
	if code == "" || verifier == "" {
		return nil, errInvalidRequest("code and code_verifier are required")
	}
	ac, err := s.cfg.Store.ConsumeAuthCode(ctx, store.HashToken(code), s.cfg.Now())
	if err != nil {
		return nil, errInvalidGrant("authorization code is invalid, expired or already used")
	}
	// From here on the code is burnt; on any mismatch also drop the grant.
	fail := func(desc string) (*tokenResponse, *oauthError) {
		_ = s.cfg.Store.DeleteGrant(context.WithoutCancel(ctx), ac.GrantID)
		return nil, errInvalidGrant(desc)
	}
	if ac.ClientID != client.ID {
		return fail("code was issued to another client")
	}
	if redirect := f.Get("redirect_uri"); redirect != "" && redirect != ac.RedirectURI {
		return fail("redirect_uri does not match the authorization request")
	}
	if subtle.ConstantTimeCompare([]byte(pkceS256(verifier)), []byte(ac.CodeChallenge)) != 1 {
		return fail("PKCE verification failed")
	}
	if res := f.Get("resource"); res != "" && strings.TrimRight(res, "/") != strings.TrimRight(ac.Resource, "/") {
		return fail("resource does not match the authorization request")
	}
	return s.issueTokens(ctx, ac.GrantID, client.ID, ac.Resource)
}

func (s *Server) refresh(r *http.Request, client *store.Client) (*tokenResponse, *oauthError) {
	ctx := r.Context()
	rt := r.PostForm.Get("refresh_token")
	if rt == "" {
		return nil, errInvalidRequest("refresh_token is required")
	}
	hash := store.HashToken(rt)
	// Touch the grant before consuming the token: between consuming the old
	// refresh token and storing the new pair the grant has no tokens, and the
	// janitor must not mistake it for a stale grant (it checks last_used_at).
	if cur, err := s.cfg.Store.GetToken(ctx, hash, store.RefreshToken, s.cfg.Now()); err == nil {
		_ = s.cfg.Store.TouchGrant(ctx, cur.GrantID, s.cfg.Now())
	}
	old, err := s.cfg.Store.ConsumeToken(ctx, hash, store.RefreshToken, s.cfg.Now())
	if err != nil {
		return nil, errInvalidGrant("refresh token is invalid, expired or already used")
	}
	if old.ClientID != client.ID {
		_ = s.cfg.Store.DeleteGrant(context.WithoutCancel(ctx), old.GrantID)
		return nil, errInvalidGrant("refresh token was issued to another client")
	}
	if _, err := s.cfg.Store.GetGrant(ctx, old.GrantID); err != nil {
		return nil, errInvalidGrant("authorization was revoked")
	}
	return s.issueTokens(ctx, old.GrantID, client.ID, old.Resource)
}

func (s *Server) issueTokens(ctx context.Context, grantID, clientID, resource string) (*tokenResponse, *oauthError) {
	now := s.cfg.Now()
	access, refresh := store.RandomToken(32), store.RandomToken(32)
	for _, t := range []*store.Token{
		{Hash: store.HashToken(access), Kind: store.AccessToken, GrantID: grantID, ClientID: clientID, Resource: resource, Scope: Scope, ExpiresAt: now.Add(s.cfg.AccessTokenTTL)},
		{Hash: store.HashToken(refresh), Kind: store.RefreshToken, GrantID: grantID, ClientID: clientID, Resource: resource, Scope: Scope, ExpiresAt: now.Add(s.cfg.RefreshTokenTTL)},
	} {
		if err := s.cfg.Store.CreateToken(ctx, t); err != nil {
			s.log.Error("storing token failed", "err", err)
			return nil, &oauthError{Code: "server_error", status: http.StatusInternalServerError}
		}
	}
	return &tokenResponse{AccessToken: access, TokenType: "Bearer", ExpiresIn: int64(s.cfg.AccessTokenTTL / time.Second),
		RefreshToken: refresh, Scope: Scope}, nil
}

// handleRevoke implements RFC 7009. Revoking any token ends the whole
// authorization (grant), including the KitchenOwl token we created for it.
func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, errInvalidRequest("invalid form"))
		return
	}
	client, oerr := s.authenticateClient(r)
	if oerr != nil {
		writeOAuthError(w, oerr)
		return
	}
	ctx := r.Context()
	hash := store.HashToken(r.PostForm.Get("token"))
	now := s.cfg.Now()
	for _, kind := range []store.TokenKind{store.AccessToken, store.RefreshToken} {
		t, err := s.cfg.Store.GetToken(ctx, hash, kind, now)
		if err != nil || t.ClientID != client.ID {
			continue
		}
		// Kill access at once, independent of whether KitchenOwl is reachable.
		if err := s.cfg.Store.DeleteGrantTokens(ctx, t.GrantID); err != nil {
			s.log.Error("revoking tokens failed", "err", err)
			writeOAuthError(w, &oauthError{Code: "server_error", status: http.StatusServiceUnavailable})
			return
		}
		if g, err := s.cfg.Store.GetGrant(ctx, t.GrantID); err == nil {
			if err := s.endGrant(ctx, g); err != nil {
				// the token-less grant is picked up and retried by the janitor
				s.log.Warn("authorization revoked, but the KitchenOwl token could not be revoked yet; will retry", "err", err)
			}
		}
		break
	}
	w.WriteHeader(http.StatusOK) // always 200, even for unknown tokens
}

// VerifyAccessToken validates an opaque access token and returns the session.
func (s *Server) VerifyAccessToken(ctx context.Context, token string) (*Session, error) {
	now := s.cfg.Now()
	t, err := s.cfg.Store.GetToken(ctx, store.HashToken(token), store.AccessToken, now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrInvalidToken
		}
		return nil, err
	}
	if t.Resource != "" && !s.resourceMatches(t.Resource) {
		return nil, ErrInvalidToken
	}
	g, err := s.cfg.Store.GetGrant(ctx, t.GrantID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrInvalidToken
		}
		return nil, err
	}
	plain, err := s.sealer.Open(g.EncryptedToken)
	if err != nil {
		s.log.Error("cannot decrypt KitchenOwl token (was MCP_SECRET_KEY changed?)", "grant", g.ID)
		return nil, ErrInvalidToken
	}
	s.touch(ctx, g.ID, now)
	return &Session{GrantID: g.ID, ClientID: g.ClientID, UserID: g.KitchenOwlUserID, Username: g.KitchenOwlUsername,
		KitchenOwlToken: string(plain), ExpiresAt: t.ExpiresAt}, nil
}

// touch records grant usage at most every 10 minutes to avoid a write per request.
func (s *Server) touch(ctx context.Context, grantID string, now time.Time) {
	s.touchMu.Lock()
	last, ok := s.lastTouch[grantID]
	if ok && now.Sub(last) < 10*time.Minute {
		s.touchMu.Unlock()
		return
	}
	s.lastTouch[grantID] = now
	if len(s.lastTouch) > 10000 {
		s.lastTouch = map[string]time.Time{grantID: now}
	}
	s.touchMu.Unlock()
	if err := s.cfg.Store.TouchGrant(ctx, grantID, now); err != nil {
		s.log.Debug("touch grant failed", "err", err)
	}
}
