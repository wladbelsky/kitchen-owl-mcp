// Package server wires the MCP endpoint, authentication and the OAuth
// authorization server into one http.Handler.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/config"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/oauth"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/store"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/store/sqlite"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/tools"
)

// Instructions are sent to MCP clients on initialization.
const Instructions = `Tools for a self-hosted KitchenOwl instance (recipes, shopping lists, meal planner, expenses).
- Items (shopping-list entries and recipe ingredients) come from the household's item catalog: KitchenOwl's predefined products in the household language, with icons and categories. Use catalog names exactly (e.g. "Картофель", not "картошка"); translate colloquial names with search_items. When a tool answers with needs_choice, pick a fitting candidate, or create a new item with new_item=true and a matching icon (get_item_options lists icons). Some catalog items (also KitchenOwl defaults) have no icon or category; results list them in items_missing_icon_or_category: offer the user to set them (pass icon/category with the item, which only fills empty fields, or use update_item).
- Recipes: ingredients are {name, description} where name is the catalog item ("Мука"/"Flour") and description holds the quantity ("200 g"). Instructions go into the Markdown description; reference the recipe's own ingredients there as ingredient pills: @name with _ instead of spaces, case-insensitive (e.g. "Залейте @куриный_бульон"), or @name{amount} to show a different amount for that step ("@мука{100 г}"). The app then shows the ingredient with its amount and lists each step's ingredients in cooking mode; a name that is not one of the recipe's ingredients stays plain text.
- Search before creating to avoid duplicate recipes. update_recipe replaces ingredient/tag lists when given.
- Most tools accept household_id; it can be omitted when the user has one household.
- Ask for confirmation before delete_recipe or delete_expense.`

const tokenExtraKey = "kitchenowl_token"

// Server is the assembled application.
type Server struct {
	cfg     *config.Config
	log     *slog.Logger
	ko      *kitchenowl.Client
	store   store.Store
	oauth   *oauth.Server
	handler http.Handler
}

// NewMCPServer creates the MCP server with all tools registered.
func NewMCPServer(cfg *config.Config, version string, client tools.ClientFunc) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "kitchenowl-mcp", Title: "KitchenOwl", Version: version},
		&mcp.ServerOptions{Instructions: Instructions})
	tools.Register(s, tools.Options{Client: client, DefaultHousehold: cfg.DefaultHousehold})
	return s
}

// KitchenOwlClient creates the base (token-less) KitchenOwl client.
func KitchenOwlClient(cfg *config.Config, version string) *kitchenowl.Client {
	return kitchenowl.New(cfg.KitchenOwlURL, "", kitchenowl.WithUserAgent("kitchenowl-mcp/"+version))
}

// New builds the HTTP application.
func New(ctx context.Context, cfg *config.Config, log *slog.Logger, version string) (*Server, error) {
	s := &Server{cfg: cfg, log: log, ko: KitchenOwlClient(cfg, version)}

	if cfg.OAuthEnabled {
		dsn, err := store.ParseURL(cfg.DatabaseURL)
		if err != nil {
			return nil, err
		}
		st, err := sqlite.Open(ctx, dsn.Path)
		if err != nil {
			return nil, err
		}
		s.store = st
		s.oauth, err = oauth.New(ctx, oauth.Config{
			Issuer: cfg.PublicURL, Resource: cfg.ResourceURL(), KitchenOwl: s.ko, Store: st,
			SecretKey: []byte(cfg.SecretKey), AllowedRedirectHosts: cfg.AllowedRedirectHosts, AllowedUsers: cfg.AllowedUsers,
			StaticClientID: cfg.StaticClientID, StaticClientSecret: cfg.StaticClientSecret,
			AccessTokenTTL: cfg.AccessTokenTTL, RefreshTokenTTL: cfg.RefreshTokenTTL, TrustProxy: cfg.TrustProxy, Logger: log,
		})
		if err != nil {
			_ = st.Close()
			return nil, err
		}
	}

	mcpServer := NewMCPServer(cfg, version, s.clientFor)
	mcpHandler := http.Handler(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer },
		&mcp.StreamableHTTPOptions{
			Stateless:    true,
			JSONResponse: true,
			Logger:       log.With("component", "mcp"),
			// Auth is always enforced unless explicitly disabled, so DNS-rebinding
			// protection is only needed for the unauthenticated local mode. It would
			// otherwise reject requests proxied to 127.0.0.1 by a reverse proxy.
			DisableLocalhostProtection: !cfg.AuthDisabled,
		}))

	mux := http.NewServeMux()
	// The MCP endpoint is /mcp. The origin root is served as an alias because
	// users often paste just "https://mcp.example.com/" into Claude; each path
	// advertises protected resource metadata whose resource matches that URL.
	endpoint, rootEndpoint := mcpHandler, mcpHandler
	if !cfg.AuthDisabled {
		protect := func(metadataPath string) http.Handler {
			opts := &auth.RequireBearerTokenOptions{}
			if s.oauth != nil {
				opts.ResourceMetadataURL = cfg.PublicURL + metadataPath
			}
			return auth.RequireBearerToken(s.verify, opts)(mcpHandler)
		}
		endpoint = protect("/.well-known/oauth-protected-resource/mcp")
		rootEndpoint = protect("/.well-known/oauth-protected-resource")
	} else {
		log.Warn("authentication is DISABLED (MCP_AUTH_DISABLED=true): anyone who can reach this server can use your KitchenOwl account")
	}
	mux.Handle("/mcp", endpoint)
	mux.Handle("POST /{$}", rootEndpoint)
	mux.Handle("DELETE /{$}", rootEndpoint)

	if s.oauth != nil {
		prm := func(resource string) http.Handler {
			return auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
				Resource:               resource,
				AuthorizationServers:   []string{cfg.PublicURL},
				ScopesSupported:        []string{oauth.Scope},
				BearerMethodsSupported: []string{"header"},
				ResourceName:           "KitchenOwl",
				ResourceDocumentation:  "https://github.com/wladbelsky/kitchen-owl-mcp",
			})
		}
		mux.Handle("/.well-known/oauth-protected-resource/mcp", prm(cfg.ResourceURL()))
		mux.Handle("/.well-known/oauth-protected-resource", prm(cfg.PublicURL+"/"))
		s.oauth.Register(mux)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Accept"), "text/event-stream") { // MCP client opening a stream
			rootEndpoint.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintf(w, "kitchenowl-mcp %s\nMCP endpoint: %s/mcp\n", version, cfg.PublicURL)
	})
	s.handler = s.logRequests(mux)
	return s, nil
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler { return s.handler }

