// Package secret implements an encrypted SQLite WAL credential store with
// X25519 envelope sealing and transport-boundary HTTP auth injection.
package secret

import (
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrInvalidConfig indicates a secret Config failed validation.
	ErrInvalidConfig = errors.New("secret: invalid config")
	// ErrNotFound indicates a requested credential does not exist.
	ErrNotFound = errors.New("secret: not found")
)

const (
	keySize   = 32
	nonceSize = 12
	filePerm  = 0o600
)

// Config is the pure Go configuration for the secret store.
// MasterKey and PrivateKey are required 32-byte values injected by the caller.
// This package does not read, write, or generate key sidecar files.
type Config struct {
	DBPath     string
	MasterKey  []byte
	PrivateKey []byte
}

// Validate checks secret configuration invariants.
func (c Config) Validate() error {
	if strings.TrimSpace(c.DBPath) == "" {
		return fmt.Errorf("%w: secret db_path is required", ErrInvalidConfig)
	}
	if len(c.MasterKey) != keySize {
		return fmt.Errorf("%w: secret master_key must be %d bytes", ErrInvalidConfig, keySize)
	}
	if len(c.PrivateKey) != keySize {
		return fmt.Errorf("%w: secret private_key must be %d bytes", ErrInvalidConfig, keySize)
	}
	return nil
}
