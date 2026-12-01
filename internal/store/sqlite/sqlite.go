// Package sqlite implements store.Store on SQLite using the pure-Go
// modernc.org/sqlite driver (no CGO, so the binary stays fully static).
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/wladbelsky/kitchen-owl-mcp/internal/store"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store is a SQLite-backed store.Store.
type Store struct{ db *sql.DB }

var _ store.Store = (*Store)(nil)

// Open opens (creating if necessary) the database at path and applies migrations.
// Use ":memory:" for an ephemeral database.
func Open(ctx context.Context, path string) (*Store, error) {
	if path != ":memory:" {
		if dir := filepath.Dir(path); dir != "" {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, fmt.Errorf("sqlite: create data dir: %w", err)
			}
		}
	}
	q := url.Values{}
	for _, p := range []string{"busy_timeout(5000)", "foreign_keys(1)", "journal_mode(WAL)", "synchronous(NORMAL)"} {
		q.Add("_pragma", p)
	}
	dsn := "file:" + path + "?" + q.Encode()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open: %w", err)
	}
	// SQLite allows one writer; a single connection keeps things simple and
	// avoids SQLITE_BUSY. Load is tiny (a few queries per MCP request).
	db.SetMaxOpenConns(1)
	db.SetConnMaxIdleTime(0)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("sqlite: create schema_migrations: %w", err)
	}
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		name := e.Name()
		version, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil {
			return fmt.Errorf("sqlite: bad migration name %q", name)
		}
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		body, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("sqlite: migration %s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, time.Now().UnixMilli()); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func ms(t time.Time) int64     { return t.UnixMilli() }
func fromMS(v int64) time.Time { return time.UnixMilli(v).UTC() }

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}

// CreateClient implements store.Store.
func (s *Store) CreateClient(ctx context.Context, c *store.Client) error {
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO oauth_clients (id, secret_hash, name, redirect_uris, created_at) VALUES (?, ?, ?, ?, ?)`,
		c.ID, c.SecretHash, c.Name, string(uris), ms(c.CreatedAt))
	return err
}

// GetClient implements store.Store.
func (s *Store) GetClient(ctx context.Context, id string) (*store.Client, error) {
	var c store.Client
	var uris string
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT id, secret_hash, name, redirect_uris, created_at FROM oauth_clients WHERE id = ?`, id).
		Scan(&c.ID, &c.SecretHash, &c.Name, &uris, &created)
	if err != nil {
		return nil, notFound(err)
	}
	if err := json.Unmarshal([]byte(uris), &c.RedirectURIs); err != nil {
		return nil, fmt.Errorf("sqlite: corrupt redirect_uris: %w", err)
	}
	c.CreatedAt = fromMS(created)
	return &c, nil
}

// CreateGrant implements store.Store.
func (s *Store) CreateGrant(ctx context.Context, g *store.Grant) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO oauth_grants (id, client_id, kitchenowl_user_id, kitchenowl_username, encrypted_token, owns_token, created_at, last_used_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		g.ID, g.ClientID, g.KitchenOwlUserID, g.KitchenOwlUsername, g.EncryptedToken, g.OwnsToken, ms(g.CreatedAt), ms(g.LastUsedAt))
	return err
}

// GetGrant implements store.Store.
func (s *Store) GetGrant(ctx context.Context, id string) (*store.Grant, error) {
	var g store.Grant
	var created, used int64
	err := s.db.QueryRowContext(ctx, `SELECT id, client_id, kitchenowl_user_id, kitchenowl_username, encrypted_token, owns_token, created_at, last_used_at FROM oauth_grants WHERE id = ?`, id).
		Scan(&g.ID, &g.ClientID, &g.KitchenOwlUserID, &g.KitchenOwlUsername, &g.EncryptedToken, &g.OwnsToken, &created, &used)
	if err != nil {
		return nil, notFound(err)
	}
	g.CreatedAt, g.LastUsedAt = fromMS(created), fromMS(used)
	return &g, nil
}

// TouchGrant implements store.Store.
func (s *Store) TouchGrant(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE oauth_grants SET last_used_at = ? WHERE id = ?`, ms(at), id)
	return err
}

// DeleteGrant implements store.Store.
func (s *Store) DeleteGrant(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM oauth_grants WHERE id = ?`, id)
	return err
}

