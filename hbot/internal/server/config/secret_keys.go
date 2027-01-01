package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	EnvSecretMasterKey  = "HBOT_SECRET_MASTER_KEY"
	EnvSecretPrivateKey = "HBOT_SECRET_PRIVATE_KEY"
	secretKeySize       = 32
)

// EnsureSecretKeys loads the 32-byte master and X25519 private keys from
// HBOT_SECRET_MASTER_KEY / HBOT_SECRET_PRIVATE_KEY (hex) when set, or loads/creates
// them under <homeDir>/keys/{secret.master,secret.private} with 0600 permissions.
func EnsureSecretKeys(homeDir string) (masterKey, privateKey []byte, err error) {
	keysDir := filepath.Join(homeDir, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("config: create keys dir: %w", err)
	}
	masterKey, err = loadOrCreateKey(EnvSecretMasterKey, filepath.Join(keysDir, "secret.master"))
	if err != nil {
		return nil, nil, err
	}
	privateKey, err = loadOrCreateKey(EnvSecretPrivateKey, filepath.Join(keysDir, "secret.private"))
	if err != nil {
		return nil, nil, err
	}
	return masterKey, privateKey, nil
}

func loadOrCreateKey(envName, path string) ([]byte, error) {
	if raw := strings.TrimSpace(os.Getenv(envName)); raw != "" {
		decoded, err := hex.DecodeString(raw)
		if err != nil || len(decoded) != secretKeySize {
			return nil, fmt.Errorf("config: %s must be %d hex chars (%d bytes)", envName, secretKeySize*2, secretKeySize)
		}
		return decoded, nil
	}
	data, err := os.ReadFile(path)
	if err == nil {
		if len(data) != secretKeySize {
			return nil, fmt.Errorf("config: %s invalid key length %d", path, len(data))
		}
		return data, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("config: read key %s: %w", path, err)
	}
	key := make([]byte, secretKeySize)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("config: generate key %s: %w", path, err)
	}
	if err := os.WriteFile(path, key, 0o600); err != nil {
		return nil, fmt.Errorf("config: write key %s: %w", path, err)
	}
	return key, nil
}
