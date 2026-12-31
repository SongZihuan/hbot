// Package config persists the remote Ops client settings under ~/.hbot/client.yaml.
// It never stores bot runtime secrets (LLM keys, Telegram tokens, etc.).
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	DefaultFileName = "client.yaml"
	EnvOpsURL       = "HBOT_OPS_URL"
	EnvOpsToken     = "HBOT_OPS_TOKEN"
)

// Config holds remote Ops connection settings for the local CLI.
type Config struct {
	OpsURL   string    `yaml:"ops_url,omitempty"`
	OpsToken string    `yaml:"ops_token,omitempty"`
	IRC      IRCConfig `yaml:"irc,omitempty"`
}

// IRCConfig 保存开发对话通道的 IRC 客户端设置。密码只给本机 CLI 使用，日志不得打印。
type IRCConfig struct {
	Addr     string `yaml:"addr,omitempty"`
	Nick     string `yaml:"nick,omitempty"`
	Password string `yaml:"password,omitempty"`
	TLS      bool   `yaml:"tls,omitempty"`
}

// ResolvePath returns explicit when set, otherwise ~/.hbot/client.yaml.
func ResolvePath(explicit string) (string, error) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return filepath.Abs(trimmed)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("client/config: resolve user home: %w", err)
	}
	return filepath.Join(home, ".hbot", DefaultFileName), nil
}

// Load reads config from path, returning an empty Config if the file does not exist.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("client/config: read %s: %w", path, err)
	}
	var cfg Config
	if len(strings.TrimSpace(string(raw))) == 0 {
		return cfg, nil
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("client/config: parse %s: %w", path, err)
	}
	return cfg, nil
}

// Save atomically writes cfg to path with 0600 permissions.
func Save(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("client/config: create dir: %w", err)
	}
	raw, err := yaml.Marshal(&cfg)
	if err != nil {
		return fmt.Errorf("client/config: marshal: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("client/config: write temp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("client/config: commit: %w", err)
	}
	return nil
}

// ResolveOps resolves (configPath, opsURL, opsToken) with priority: flag > env > client.yaml.
func ResolveOps(configFlag, urlFlag, tokenFlag string) (path, opsURL, opsToken string, err error) {
	path, err = ResolvePath(configFlag)
	if err != nil {
		return "", "", "", err
	}
	cfg, err := Load(path)
	if err != nil {
		return "", "", "", err
	}
	opsURL = strings.TrimRight(firstNonEmpty(urlFlag, os.Getenv(EnvOpsURL), cfg.OpsURL), "/")
	opsToken = firstNonEmpty(tokenFlag, os.Getenv(EnvOpsToken), cfg.OpsToken)
	return path, opsURL, opsToken, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