// OAuth returns the OAuth server (nil when disabled).
func (s *Server) OAuth() *oauth.Server { return s.oauth }

// Close releases resources.
func (s *Server) Close() error {
	if s.store != nil {
		return s.store.Close()
	}
	return nil
}

// verify is the bearer-token verifier for /mcp.
func (s *Server) verify(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
	if s.cfg.APIToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.APIToken)) == 1 {
		return &auth.TokenInfo{
			UserID:     "static",
			Scopes:     []string{oauth.Scope},
			Expiration: time.Now().Add(24 * time.Hour), // static tokens do not expire; the middleware requires a value
			Extra:      map[string]any{tokenExtraKey: s.cfg.KitchenOwlToken},
		}, nil
	}
	if s.oauth != nil {
		sess, err := s.oauth.VerifyAccessToken(ctx, token)
		if err != nil {
			if errors.Is(err, oauth.ErrInvalidToken) {
				return nil, auth.ErrInvalidToken
			}
			return nil, err
		}
		return &auth.TokenInfo{
			UserID:     fmt.Sprintf("kitchenowl:%d", sess.UserID),
			Scopes:     []string{oauth.Scope},
			Expiration: sess.ExpiresAt,
			Extra:      map[string]any{tokenExtraKey: sess.KitchenOwlToken, "username": sess.Username},
		}, nil
	}
	return nil, auth.ErrInvalidToken
}

// clientFor returns the KitchenOwl client for the caller of a tool.
func (s *Server) clientFor(_ context.Context, req *mcp.CallToolRequest) (*kitchenowl.Client, error) {
	if req != nil && req.Extra != nil && req.Extra.TokenInfo != nil {
		if tok, ok := req.Extra.TokenInfo.Extra[tokenExtraKey].(string); ok && tok != "" {
			return s.ko.WithToken(tok), nil
		}
	}
	if s.cfg.AuthDisabled && s.cfg.KitchenOwlToken != "" {
		return s.ko.WithToken(s.cfg.KitchenOwlToken), nil
	}
	return nil, errors.New("no KitchenOwl credentials for this request")
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	res := map[string]any{"status": "ok"}
	status := http.StatusOK
	if h, err := s.ko.Health(ctx); err != nil {
		res["kitchenowl"] = "unreachable: " + err.Error()
		res["status"], status = "degraded", http.StatusServiceUnavailable
	} else {
		res["kitchenowl"] = map[string]any{"version": h.Version}
	}
	if s.store != nil {
		if err := s.store.Ping(ctx); err != nil {
			res["database"] = "error: " + err.Error()
			res["status"], status = "degraded", http.StatusServiceUnavailable
		} else {
			res["database"] = "ok"
		}
	}
	writeJSON(w, status, res)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) { r.status = code; r.ResponseWriter.WriteHeader(code) }

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (s *Server) logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		h.ServeHTTP(rec, r)
		if r.URL.Path == "/healthz" {
			return
		}
		level := slog.LevelDebug
		if rec.status >= 400 {
			level = slog.LevelInfo
		}
		s.log.Log(r.Context(), level, "http request", "method", r.Method, "path", r.URL.Path, "status", rec.status,
			"duration", time.Since(start).Round(time.Millisecond), "ip", oauth.ClientIP(r, s.cfg.TrustProxy))
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// HealthURL returns the local health-check URL for a listen address like ":8080".
func HealthURL(listenAddr string) string {
	u := url.URL{Scheme: "http", Host: listenAddr, Path: "/healthz"}
	if len(listenAddr) > 0 && listenAddr[0] == ':' {
		u.Host = "127.0.0.1" + listenAddr
	}
	return u.String()
}
