// Package oauth implements a small OAuth 2.1 authorization server for the MCP
// endpoint, as required by remote MCP clients such as claude.ai connectors.
//
// Users log in with their KitchenOwl credentials (or paste a KitchenOwl
// long-lived token). The server then creates a dedicated KitchenOwl long-lived
// token, stores it encrypted, and issues its own opaque access/refresh tokens
// to the MCP client. Supported: authorization code + PKCE (S256 only),
// refresh-token rotation, dynamic client registration (RFC 7591), client ID
// metadata documents, an optional pre-registered client, and revocation (RFC 7009).
package oauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/store"
)

// Scope is the single scope issued by this server.
const Scope = "kitchenowl"

// Config configures the authorization server.
type Config struct {
	Issuer               string // public base URL, e.g. https://mcp.example.com
	Resource             string // canonical MCP endpoint URL, e.g. https://mcp.example.com/mcp
	KitchenOwl           *kitchenowl.Client
	Store                store.Store
	SecretKey            []byte
	AllowedRedirectHosts []string
	AllowedUsers         []string
	StaticClientID       string
	StaticClientSecret   string
	AccessTokenTTL       time.Duration
	RefreshTokenTTL      time.Duration
	TrustProxy           bool
	Logger               *slog.Logger
	// HTTPClient is used to fetch client ID metadata documents.
	HTTPClient *http.Client
	Now        func() time.Time
}

// Server is the OAuth authorization server.
type Server struct {
	cfg         Config
	sealer      *store.Sealer
	csrfKey     []byte
	log         *slog.Logger
	loginLimit  *limiter
	registerLim *limiter

	touchMu   sync.Mutex
	lastTouch map[string]time.Time

	cimdMu sync.Mutex
	cimd   map[string]cimdEntry
}

// Session is the result of a successful access-token verification.
type Session struct {
	GrantID         string
	ClientID        string
	UserID          int
	Username        string
	KitchenOwlToken string
	ExpiresAt       time.Time
}

// ErrInvalidToken is returned by VerifyAccessToken for unknown/expired tokens.
var ErrInvalidToken = errors.New("oauth: invalid or expired access token")

const (
	authCodeTTL = 10 * time.Minute
	staleAfter  = time.Hour
)

