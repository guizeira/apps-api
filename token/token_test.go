package token

import (
	"errors"
	"testing"
)

func TestCreateAndLookup(t *testing.T) {
	s, err := OpenStore(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	tok, err := s.Create("ci-bot")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(tok.Value) != 32 {
		t.Fatalf("want 32-char token, got %d", len(tok.Value))
	}

	got, err := s.Lookup(tok.Value)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if got.Label != "ci-bot" {
		t.Fatalf("label: want ci-bot, got %q", got.Label)
	}
	if got.Scopes != "security" {
		t.Fatalf("default scope: want security, got %q", got.Scopes)
	}
}

func TestLookupUnknown(t *testing.T) {
	s, _ := OpenStore(":memory:")
	defer s.Close()
	if _, err := s.Lookup(""); !errors.Is(err, ErrUnknown) {
		t.Fatalf("empty token: want ErrUnknown, got %v", err)
	}
	if _, err := s.Lookup("bogus"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("missing: want ErrUnknown, got %v", err)
	}
}

func TestRevoke(t *testing.T) {
	s, _ := OpenStore(":memory:")
	defer s.Close()
	tok, _ := s.Create("")
	if err := s.Revoke(tok.Value); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := s.Lookup(tok.Value); !errors.Is(err, ErrUnknown) {
		t.Fatalf("after revoke: want ErrUnknown, got %v", err)
	}
	// Idempotent — revoking a missing token is fine.
	if err := s.Revoke("never-existed"); err != nil {
		t.Fatalf("revoke missing: %v", err)
	}
}

func TestTokenUniqueness(t *testing.T) {
	s, _ := OpenStore(":memory:")
	defer s.Close()
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		tok, err := s.Create("")
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		if seen[tok.Value] {
			t.Fatalf("duplicate token on iteration %d", i)
		}
		seen[tok.Value] = true
	}
}
