// Package store defines the persistence interface for OAuth state (registered
// clients, grants, authorization codes and tokens). Implementations live in
// sub-packages (currently only sqlite); the OAuth code depends only on Store,
// so another backend (e.g. PostgreSQL for multi-replica setups) can be added
// without touching it. Every implementation must pass storetest.Run.
package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ErrNotFound is returned when a record does not exist (or has expired).
var ErrNotFound = errors.New("store: not found")

// Client is an OAuth client registered via dynamic client registration.
type Client struct {
	ID           string
	SecretHash   string // empty for public clients (PKCE only)
	Name         string
	RedirectURIs []string
	CreatedAt    time.Time
}

// Grant is a user's authorization of a client. It owns the (encrypted)
// KitchenOwl long-lived token used for API calls on the user's behalf.
type Grant struct {
	ID                 string
	ClientID           string
	KitchenOwlUserID   int
	KitchenOwlUsername string
	// EncryptedToken is the KitchenOwl long-lived token sealed with Sealer.
	EncryptedToken []byte
	// OwnsToken is true when the MCP server created the KitchenOwl token (login
	// flow) and must revoke it when the grant ends; false for user-pasted tokens.
	OwnsToken  bool
	CreatedAt  time.Time
	LastUsedAt time.Time
}

// AuthCode is a one-time OAuth authorization code.
type AuthCode struct {
	Hash          string
	GrantID       string
	ClientID      string
	RedirectURI   string
	CodeChallenge string
	Resource      string
	Scope         string
	ExpiresAt     time.Time
}

// TokenKind distinguishes access and refresh tokens.
type TokenKind string

// Token kinds.
const (
	AccessToken  TokenKind = "access"
	RefreshToken TokenKind = "refresh"
)

// Token is an opaque OAuth token, stored by hash.
type Token struct {
	Hash      string
	Kind      TokenKind
	GrantID   string
	ClientID  string
	Resource  string
	Scope     string
	ExpiresAt time.Time
}

// Store persists OAuth state. Implementations must be safe for concurrent use.
type Store interface {
	CreateClient(ctx context.Context, c *Client) error
	GetClient(ctx context.Context, id string) (*Client, error)

	CreateGrant(ctx context.Context, g *Grant) error
	GetGrant(ctx context.Context, id string) (*Grant, error)
	// TouchGrant updates LastUsedAt.
	TouchGrant(ctx context.Context, id string, at time.Time) error
	// DeleteGrant removes the grant together with its codes and tokens.
	DeleteGrant(ctx context.Context, id string) error

	CreateAuthCode(ctx context.Context, c *AuthCode) error
	// ConsumeAuthCode atomically deletes and returns an unexpired code.
	ConsumeAuthCode(ctx context.Context, hash string, now time.Time) (*AuthCode, error)

	CreateToken(ctx context.Context, t *Token) error
	// GetToken returns an unexpired token of the given kind.
	GetToken(ctx context.Context, hash string, kind TokenKind, now time.Time) (*Token, error)
	// ConsumeToken atomically deletes and returns an unexpired token (refresh rotation).
	ConsumeToken(ctx context.Context, hash string, kind TokenKind, now time.Time) (*Token, error)
	DeleteToken(ctx context.Context, hash string) error
	// DeleteGrantTokens removes all access and refresh tokens of a grant.
	DeleteGrantTokens(ctx context.Context, grantID string) error

	// DeleteExpired removes expired codes and tokens and returns the number of removed rows.
	DeleteExpired(ctx context.Context, now time.Time) (int64, error)
	// StaleGrants returns grants last used before usedBefore that have no
	// remaining tokens or codes (the user stopped using them, or they were
	// revoked while KitchenOwl was unreachable). The caller revokes the
	// upstream KitchenOwl token and then calls DeleteGrant. Using last_used_at
	// (not created_at) keeps a grant in the middle of a refresh-token rotation
	// from looking stale: the refresh handler touches the grant first.
	StaleGrants(ctx context.Context, usedBefore time.Time) ([]*Grant, error)

	Ping(ctx context.Context) error
	Close() error
}

// DSN is a parsed database URL.
type DSN struct {
	Scheme string // "sqlite"
	Path   string // file path or ":memory:"
}

// ParseURL parses a database URL such as "sqlite:///data/kitchenowl-mcp.db",
// "sqlite://relative.db" or "sqlite::memory:".
func ParseURL(raw string) (DSN, error) {
	if raw == "" {
		return DSN{}, errors.New("store: empty database URL")
	}
	if strings.HasPrefix(raw, "sqlite::memory:") || raw == "sqlite://:memory:" {
		return DSN{Scheme: "sqlite", Path: ":memory:"}, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return DSN{}, fmt.Errorf("store: invalid database URL: %w", err)
	}
	switch u.Scheme {
	case "sqlite", "sqlite3", "file":
		p := u.Host + u.Path
		if p == "" {
			p = u.Opaque
		}
		if p == "" {
			return DSN{}, errors.New("store: sqlite URL needs a path, e.g. sqlite:///data/kitchenowl-mcp.db")
		}
		return DSN{Scheme: "sqlite", Path: p}, nil
	case "postgres", "postgresql":
		return DSN{}, errors.New("store: PostgreSQL is not supported yet (see the roadmap in README); use sqlite")
	default:
		return DSN{}, fmt.Errorf("store: unsupported database scheme %q", u.Scheme)
	}
}
