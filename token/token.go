// Package token is a tiny self-service token store backed by SQLite.
// There is no account, no email verification, no password: anyone can POST
// to /v1/tokens, get a random 32-char token back, and use it on the
// security endpoints. The reason the store exists at all is so that an IP
// rotator can't anonymously flood the scanner: the token forms a correlation
// id we can revoke if we see abuse.
package token

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// Token is a record returned to the caller when they create one, and read
// from the store on every authenticated request.
type Token struct {
	Value     string    // 32 hex chars = 128 bits of randomness
	Label     string    // optional free-form identifier the caller supplied
	Scopes    string    // comma-separated: "security" is the only scope today
	CreatedAt time.Time
	Revoked   bool
}

// Store persists tokens. Safe for concurrent use.
type Store struct {
	db *sql.DB
}

// OpenStore opens (or creates) a SQLite file at path and applies the schema.
// If path is ":memory:" the store is ephemeral (useful for tests).
func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("sqlite open %s: %w", path, err)
	}
	// SQLite with a single writer and modernc.org/sqlite defaults can block
	// on contention; set a conservative busy timeout and WAL to minimize it.
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000; PRAGMA journal_mode = WAL;`); err != nil {
		return nil, fmt.Errorf("sqlite pragma: %w", err)
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS tokens (
			value       TEXT PRIMARY KEY,
			label       TEXT NOT NULL DEFAULT '',
			scopes      TEXT NOT NULL DEFAULT 'security',
			created_at  INTEGER NOT NULL,
			revoked     INTEGER NOT NULL DEFAULT 0
		);
	`); err != nil {
		return nil, fmt.Errorf("sqlite schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close releases the SQLite handle.
func (s *Store) Close() error { return s.db.Close() }

// Create generates a new token with the given free-form label (may be empty)
// and persists it. The returned Token.Value is the only chance to see the
// secret; the store does not hash it (uses case-sensitive compare on read).
func (s *Store) Create(label string) (*Token, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("rand: %w", err)
	}
	tok := &Token{
		Value:     hex.EncodeToString(raw),
		Label:     label,
		Scopes:    "security",
		CreatedAt: time.Now().UTC(),
	}
	_, err := s.db.Exec(`
		INSERT INTO tokens(value, label, scopes, created_at, revoked)
		VALUES (?, ?, ?, ?, 0)
	`, tok.Value, tok.Label, tok.Scopes, tok.CreatedAt.Unix())
	if err != nil {
		return nil, fmt.Errorf("sqlite insert: %w", err)
	}
	return tok, nil
}

// ErrUnknown is returned by Lookup when the token is not in the store or
// has been revoked. Both cases are collapsed so callers cannot distinguish
// a revoked token from a never-existing one.
var ErrUnknown = errors.New("token unknown")

// Lookup returns the token record for value, or ErrUnknown.
func (s *Store) Lookup(value string) (*Token, error) {
	if value == "" {
		return nil, ErrUnknown
	}
	row := s.db.QueryRow(`
		SELECT value, label, scopes, created_at, revoked
		FROM tokens WHERE value = ? AND revoked = 0
	`, value)
	var (
		tok     Token
		created int64
		revoked int
	)
	err := row.Scan(&tok.Value, &tok.Label, &tok.Scopes, &created, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnknown
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite scan: %w", err)
	}
	tok.CreatedAt = time.Unix(created, 0).UTC()
	tok.Revoked = revoked != 0
	return &tok, nil
}

// Revoke marks a token as revoked. Subsequent Lookups return ErrUnknown.
// Returns nil even if the token did not exist (idempotent).
func (s *Store) Revoke(value string) error {
	_, err := s.db.Exec(`UPDATE tokens SET revoked = 1 WHERE value = ?`, value)
	return err
}