// CreateAuthCode implements store.Store.
func (s *Store) CreateAuthCode(ctx context.Context, c *store.AuthCode) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO oauth_codes (hash, grant_id, client_id, redirect_uri, code_challenge, resource, scope, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		c.Hash, c.GrantID, c.ClientID, c.RedirectURI, c.CodeChallenge, c.Resource, c.Scope, ms(c.ExpiresAt))
	return err
}

// ConsumeAuthCode implements store.Store.
func (s *Store) ConsumeAuthCode(ctx context.Context, hash string, now time.Time) (*store.AuthCode, error) {
	var c store.AuthCode
	var exp int64
	err := s.db.QueryRowContext(ctx, `DELETE FROM oauth_codes WHERE hash = ? RETURNING hash, grant_id, client_id, redirect_uri, code_challenge, resource, scope, expires_at`, hash).
		Scan(&c.Hash, &c.GrantID, &c.ClientID, &c.RedirectURI, &c.CodeChallenge, &c.Resource, &c.Scope, &exp)
	if err != nil {
		return nil, notFound(err)
	}
	c.ExpiresAt = fromMS(exp)
	if !now.Before(c.ExpiresAt) {
		return nil, store.ErrNotFound
	}
	return &c, nil
}

// CreateToken implements store.Store.
func (s *Store) CreateToken(ctx context.Context, t *store.Token) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO oauth_tokens (hash, kind, grant_id, client_id, resource, scope, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		t.Hash, string(t.Kind), t.GrantID, t.ClientID, t.Resource, t.Scope, ms(t.ExpiresAt))
	return err
}

const tokenCols = `hash, kind, grant_id, client_id, resource, scope, expires_at` //nolint:gosec // column list, not a credential

func scanToken(row *sql.Row) (*store.Token, error) {
	var t store.Token
	var kind string
	var exp int64
	if err := row.Scan(&t.Hash, &kind, &t.GrantID, &t.ClientID, &t.Resource, &t.Scope, &exp); err != nil {
		return nil, notFound(err)
	}
	t.Kind, t.ExpiresAt = store.TokenKind(kind), fromMS(exp)
	return &t, nil
}

// GetToken implements store.Store.
func (s *Store) GetToken(ctx context.Context, hash string, kind store.TokenKind, now time.Time) (*store.Token, error) {
	return scanToken(s.db.QueryRowContext(ctx, `SELECT `+tokenCols+` FROM oauth_tokens WHERE hash = ? AND kind = ? AND expires_at > ?`, hash, string(kind), ms(now)))
}

// ConsumeToken implements store.Store.
func (s *Store) ConsumeToken(ctx context.Context, hash string, kind store.TokenKind, now time.Time) (*store.Token, error) {
	t, err := scanToken(s.db.QueryRowContext(ctx, `DELETE FROM oauth_tokens WHERE hash = ? AND kind = ? RETURNING `+tokenCols, hash, string(kind)))
	if err != nil {
		return nil, err
	}
	if !now.Before(t.ExpiresAt) {
		return nil, store.ErrNotFound
	}
	return t, nil
}

// DeleteToken implements store.Store.
func (s *Store) DeleteToken(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE hash = ?`, hash)
	return err
}

// DeleteExpired implements store.Store.
func (s *Store) DeleteExpired(ctx context.Context, now time.Time) (int64, error) {
	var total int64
	for _, q := range []string{
		`DELETE FROM oauth_codes WHERE expires_at <= ?`,
		`DELETE FROM oauth_tokens WHERE expires_at <= ?`,
	} {
		res, err := s.db.ExecContext(ctx, q, ms(now))
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
	}
	return total, nil
}

// DeleteGrantTokens implements store.Store.
func (s *Store) DeleteGrantTokens(ctx context.Context, grantID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE grant_id = ?`, grantID)
	return err
}

// StaleGrants implements store.Store.
func (s *Store) StaleGrants(ctx context.Context, usedBefore time.Time) ([]*store.Grant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM oauth_grants g WHERE g.last_used_at < ?
		AND NOT EXISTS (SELECT 1 FROM oauth_tokens t WHERE t.grant_id = g.id)
		AND NOT EXISTS (SELECT 1 FROM oauth_codes c WHERE c.grant_id = g.id)`, ms(usedBefore))
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]*store.Grant, 0, len(ids))
	for _, id := range ids {
		g, err := s.GetGrant(ctx, id)
		if err != nil {
			continue
		}
		out = append(out, g)
	}
	return out, nil
}

// Ping implements store.Store.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Close implements store.Store.
func (s *Store) Close() error { return s.db.Close() }
