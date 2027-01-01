package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	yamlv3 "gopkg.in/yaml.v3"
)

const (
	// Version 是默认版本号；发布构建时可通过 ldflags 覆盖。
	Version = "0.2.0-dev"
	// DefaultConfigFileName 是宿主底座配置文件的默认文件名。
	DefaultConfigFileName = "config.yaml"
	// DefaultOpsAddr 是 `server.ops_addr` 的默认监听地址。
	DefaultOpsAddr = "127.0.0.1:8788"
	// EnvConfigPath 指定配置文件路径的环境变量名。
	EnvConfigPath = "HBOT_CONFIG"
	// EnvHomeDir 指定宿主根目录路径的环境变量名。
	EnvHomeDir = "HBOT_HOME"
)

// SaveMode 控制 [SaveDefault] 与 [Init] 在目标 `config.yaml` 已存在时的行为。
type SaveMode int

const (
	// SaveCreateOnly 在 `config.yaml` 已存在时返回错误，避免误覆盖现有配置。
	SaveCreateOnly SaveMode = iota
	// SaveOverwrite 允许覆盖已存在的 `config.yaml`。
	SaveOverwrite
)

// Init 初始化宿主根目录并按 mode 写入默认 `config.yaml` 与示例 Bot 定义。
//
// 返回最终写入的配置文件路径。
func Init(homeOverride, configOverride string, mode SaveMode) (string, error) {
	homeDir, configPath, err := ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return "", err
	}
	if err := SaveDefault(homeDir, configPath, mode); err != nil {
		return "", err
	}
	return configPath, nil
}

// ServerConfig 保存守护进程级别的底座配置（如 Ops 控制面监听地址）。
type ServerConfig struct {
	// OpsAddr 指定 `/v1/ops/*` 远程控制面监听地址；默认监听 `127.0.0.1:8788`，可改为其他地址。
	OpsAddr string `koanf:"ops_addr" yaml:"ops_addr"`
}

// Config 是存储在 `~/.hbot/config.yaml` 的宿主底座配置。
//
// 该文件只保留底座项。Bots 在 [Load] 后从 `bot.d/<bot_id>.yaml` 填入已成功加载的定义；
// BotErrors 记录单个 Bot 定义加载失败的原因，不影响服务端启动。
type Config struct {
	// HomeDir 是宿主状态与配置所在的根目录路径。
	HomeDir string `koanf:"home_dir" yaml:"home_dir"`
	// Server 保存守护进程级控制面选项。
	Server ServerConfig `koanf:"server" yaml:"server"`
	// Bots 保存从 `bot.d/` 成功加载的全部 Bot 定义，不序列化到 `config.yaml`。
	Bots []BotConfig `koanf:"-" yaml:"-"`
	// BotErrors 记录单个 Bot 定义加载或校验失败的原因，键为 bot_id。
	BotErrors map[string]string `koanf:"-" yaml:"-"`
}

// DefaultHomeDir 解析宿主根目录，优先读取 [EnvHomeDir]，否则回退到 `~/.hbot`。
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

// ResolvePaths 解析生效的宿主根目录与配置文件路径。
//
// 优先级：显式覆盖参数 > 环境变量（[EnvHomeDir] / [EnvConfigPath]）> 默认路径。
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

// DefaultConfig 返回适用于单机起步的默认 [Config] 模板，内含一个 default Bot 定义。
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

// SaveDefault 初始化 homeDir（0700）及其子目录（bots、bot.d、data、keys）、密钥文件，
// 并按 mode 写入 `config.yaml`（0600）与默认 Bot 定义。
func SaveDefault(homeDir, configPath string, mode SaveMode) error {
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
	if mode == SaveCreateOnly {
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

// Load 使用 koanf 加载并校验底座 `config.yaml`，随后挂载 `bot.d/` 中的全部 Bot 定义。
//
// 若 `config.yaml` 仍包含已废弃的顶层 `bots` 字段，直接返回错误。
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

// BotDir 返回指定 botID 的轻状态包运行目录。
func (c *Config) BotDir(botID string) string {
	return filepath.Join(c.HomeDir, "bots", botID)
}

// KeysDir 返回存放主密钥与 X25519 私钥的目录路径。
func (c *Config) KeysDir() string { return filepath.Join(c.HomeDir, "keys") }

// DataDir 返回存放宿主运行时数据库与令牌文件的目录路径。
func (c *Config) DataDir() string { return filepath.Join(c.HomeDir, "data") }

// SecretDBPath 返回加密 SQLite 密钥库 `secret.db` 的完整路径。
func (c *Config) SecretDBPath() string { return filepath.Join(c.DataDir(), "secret.db") }

// OpsTokensPath 返回持久化哈希后的 Ops 管理员令牌文件路径。
func (c *Config) OpsTokensPath() string { return filepath.Join(c.DataDir(), "ops_tokens.json") }
