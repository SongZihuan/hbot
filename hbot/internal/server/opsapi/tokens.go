// Package opsapi implements the authenticated /v1/ops/* HTTP control plane and
// in-memory one-time pairing codes for remote HBot administration.
package opsapi

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const tokenPrefix = "hbot_ops_"

// TokenInfo describes a persisted Ops admin token without exposing its plaintext value.
type TokenInfo struct {
	ID        string    `json:"id"`
	Label     string    `json:"label,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Revoked   bool      `json:"revoked"`
}

// IssuedToken is returned once when issuing a new admin token.
type IssuedToken struct {
	TokenInfo
	Token string `json:"token"`
}

type storedToken struct {
	ID        string    `json:"id"`
	Label     string    `json:"label,omitempty"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"created_at"`
	Revoked   bool      `json:"revoked"`
}

// TokenStore persists SHA-256 hashes of Ops admin tokens in a 0600 JSON file.
type TokenStore struct {
	mu     sync.Mutex
	path   string
	tokens []storedToken
}

// OpenTokenStore loads or initializes a TokenStore at path.
func OpenTokenStore(path string) (*TokenStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("opsapi: token store path is required")
	}
	ts := &TokenStore{path: path}
	if err := ts.loadLocked(); err != nil {
		return nil, err
	}
	return ts, nil
}

func (ts *TokenStore) loadLocked() error {
	raw, err := os.ReadFile(ts.path)
	if errors.Is(err, os.ErrNotExist) {
		ts.tokens = nil
		return nil
	}
	if err != nil {
		return fmt.Errorf("opsapi: read tokens: %w", err)
	}
	var list []storedToken
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &list); err != nil {
			return fmt.Errorf("opsapi: decode tokens: %w", err)
		}
	}
	ts.tokens = list
	return nil
}

func (ts *TokenStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(ts.path), 0o700); err != nil {
		return fmt.Errorf("opsapi: create token dir: %w", err)
	}
	raw, err := json.MarshalIndent(ts.tokens, "", "  ")
	if err != nil {
		return fmt.Errorf("opsapi: encode tokens: %w", err)
	}
	tmp := ts.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("opsapi: write tokens temp: %w", err)
	}
	if err := os.Rename(tmp, ts.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("opsapi: commit tokens: %w", err)
	}
	return nil
}

// Issue creates and persists a new Ops admin token, returning its plaintext once.
func (ts *TokenStore) Issue(label string) (IssuedToken, error) {
	idBytes := make([]byte, 8)
	if _, err := io.ReadFull(rand.Reader, idBytes); err != nil {
		return IssuedToken{}, err
	}
	secBytes := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, secBytes); err != nil {
		return IssuedToken{}, err
	}
	id := "tok_" + hex.EncodeToString(idBytes)
	plain := tokenPrefix + hex.EncodeToString(secBytes)
	sum := sha256.Sum256([]byte(plain))
	rec := storedToken{
		ID:        id,
		Label:     strings.TrimSpace(label),
		Hash:      hex.EncodeToString(sum[:]),
		CreatedAt: time.Now().UTC(),
		Revoked:   false,
	}

	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.tokens = append(ts.tokens, rec)
	if err := ts.saveLocked(); err != nil {
		return IssuedToken{}, err
	}
	return IssuedToken{
		TokenInfo: TokenInfo{
			ID:        rec.ID,
			Label:     rec.Label,
			CreatedAt: rec.CreatedAt,
			Revoked:   rec.Revoked,
		},
		Token: plain,
	}, nil
}

// Verify checks whether plain matches an active (non-revoked) token in constant time.
func (ts *TokenStore) Verify(plain string) bool {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return false
	}
	sum := sha256.Sum256([]byte(plain))
	gotHex := hex.EncodeToString(sum[:])

	ts.mu.Lock()
	defer ts.mu.Unlock()
	matched := false
	for _, rec := range ts.tokens {
		if rec.Revoked {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(rec.Hash), []byte(gotHex)) == 1 {
			matched = true
		}
	}
	return matched
}

// List returns metadata for all tokens sorted by creation time ascending.
func (ts *TokenStore) List() []TokenInfo {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	out := make([]TokenInfo, 0, len(ts.tokens))
	for _, rec := range ts.tokens {
		out = append(out, TokenInfo{
			ID:        rec.ID,
			Label:     rec.Label,
			CreatedAt: rec.CreatedAt,
			Revoked:   rec.Revoked,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// HasActive reports whether at least one non-revoked token exists.
func (ts *TokenStore) HasActive() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return slices.ContainsFunc(ts.tokens, func(rec storedToken) bool { return !rec.Revoked })
}

// Revoke marks the specified token ID as revoked.
func (ts *TokenStore) Revoke(id string) error {
	id = strings.TrimSpace(id)
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for i := range ts.tokens {
		if ts.tokens[i].ID == id {
			ts.tokens[i].Revoked = true
			return ts.saveLocked()
		}
	}
	return fmt.Errorf("opsapi: token %q not found", id)
}

// RevokeAll marks all existing tokens as revoked and returns how many were active.
func (ts *TokenStore) RevokeAll() (int, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	count := 0
	for i := range ts.tokens {
		if !ts.tokens[i].Revoked {
			ts.tokens[i].Revoked = true
			count++
		}
	}
	if err := ts.saveLocked(); err != nil {
		return 0, err
	}
	return count, nil
}
