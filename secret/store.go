package secret

import (
	"crypto/ecdh"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// Store holds per-(owner, name) credentials encrypted individually with AES-256-GCM
// in a SQLite WAL database, binding owner+"\x00"+name as AAD.
type Store struct {
	mu     sync.Mutex
	path   string
	db     *sql.DB
	master []byte
	priv   *ecdh.PrivateKey
	items  map[string]string
}

func entryKey(owner, name string) string {
	return owner + "\x00" + name
}

// New opens the encrypted SQLite secret store.
func New(cfg Config) (*Store, error) { return Open(cfg) }

// Open opens or initializes the encrypted SQLite secret store.
func Open(cfg Config) (*Store, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	path := strings.TrimSpace(cfg.DBPath)
	priv, err := ecdh.X25519().NewPrivateKey(append([]byte(nil), cfg.PrivateKey...))
	if err != nil {
		return nil, fmt.Errorf("secret: invalid private key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("secret: create db dir: %w", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("secret: open db: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL"} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("secret: %s: %w", pragma, err)
		}
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS secrets (
		owner TEXT NOT NULL,
		name TEXT NOT NULL,
		nonce BLOB NOT NULL,
		ciphertext BLOB NOT NULL,
		PRIMARY KEY(owner, name)
	)`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("secret: create schema: %w", err)
	}
	if err := chmodStore(path); err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &Store{
		path:   path,
		db:     db,
		master: append([]byte(nil), cfg.MasterKey...),
		priv:   priv,
		items:  make(map[string]string),
	}
	if err := s.reloadLocked(); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err := chmodStore(path); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// PublicKey returns a copy of the X25519 public key used for envelope sealing.
func (s *Store) PublicKey() []byte {
	return append([]byte(nil), s.priv.PublicKey().Bytes()...)
}

func (s *Store) readyLocked() error {
	if s.db == nil {
		return errors.New("secret: store is closed")
	}
	return nil
}

func (s *Store) reloadLocked() error {
	if err := s.readyLocked(); err != nil {
		return err
	}
	rows, err := s.db.Query(`SELECT owner, name, nonce, ciphertext FROM secrets`)
	if err != nil {
		return fmt.Errorf("secret: query secrets: %w", err)
	}
	items := make(map[string]string)
	for rows.Next() {
		var owner, name string
		var nonce, ciphertext []byte
		if err := rows.Scan(&owner, &name, &nonce, &ciphertext); err != nil {
			_ = rows.Close()
			return fmt.Errorf("secret: scan secret: %w", err)
		}
		ek := entryKey(owner, name)
		plain, err := gcmOpen(s.master, nonce, ciphertext, []byte(ek))
		if err != nil {
			_ = rows.Close()
			return fmt.Errorf("secret: decrypt %s/%s: %w", owner, name, err)
		}
		items[ek] = string(plain)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("secret: iterate secrets: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("secret: close rows: %w", err)
	}
	s.items = items
	return nil
}

// Set stores a credential for (owner, name).
func (s *Store) Set(owner, name, value string) error {
	owner = strings.TrimSpace(owner)
	name = strings.TrimSpace(name)
	if owner == "" || name == "" {
		return errors.New("secret: owner and name are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return err
	}
	ek := entryKey(owner, name)
	nonce, ct, err := gcmSeal(s.master, []byte(value), []byte(ek))
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(
		`INSERT INTO secrets(owner, name, nonce, ciphertext) VALUES(?, ?, ?, ?)
		 ON CONFLICT(owner, name) DO UPDATE SET nonce = excluded.nonce, ciphertext = excluded.ciphertext`,
		owner, name, nonce, ct,
	); err != nil {
		return fmt.Errorf("secret: save %s/%s: %w", owner, name, err)
	}
	s.items[ek] = value
	return chmodStore(s.path)
}

// SetSealed decrypts an X25519 sealed envelope and stores the resulting credential.
func (s *Store) SetSealed(owner, name string, sealed []byte) error {
	plain, err := unseal(s.priv, sealed)
	if err != nil {
		return err
	}
	return s.Set(owner, name, plain)
}

// Get retrieves a decrypted credential for (owner, name).
func (s *Store) Get(owner, name string) (string, error) {
	owner = strings.TrimSpace(owner)
	name = strings.TrimSpace(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return "", err
	}
	val, ok := s.items[entryKey(owner, name)]
	if !ok {
		return "", fmt.Errorf("%w: %s/%s", ErrNotFound, owner, name)
	}
	return val, nil
}

// Delete removes a credential for (owner, name).
func (s *Store) Delete(owner, name string) error {
	owner = strings.TrimSpace(owner)
	name = strings.TrimSpace(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM secrets WHERE owner = ? AND name = ?`, owner, name); err != nil {
		return fmt.Errorf("secret: delete %s/%s: %w", owner, name, err)
	}
	delete(s.items, entryKey(owner, name))
	return chmodStore(s.path)
}

// ListNames returns sorted credential names stored for owner (never secret values).
func (s *Store) ListNames(owner string) []string {
	owner = strings.TrimSpace(owner)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_ = s.reloadLocked()
	}
	prefix := owner + "\x00"
	var out []string
	for k := range s.items {
		if strings.HasPrefix(k, prefix) {
			out = append(out, strings.TrimPrefix(k, prefix))
		}
	}
	sort.Strings(out)
	return out
}

// Has reports whether a credential exists for (owner, name).
func (s *Store) Has(owner, name string) bool {
	owner = strings.TrimSpace(owner)
	name = strings.TrimSpace(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_ = s.reloadLocked()
	}
	_, ok := s.items[entryKey(owner, name)]
	return ok
}

// AuthInjector injects a single HTTP auth header strictly at the http.RoundTripper boundary.
type AuthInjector struct {
	header string
	value  string
}

// RoundTripper wraps base so requests receive the bound auth header without exposing it to callers.
func (i *AuthInjector) RoundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	if i == nil {
		return base
	}
	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		cloned := req.Clone(req.Context())
		cloned.Header.Set(i.header, i.value)
		return base.RoundTrip(cloned)
	})
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// BearerInjector returns an opaque AuthInjector setting Authorization: Bearer <secret>.
func (s *Store) BearerInjector(owner, name string) (*AuthInjector, error) {
	val, err := s.Get(owner, name)
	if err != nil {
		return nil, err
	}
	return &AuthInjector{header: "Authorization", value: "Bearer " + val}, nil
}

// HeaderInjector returns an opaque AuthInjector setting headerName: <secret>.
func (s *Store) HeaderInjector(owner, name, headerName string) (*AuthInjector, error) {
	if strings.TrimSpace(headerName) == "" {
		return s.BearerInjector(owner, name)
	}
	val, err := s.Get(owner, name)
	if err != nil {
		return nil, err
	}
	return &AuthInjector{header: headerName, value: val}, nil
}

func chmodStore(path string) error {
	for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(candidate, filePerm); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("secret: chmod %s: %w", candidate, err)
		}
	}
	return nil
}
