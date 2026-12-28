// Package secret implements an encrypted SQLite WAL credential store with
// X25519 envelope sealing and HTTPAuthInjector transport-boundary injection.
package secret

import (
	"fmt"
	"strings"

	"github.com/SongZihuan/hbot/contract"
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
		return fmt.Errorf("%w: secret db_path is required", contract.ErrInvalidConfig)
	}
	if len(c.MasterKey) != keySize {
		return fmt.Errorf("%w: secret master_key must be %d bytes", contract.ErrInvalidConfig, keySize)
	}
	if len(c.PrivateKey) != keySize {
		return fmt.Errorf("%w: secret private_key must be %d bytes", contract.ErrInvalidConfig, keySize)
	}
	return nil
}
