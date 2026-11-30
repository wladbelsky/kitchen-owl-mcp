package store_test

import (
	"bytes"
	"testing"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/store"
)

func TestParseURL(t *testing.T) {
	cases := map[string]string{
		"sqlite:///data/kitchenowl-mcp.db": "/data/kitchenowl-mcp.db",
		"sqlite://relative.db":             "relative.db",
		"sqlite:relative.db":               "relative.db",
		"sqlite::memory:":                  ":memory:",
		"file:///tmp/x.db":                 "/tmp/x.db",
	}
	for in, want := range cases {
		d, err := store.ParseURL(in)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if d.Scheme != "sqlite" || d.Path != want {
			t.Fatalf("%s: got %+v, want path %q", in, d, want)
		}
	}
	for _, bad := range []string{"", "postgres://u@h/db", "mysql://x", "sqlite://"} {
		if _, err := store.ParseURL(bad); err == nil {
			t.Fatalf("%q: expected error", bad)
		}
	}
}

func TestSealer(t *testing.T) {
	if _, err := store.NewSealer([]byte("short")); err == nil {
		t.Fatal("short key must be rejected")
	}
	s, err := store.NewSealer([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	ct, err := s.Seal([]byte("llt-token"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("llt-token")) {
		t.Fatal("ciphertext contains plaintext")
	}
	pt, err := s.Open(ct)
	if err != nil || string(pt) != "llt-token" {
		t.Fatalf("roundtrip: %v %q", err, pt)
	}
	ct[len(ct)-1] ^= 1
	if _, err := s.Open(ct); err == nil {
		t.Fatal("tampered ciphertext must fail")
	}
	other, _ := store.NewSealer([]byte("another-secret-key-32-bytes-long"))
	ct2, _ := s.Seal([]byte("x"))
	if _, err := other.Open(ct2); err == nil {
		t.Fatal("different key must fail")
	}
}

func TestHashAndRandom(t *testing.T) {
	if store.HashToken("a") == store.HashToken("b") || len(store.HashToken("a")) != 64 {
		t.Fatal("bad hash")
	}
	if a, b := store.RandomToken(32), store.RandomToken(32); a == b || len(a) != 43 {
		t.Fatalf("bad random token %q %q", a, b)
	}
}
