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

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	yamlv3 "gopkg.in/yaml.v3"
)

const (
	DefaultConfigFileName = "config.yaml"
	// DefaultOpsAddr 是 server.ops_addr 的默认监听地址。
	DefaultOpsAddr      = "127.0.0.1:8788"
	EnvConfigPath       = "HBOT_CONFIG"
	EnvHomeDir          = "HBOT_HOME"
	EnvSecretMasterKey  = "HBOT_SECRET_MASTER_KEY"
	EnvSecretPrivateKey = "HBOT_SECRET_PRIVATE_KEY"
	secretKeySize       = 32
)

// ServerConfig 保存宿主进程级配置（如 Ops 控制面监听地址）。
type ServerConfig struct {
	// OpsAddr 指定 /v1/ops/* 远程控制面监听地址；默认监听 127.0.0.1:8788，可改为其他地址。
	OpsAddr string `koanf:"ops_addr" yaml:"ops_addr"`
}

// Config is the root host configuration stored at ~/.hbot/config.yaml.
//
// 该文件只保留底座项。Bots 在 Load 后从 bot.d/<bot_id>.yaml 填入已成功加载的定义；
// BotErrors 记录单个 Bot 定义加载失败的原因，不影响 Server 启动。
type Config struct {
	HomeDir   string            `koanf:"home_dir" yaml:"home_dir"`
	Server    ServerConfig      `koanf:"server" yaml:"server"`
	Bots      []BotConfig       `koanf:"-" yaml:"-"`
	BotErrors map[string]string `koanf:"-" yaml:"-"`
}

// DefaultHomeDir resolves the host home directory.
func DefaultHomeDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv(EnvHomeDir)); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: resolve user home: %w", err)
	}
	return filepath.Join(home, ".hbot"), nil
}

// ResolvePaths determines the effective home directory and config file path.
func ResolvePaths(homeOverride, configOverride string) (homeDir, configPath string, err error) {
	homeDir = strings.TrimSpace(homeOverride)
	if homeDir == "" {
		homeDir, err = DefaultHomeDir()
		if err != nil {
			return "", "", err
		}
	}
	configPath = strings.TrimSpace(configOverride)
	if configPath == "" {
		if env := strings.TrimSpace(os.Getenv(EnvConfigPath)); env != "" {
			configPath = env
		} else {
			configPath = filepath.Join(homeDir, DefaultConfigFileName)
		}
	}
	return homeDir, configPath, nil
}

// DefaultConfig returns a starter configuration suitable for single-machine setup.
func DefaultConfig(homeDir string) Config {
	return Config{
		HomeDir: homeDir,
		Server: ServerConfig{
			OpsAddr: DefaultOpsAddr,
		},
		Bots: []BotConfig{
			{
				ID:               "default",
				SystemPrompt:     "You are a concise, reliable digital teammate. Keep long-term rules/knowledge updated via memory__*, schedule future work or follow-up reminders via cron__*, and resolve every pending todo via todo__complete, todo__abandon, or todo__defer.",
				MaxSteps:         32,
				TimelineLimit:    40,
				CompactThreshold: 50,
				PollInterval:     "2s",
				LLM: LLMConfig{
					Provider:    "openai",
					Model:       "gpt-4o-mini",
					WireMode:    "chat_completions",
					SecretScope: "llm",
				},
				Telegram: TelegramConfig{
					Enabled:     false,
					SecretScope: "telegram",
				},
				IRC: IRCConfig{
					Enabled:     false,
					SecretScope: "irc",
				},
			},
		},
	}
}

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

// SaveDefault initializes homeDir (0700), subdirectories (bots, data, keys),
// secret keys, and writes config.yaml (0600) if missing (or when force is true).
func SaveDefault(homeDir, configPath string, force bool) error {
	for _, dir := range []string{
		homeDir,
		filepath.Join(homeDir, "bots"),
		filepath.Join(homeDir, BotConfigDirName),
		filepath.Join(homeDir, "data"),
		filepath.Join(homeDir, "keys"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("config: create dir %s: %w", dir, err)
		}
	}
	if _, _, err := EnsureSecretKeys(homeDir); err != nil {
		return err
	}
	if !force {
		if _, err := os.Stat(configPath); err == nil {
			return fmt.Errorf("config: %s already exists (use --force to overwrite)", configPath)
		}
	}
	cfg := DefaultConfig(homeDir)
	for _, bc := range cfg.Bots {
		if err := WriteBotConfig(homeDir, bc); err != nil {
			return err
		}
	}
	base := Config{HomeDir: cfg.HomeDir, Server: cfg.Server}
	raw, err := yamlv3.Marshal(&base)
	if err != nil {
		return fmt.Errorf("config: marshal default: %w", err)
	}
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		return fmt.Errorf("config: write %s: %w", configPath, err)
	}
	return nil
}

// Load reads configPath using koanf/v2 and validates the resulting Config.
func Load(homeOverride, configOverride string) (*Config, error) {
	homeDir, configPath, err := ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return nil, err
	}
	k := koanf.New(".")
	if err := k.Load(file.Provider(configPath), yaml.Parser()); err != nil {
		return nil, fmt.Errorf("config: load %s: %w", configPath, err)
	}
	if k.Exists("bots") {
		return nil, fmt.Errorf("config: %s: top-level \"bots\" is no longer supported; move bot definitions to %s/<bot_id>.yaml", configPath, BotConfigDirName)
	}
	var cfg Config
	if err := k.Unmarshal("", &cfg); err != nil {
		return nil, fmt.Errorf("config: unmarshal %s: %w", configPath, err)
	}
	if strings.TrimSpace(homeOverride) != "" || strings.TrimSpace(cfg.HomeDir) == "" {
		cfg.HomeDir = homeDir
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := cfg.attachBotConfigs(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate 只检查服务端底座项。Bot 定义由 [ValidateBot] 单独校验。
func (c *Config) Validate() error {
	if strings.TrimSpace(c.HomeDir) == "" {
		return errors.New("config: home_dir is required")
	}
	c.Server.OpsAddr = strings.TrimSpace(c.Server.OpsAddr)
	if c.Server.OpsAddr == "" {
		c.Server.OpsAddr = DefaultOpsAddr
	}
	return nil
}

// BotDir returns the light state bundle directory for botID.
func (c *Config) BotDir(botID string) string {
	return filepath.Join(c.HomeDir, "bots", botID)
}

// KeysDir returns the directory containing secret master and private keys.
func (c *Config) KeysDir() string { return filepath.Join(c.HomeDir, "keys") }

// DataDir returns the directory containing host runtime databases.
func (c *Config) DataDir() string { return filepath.Join(c.HomeDir, "data") }

// SecretDBPath returns the encrypted SQLite secret store path.
func (c *Config) SecretDBPath() string { return filepath.Join(c.DataDir(), "secret.db") }

// OpsTokensPath returns the persisted hashed Ops admin token store path.
func (c *Config) OpsTokensPath() string { return filepath.Join(c.DataDir(), "ops_tokens.json") }
