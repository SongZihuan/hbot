// Package secret is the facade for the encrypted credential service.
package secret

import "github.com/SongZihuan/hbot/secret/internal/service"

// Service is the encrypted credential store.
type Service = service.Service

// Config configures the secret service.
type Config = service.Config

// AuthInjector injects one HTTP auth header at the RoundTripper boundary.
type AuthInjector = service.AuthInjector

// ErrInvalidConfig indicates a secret Config failed validation.
var ErrInvalidConfig = service.ErrInvalidConfig

// ErrNotFound indicates a requested credential does not exist.
var ErrNotFound = service.ErrNotFound

// SealAlgorithm identifies the envelope encryption scheme used by Seal and SetSealed.
const SealAlgorithm = service.SealAlgorithm

// NewService opens or initializes the encrypted SQLite secret service.
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// Seal encrypts plaintext to serverPubKey using X25519, HKDF-SHA256, and AES-256-GCM.
func Seal(serverPubKey []byte, plaintext string) ([]byte, error) {
	return service.Seal(serverPubKey, plaintext)
}
