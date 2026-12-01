// Package storetest contains backend-agnostic contract tests for store.Store.
// Every store implementation should call Run from its own tests.
package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/store"
)

// Run executes the contract test-suite against stores produced by newStore.
// newStore must return an empty store; it is called once per sub-test.
func Run(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	seed := func(t *testing.T, s store.Store) *store.Grant {
		t.Helper()
		c := &store.Client{ID: "client-1", Name: "Claude", RedirectURIs: []string{"https://claude.ai/api/mcp/auth_callback"}, CreatedAt: now}
		if err := s.CreateClient(ctx, c); err != nil {
			t.Fatal(err)
		}
		g := &store.Grant{ID: "grant-1", ClientID: c.ID, KitchenOwlUserID: 7, KitchenOwlUsername: "alice",
			EncryptedToken: []byte{1, 2, 3}, OwnsToken: true, CreatedAt: now, LastUsedAt: now}
		if err := s.CreateGrant(ctx, g); err != nil {
			t.Fatal(err)
		}
		return g
	}

	t.Run("clients", func(t *testing.T) {
		s := newStore(t)
		if _, err := s.GetClient(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("want ErrNotFound, got %v", err)
		}
		seed(t, s)
		c, err := s.GetClient(ctx, "client-1")
		if err != nil {
			t.Fatal(err)
		}
		if c.Name != "Claude" || len(c.RedirectURIs) != 1 || !c.CreatedAt.Equal(now) {
			t.Fatalf("unexpected client %+v", c)
		}
		if err := s.CreateClient(ctx, &store.Client{ID: "client-1", CreatedAt: now}); err == nil {
			t.Fatal("duplicate client id must fail")
		}
	})

	t.Run("grants", func(t *testing.T) {
		s := newStore(t)
		seed(t, s)
		g, err := s.GetGrant(ctx, "grant-1")
		if err != nil {
			t.Fatal(err)
		}
		if g.KitchenOwlUsername != "alice" || !g.OwnsToken || string(g.EncryptedToken) != "\x01\x02\x03" {
			t.Fatalf("unexpected grant %+v", g)
		}
		later := now.Add(time.Hour)
		if err := s.TouchGrant(ctx, g.ID, later); err != nil {
			t.Fatal(err)
		}
		if g, _ = s.GetGrant(ctx, g.ID); !g.LastUsedAt.Equal(later) {
			t.Fatalf("touch not persisted: %v", g.LastUsedAt)
		}
	})

	t.Run("auth codes are single use and expire", func(t *testing.T) {
		s := newStore(t)
		g := seed(t, s)
		code := &store.AuthCode{Hash: "h1", GrantID: g.ID, ClientID: g.ClientID, RedirectURI: "https://x/cb",
			CodeChallenge: "abc", Resource: "https://mcp/mcp", ExpiresAt: now.Add(time.Minute)}
		if err := s.CreateAuthCode(ctx, code); err != nil {
			t.Fatal(err)
		}
		got, err := s.ConsumeAuthCode(ctx, "h1", now)
		if err != nil || got.CodeChallenge != "abc" || got.Resource != "https://mcp/mcp" {
			t.Fatalf("consume: %v %+v", err, got)
		}
		if _, err := s.ConsumeAuthCode(ctx, "h1", now); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("second consume must fail, got %v", err)
		}
		code.Hash = "h2"
		_ = s.CreateAuthCode(ctx, code)
		if _, err := s.ConsumeAuthCode(ctx, "h2", now.Add(2*time.Minute)); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expired code must fail, got %v", err)
		}
	})

	t.Run("tokens", func(t *testing.T) {
		s := newStore(t)
		g := seed(t, s)
		at := &store.Token{Hash: "a1", Kind: store.AccessToken, GrantID: g.ID, ClientID: g.ClientID, ExpiresAt: now.Add(time.Hour)}
		rt := &store.Token{Hash: "r1", Kind: store.RefreshToken, GrantID: g.ID, ClientID: g.ClientID, ExpiresAt: now.Add(24 * time.Hour)}
		for _, tk := range []*store.Token{at, rt} {
			if err := s.CreateToken(ctx, tk); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.GetToken(ctx, "a1", store.AccessToken, now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetToken(ctx, "a1", store.RefreshToken, now); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("kind must be checked")
		}
		if _, err := s.GetToken(ctx, "a1", store.AccessToken, now.Add(2*time.Hour)); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("expired token must not be returned")
		}
		if _, err := s.ConsumeToken(ctx, "r1", store.RefreshToken, now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ConsumeToken(ctx, "r1", store.RefreshToken, now); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("refresh token must be single use")
		}
		if err := s.DeleteToken(ctx, "a1"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetToken(ctx, "a1", store.AccessToken, now); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("deleted token still present")
		}
	})

	t.Run("delete grant cascades", func(t *testing.T) {
		s := newStore(t)
		g := seed(t, s)
		_ = s.CreateToken(ctx, &store.Token{Hash: "a1", Kind: store.AccessToken, GrantID: g.ID, ClientID: g.ClientID, ExpiresAt: now.Add(time.Hour)})
		_ = s.CreateAuthCode(ctx, &store.AuthCode{Hash: "c1", GrantID: g.ID, ClientID: g.ClientID, ExpiresAt: now.Add(time.Hour)})
		if err := s.DeleteGrant(ctx, g.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetToken(ctx, "a1", store.AccessToken, now); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("token must be deleted with grant")
		}
		if _, err := s.ConsumeAuthCode(ctx, "c1", now); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("code must be deleted with grant")
		}
	})

	t.Run("cleanup and stale grants", func(t *testing.T) {
		s := newStore(t)
		g := seed(t, s)
		_ = s.CreateToken(ctx, &store.Token{Hash: "old", Kind: store.RefreshToken, GrantID: g.ID, ClientID: g.ClientID, ExpiresAt: now.Add(-time.Second)})
		if stale, _ := s.StaleGrants(ctx, now.Add(time.Hour)); len(stale) != 0 {
			t.Fatal("grant with (expired, not yet cleaned) token is not stale yet")
		}
		n, err := s.DeleteExpired(ctx, now)
		if err != nil || n != 1 {
			t.Fatalf("DeleteExpired: %d %v", n, err)
		}
		if stale, _ := s.StaleGrants(ctx, now.Add(-time.Hour)); len(stale) != 0 {
			t.Fatal("grant younger than cutoff must not be stale")
		}
		stale, err := s.StaleGrants(ctx, now.Add(time.Hour))
		if err != nil || len(stale) != 1 || stale[0].ID != g.ID {
			t.Fatalf("StaleGrants: %v %+v", err, stale)
		}
	})

	t.Run("delete grant tokens", func(t *testing.T) {
		s := newStore(t)
		g := seed(t, s)
		_ = s.CreateToken(ctx, &store.Token{Hash: "a1", Kind: store.AccessToken, GrantID: g.ID, ClientID: g.ClientID, ExpiresAt: now.Add(time.Hour)})
		_ = s.CreateToken(ctx, &store.Token{Hash: "r1", Kind: store.RefreshToken, GrantID: g.ID, ClientID: g.ClientID, ExpiresAt: now.Add(time.Hour)})
		if err := s.DeleteGrantTokens(ctx, g.ID); err != nil {
			t.Fatal(err)
		}
		for _, h := range []struct {
			hash string
			kind store.TokenKind
		}{{"a1", store.AccessToken}, {"r1", store.RefreshToken}} {
			if _, err := s.GetToken(ctx, h.hash, h.kind, now); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("%s must be deleted", h.hash)
			}
		}
		if _, err := s.GetGrant(ctx, g.ID); err != nil {
			t.Fatal("the grant itself must remain")
		}
	})

	t.Run("stale is based on last use", func(t *testing.T) {
		s := newStore(t)
		g := seed(t, s) // created at now, no tokens
		if err := s.TouchGrant(ctx, g.ID, now.Add(5*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if stale, _ := s.StaleGrants(ctx, now.Add(5*time.Hour)); len(stale) != 0 {
			t.Fatal("an old grant used recently must not be stale")
		}
		if stale, _ := s.StaleGrants(ctx, now.Add(6*time.Hour)); len(stale) != 1 {
			t.Fatal("a grant unused since before the cutoff must be stale")
		}
	})

	t.Run("ping", func(t *testing.T) {
		if err := newStore(t).Ping(ctx); err != nil {
			t.Fatal(err)
		}
	})
}