// New creates the server and makes sure the static client (if any) exists.
func New(ctx context.Context, cfg Config) (*Server, error) {
	if cfg.Issuer == "" || cfg.Resource == "" || cfg.Store == nil || cfg.KitchenOwl == nil {
		return nil, errors.New("oauth: Issuer, Resource, Store and KitchenOwl are required")
	}
	sealer, err := store.NewSealer(cfg.SecretKey)
	if err != nil {
		return nil, err
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.AccessTokenTTL == 0 {
		cfg.AccessTokenTTL = time.Hour
	}
	if cfg.RefreshTokenTTL == 0 {
		cfg.RefreshTokenTTL = 30 * 24 * time.Hour
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	cfg.Issuer = strings.TrimRight(cfg.Issuer, "/")
	s := &Server{
		cfg:         cfg,
		sealer:      sealer,
		csrfKey:     store.DeriveKey(cfg.SecretKey, "csrf"),
		log:         cfg.Logger.With("component", "oauth"),
		loginLimit:  newLimiter(5, time.Minute/5, cfg.Now),   // 5 attempts burst, then 1 per 12s
		registerLim: newLimiter(10, time.Minute/10, cfg.Now), // 10 burst, then 1 per 6s
		lastTouch:   map[string]time.Time{},
		cimd:        map[string]cimdEntry{},
	}
	if cfg.StaticClientID != "" {
		if err := s.ensureStaticClient(ctx); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Server) ensureStaticClient(ctx context.Context) error {
	_, err := s.cfg.Store.GetClient(ctx, s.cfg.StaticClientID)
	if err == nil {
		return nil // secret is compared against the config, not the stored hash
	}
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return s.cfg.Store.CreateClient(ctx, &store.Client{
		ID: s.cfg.StaticClientID, Name: "Pre-registered client",
		SecretHash: store.HashToken(s.cfg.StaticClientSecret), CreatedAt: s.cfg.Now(),
	})
}

// Register mounts the OAuth endpoints on mux.
func (s *Server) Register(mux *http.ServeMux) {
	meta := cors(http.HandlerFunc(s.handleMetadata))
	mux.Handle("/.well-known/oauth-authorization-server", meta)
	mux.Handle("/.well-known/oauth-authorization-server/", meta)
	mux.Handle("/.well-known/openid-configuration", meta)
	mux.Handle("/oauth/register", cors(http.HandlerFunc(s.handleRegister)))
	mux.HandleFunc("/oauth/authorize", s.handleAuthorize)
	mux.Handle("/oauth/token", cors(http.HandlerFunc(s.handleToken)))
	mux.Handle("/oauth/revoke", cors(http.HandlerFunc(s.handleRevoke)))
}

func (s *Server) endpoint(path string) string { return s.cfg.Issuer + path }

// Metadata returns the RFC 8414 authorization server metadata.
func (s *Server) Metadata() map[string]any {
	authMethods := []string{"none", "client_secret_post", "client_secret_basic"}
	return map[string]any{
		"issuer":                                         s.cfg.Issuer,
		"authorization_endpoint":                         s.endpoint("/oauth/authorize"),
		"token_endpoint":                                 s.endpoint("/oauth/token"),
		"registration_endpoint":                          s.endpoint("/oauth/register"),
		"revocation_endpoint":                            s.endpoint("/oauth/revoke"),
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          authMethods,
		"revocation_endpoint_auth_methods_supported":     authMethods,
		"scopes_supported":                               []string{Scope},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
		"service_documentation":                          "https://github.com/wladbelsky/kitchen-owl-mcp#authentication",
	}
}

func (s *Server) handleMetadata(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	writeJSON(w, http.StatusOK, s.Metadata())
}

// RunJanitor periodically removes expired codes/tokens and stale grants
// (revoking their KitchenOwl tokens) until ctx is done.
func (s *Server) RunJanitor(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		s.Cleanup(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Cleanup runs one janitor pass.
func (s *Server) Cleanup(ctx context.Context) {
	now := s.cfg.Now()
	if n, err := s.cfg.Store.DeleteExpired(ctx, now); err != nil {
		s.log.Warn("cleanup expired tokens failed", "err", err)
	} else if n > 0 {
		s.log.Debug("removed expired codes/tokens", "count", n)
	}
	grants, err := s.cfg.Store.StaleGrants(ctx, now.Add(-staleAfter))
	if err != nil {
		s.log.Warn("listing stale grants failed", "err", err)
		return
	}
	for _, g := range grants {
		if err := s.endGrant(ctx, g); err != nil {
			s.log.Warn("ending stale authorization failed; will retry on the next cleanup", "err", err)
		}
	}
	s.loginLimit.prune()
	s.registerLim.prune()
}

// endGrant revokes the upstream token (when we own it) and deletes the grant.
// KitchenOwl long-lived tokens never expire, so if the revocation fails (e.g.
// KitchenOwl is down) the grant is kept: callers make sure it has no tokens
// left, and the janitor retries on its next pass. A 401 means the token is
// already gone upstream.
func (s *Server) endGrant(ctx context.Context, g *store.Grant) error {
	ctx = context.WithoutCancel(ctx) // finish the revocation even if the client went away
	if g.OwnsToken {
		if tok, err := s.sealer.Open(g.EncryptedToken); err == nil {
			if err := s.revokeKitchenOwlToken(ctx, string(tok)); err != nil {
				return fmt.Errorf("revoking KitchenOwl token of %s: %w", g.KitchenOwlUsername, err)
			}
		} else {
			s.log.Warn("cannot decrypt KitchenOwl token to revoke it (was MCP_SECRET_KEY changed?); remove it in KitchenOwl settings",
				"user", g.KitchenOwlUsername)
		}
	}
	if err := s.cfg.Store.DeleteGrant(ctx, g.ID); err != nil {
		return fmt.Errorf("deleting grant: %w", err)
	}
	s.log.Info("authorization ended", "user", g.KitchenOwlUsername, "client", g.ClientID)
	return nil
}

// revokeKitchenOwlToken deletes a long-lived token upstream; 401 counts as done.
func (s *Server) revokeKitchenOwlToken(ctx context.Context, token string) error {
	err := s.cfg.KitchenOwl.WithToken(token).Logout(ctx)
	if err != nil && !kitchenowl.IsStatus(err, http.StatusUnauthorized) {
		return err
	}
	return nil
}

func (s *Server) userAllowed(username string) bool {
	if len(s.cfg.AllowedUsers) == 0 {
		return true
	}
	for _, u := range s.cfg.AllowedUsers {
		if strings.EqualFold(u, username) {
			return true
		}
	}
	return false
}

func (s *Server) String() string { return fmt.Sprintf("oauth.Server(%s)", s.cfg.Issuer) }
