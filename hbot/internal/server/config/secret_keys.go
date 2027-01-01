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
	// EnvSecretMasterKey 是以十六进制提供 32 字节密钥库主密钥的环境变量名。
	EnvSecretMasterKey = "HBOT_SECRET_MASTER_KEY"
	// EnvSecretPrivateKey 是以十六进制提供 32 字节 X25519 私钥的环境变量名。
	EnvSecretPrivateKey = "HBOT_SECRET_PRIVATE_KEY"
	// secretKeySize 是主密钥与 X25519 私钥的固定字节长度。
	secretKeySize = 32
)

// EnsureSecretKeys 加载 32 字节主密钥与 X25519 私钥。
//
// 当 [EnvSecretMasterKey] 或 [EnvSecretPrivateKey] 已设置时优先使用环境变量（十六进制）；
// 否则从 `<homeDir>/keys/{secret.master,secret.private}` 读取或首次随机生成（0600 权限）。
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

// loadOrCreateKey 优先从环境变量 envName 解析密钥，否则从 path 读取或在缺失时随机创建。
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
