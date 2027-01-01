package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	yamlv3 "gopkg.in/yaml.v3"
)

// BotConfigDirName 是每个 Bot 独立定义文件所在目录，位于 home_dir 下。
//
// 运行时轻状态仍在 bots/<bot_id>/，避免把业务定义和状态包混在一起。
const BotConfigDirName = "bot.d"

// BotConfig defines one managed single-mind bot instance.
type BotConfig struct {
	ID               string           `koanf:"id" yaml:"id"`
	SystemPrompt     string           `koanf:"system_prompt" yaml:"system_prompt,omitempty"`
	MaxSteps         int              `koanf:"max_steps" yaml:"max_steps,omitempty"`
	MaxTokens        int              `koanf:"max_tokens" yaml:"max_tokens,omitempty"`
	TimelineLimit    int              `koanf:"timeline_limit" yaml:"timeline_limit,omitempty"`
	CompactThreshold int              `koanf:"compact_threshold" yaml:"compact_threshold,omitempty"`
	PollInterval     string           `koanf:"poll_interval" yaml:"poll_interval,omitempty"`
	LLM              LLMConfig        `koanf:"llm" yaml:"llm"`
	Telegram         TelegramConfig   `koanf:"telegram" yaml:"telegram,omitempty"`
	IRC              IRCConfig        `koanf:"irc" yaml:"irc,omitempty"`
	Endpoints        []EndpointConfig `koanf:"endpoints" yaml:"endpoints,omitempty"`
	// EventLogDisabled turns off structured runtime event logs. Default false keeps logging on.
	EventLogDisabled bool `koanf:"event_log_disabled" yaml:"event_log_disabled,omitempty"`
	// EventLogRetainDays is how many calendar days of JSONL files to keep.
	// 0 means the botcore default of 30; negative means keep forever.
	EventLogRetainDays int `koanf:"event_log_retain_days" yaml:"event_log_retain_days,omitempty"`
}

// LLMConfig describes the model communication endpoint for a bot.
// Credentials live exclusively in secret.db under SecretScope.
type LLMConfig struct {
	Provider    string `koanf:"provider" yaml:"provider"`
	Model       string `koanf:"model" yaml:"model"`
	BaseURL     string `koanf:"base_url" yaml:"base_url,omitempty"`
	WireMode    string `koanf:"wire_mode" yaml:"wire_mode,omitempty"`
	MaxTokens   int    `koanf:"max_tokens" yaml:"max_tokens,omitempty"`
	SecretScope string `koanf:"secret_scope" yaml:"secret_scope,omitempty"`
}

// TelegramConfig enables the official starter telegram/ embedded MCP server.
// The Bot token lives exclusively in secret.db under SecretScope (default "telegram").
type TelegramConfig struct {
	Enabled        bool    `koanf:"enabled" yaml:"enabled"`
	AllowedChatIDs []int64 `koanf:"allowed_chat_ids" yaml:"allowed_chat_ids,omitempty"`
	APIBaseURL     string  `koanf:"api_base_url" yaml:"api_base_url,omitempty"`
	SecretScope    string  `koanf:"secret_scope" yaml:"secret_scope,omitempty"`
}

// IRCConfig 启用内嵌 irc/ MCP 开发通道。hbot 只作为客户端连接外部 IRC 服务器。
// 服务器密码或 SASL 密码只存放在 secret.db 的 SecretScope 下（默认 "irc"）。
type IRCConfig struct {
	// Enabled 为 true 时连接 IRC 并把私聊注入同一个 bot。
	Enabled bool `koanf:"enabled" yaml:"enabled"`
	// Addr 是 IRC 服务器地址，例如 127.0.0.1:6667。
	Addr string `koanf:"addr" yaml:"addr,omitempty"`
	// Nick 是 bot 在 IRC 上使用的昵称。
	Nick string `koanf:"nick" yaml:"nick,omitempty"`
	// TLS 为 true 时使用 TLS 连接。
	TLS bool `koanf:"tls" yaml:"tls,omitempty"`
	// SecretScope 是 secret.db 中的密码条目名；空则默认 "irc"。
	SecretScope string `koanf:"secret_scope" yaml:"secret_scope,omitempty"`
}

// EndpointConfig configures one external standard MCP endpoint.
type EndpointConfig struct {
	ID          string   `koanf:"id" yaml:"id"`
	Kind        string   `koanf:"kind" yaml:"kind"`
	URL         string   `koanf:"url" yaml:"url,omitempty"`
	Command     string   `koanf:"command" yaml:"command,omitempty"`
	Args        []string `koanf:"args" yaml:"args,omitempty"`
	SecretScope string   `koanf:"secret_scope" yaml:"secret_scope,omitempty"`
	AuthHeader  string   `koanf:"auth_header" yaml:"auth_header,omitempty"`
}

// BotConfigDir 返回 home_dir 下的独立 Bot 定义目录。
func BotConfigDir(homeDir string) string {
	return filepath.Join(homeDir, BotConfigDirName)
}

// BotConfigPath 返回某个 bot_id 的定义文件路径。
func BotConfigPath(homeDir, botID string) string {
	return filepath.Join(BotConfigDir(homeDir), botID+".yaml")
}

// attachBotConfigs 合并 bot.d 与旧版 config.yaml 中的 bots 列表。
//
// 单个 Bot 定义损坏时只记入 BotErrors，不让 Load 失败。同名时 bot.d 优先。
// bot.d 存在但无法读取时返回错误，避免把全部文件型 Bot 静默丢掉。
func (c *Config) attachBotConfigs(legacy []BotConfig) error {
	c.Bots = nil
	c.BotErrors = make(map[string]string)
	seen := make(map[string]struct{})

	items, err := readBotConfigDir(c.HomeDir)
	if err != nil {
		return err
	}
	for _, item := range items {
		seen[item.id] = struct{}{}
		if item.err != nil {
			c.BotErrors[item.id] = item.err.Error()
			continue
		}
		c.Bots = append(c.Bots, item.cfg)
	}
	for i := range legacy {
		bc := legacy[i]
		id := strings.TrimSpace(bc.ID)
		if id == "" {
			id = fmt.Sprintf("legacy-%d", i)
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		if err := ValidateBot(&bc); err != nil {
			c.BotErrors[id] = err.Error()
			continue
		}
		c.Bots = append(c.Bots, bc)
	}
	sort.Slice(c.Bots, func(i, j int) bool { return c.Bots[i].ID < c.Bots[j].ID })
	return nil
}

type botFileResult struct {
	id  string
	cfg BotConfig
	err error
}

// readBotConfigDir 读取 bot.d 下每个 yaml 文件。
//
// 目录不存在时返回空列表。其他读取错误会返回，避免把已配置 Bot 当成不存在。
func readBotConfigDir(homeDir string) ([]botFileResult, error) {
	dir := BotConfigDir(homeDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("config: read %s: %w", dir, err)
	}
	var out []botFileResult
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		id := strings.TrimSuffix(name, ".yaml")
		item := botFileResult{id: id}
		if err := validBotID(id); err != nil {
			item.err = err
			out = append(out, item)
			continue
		}
		cfg, err := loadBotFile(filepath.Join(dir, name), id)
		item.cfg = cfg
		item.err = err
		out = append(out, item)
	}
	return out, nil
}

func loadBotFile(path, expectID string) (BotConfig, error) {
	k := koanf.New(".")
	if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
		return BotConfig{}, fmt.Errorf("config: parse bot file %s: %w", path, err)
	}
	var bc BotConfig
	if err := k.Unmarshal("", &bc); err != nil {
		return BotConfig{}, fmt.Errorf("config: unmarshal bot file %s: %w", path, err)
	}
	if strings.TrimSpace(bc.ID) == "" {
		bc.ID = expectID
	}
	if strings.TrimSpace(bc.ID) != expectID {
		return BotConfig{}, fmt.Errorf("config: bot file %s id %q does not match filename", path, bc.ID)
	}
	if err := ValidateBot(&bc); err != nil {
		return BotConfig{}, err
	}
	return bc, nil
}

func validateLLM(label string, llm *LLMConfig) error {
	switch strings.ToLower(strings.TrimSpace(llm.Provider)) {
	case "openai", "anthropic":
	default:
		return fmt.Errorf("config: %s.provider must be openai or anthropic, got %q", label, llm.Provider)
	}
	if strings.TrimSpace(llm.Model) == "" {
		return fmt.Errorf("config: %s.model is required", label)
	}
	if strings.TrimSpace(llm.SecretScope) == "" {
		llm.SecretScope = "llm"
	}
	return nil
}

func validBotID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("config: bot id is required")
	}
	if strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return fmt.Errorf("config: invalid bot id %q", id)
	}
	return nil
}

// ValidateBotID 校验 bot_id 能否安全用作 bot.d 文件名。
func ValidateBotID(id string) error {
	return validBotID(id)
}

// ValidateBot 校验单个 Bot 定义并填入安全默认值。
func ValidateBot(b *BotConfig) error {
	b.ID = strings.TrimSpace(b.ID)
	if err := validBotID(b.ID); err != nil {
		return err
	}
	if b.MaxSteps <= 0 {
		b.MaxSteps = 32
	}
	if b.PollInterval != "" {
		if _, err := time.ParseDuration(b.PollInterval); err != nil {
			return fmt.Errorf("config: bots[%s].poll_interval: %w", b.ID, err)
		}
	}
	if err := validateLLM(fmt.Sprintf("bots[%s].llm", b.ID), &b.LLM); err != nil {
		return err
	}
	if strings.TrimSpace(b.Telegram.SecretScope) == "" {
		b.Telegram.SecretScope = "telegram"
	}
	if strings.TrimSpace(b.IRC.SecretScope) == "" {
		b.IRC.SecretScope = "irc"
	}
	if b.IRC.Enabled {
		if strings.TrimSpace(b.IRC.Addr) == "" {
			return fmt.Errorf("config: bots[%s].irc.addr is required", b.ID)
		}
		if strings.TrimSpace(b.IRC.Nick) == "" {
			return fmt.Errorf("config: bots[%s].irc.nick is required", b.ID)
		}
	}
	for j := range b.Endpoints {
		ep := &b.Endpoints[j]
		ep.ID = strings.TrimSpace(ep.ID)
		if ep.ID == "" {
			return fmt.Errorf("config: bots[%s].endpoints[%d].id is required", b.ID, j)
		}
		switch ep.Kind {
		case "http":
			if strings.TrimSpace(ep.URL) == "" {
				return fmt.Errorf("config: bots[%s].endpoints[%s].url is required", b.ID, ep.ID)
			}
		case "stdio":
			if strings.TrimSpace(ep.Command) == "" {
				return fmt.Errorf("config: bots[%s].endpoints[%s].command is required", b.ID, ep.ID)
			}
		default:
			return fmt.Errorf("config: bots[%s].endpoints[%s].kind must be http or stdio", b.ID, ep.ID)
		}
	}
	return nil
}

// ParseBotYAML 解析一份 Bot 定义并校验。expectID 非空时必须与定义中的 id 一致。
//
// 解析复用 bot.d 文件加载，接受带引号的数字等宽松写法。校验失败不会写入 bot.d。
func ParseBotYAML(raw []byte, expectID string) (BotConfig, error) {
	f, err := os.CreateTemp("", "hbot-bot-*.yaml")
	if err != nil {
		return BotConfig{}, fmt.Errorf("config: create temp parse file: %w", err)
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return BotConfig{}, fmt.Errorf("config: write temp parse file: %w", err)
	}
	if err := f.Close(); err != nil {
		return BotConfig{}, fmt.Errorf("config: close temp parse file: %w", err)
	}
	return loadBotFile(name, strings.TrimSpace(expectID))
}

// WriteBotConfig 把单个 Bot 定义原子写入 bot.d/<bot_id>.yaml。
//
// 先写同目录临时文件再 rename，避免写到一半留下损坏定义。
func WriteBotConfig(homeDir string, bc BotConfig) error {
	if err := ValidateBot(&bc); err != nil {
		return err
	}
	dir := BotConfigDir(homeDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: create bot.d: %w", err)
	}
	raw, err := yamlv3.Marshal(&bc)
	if err != nil {
		return fmt.Errorf("config: marshal bot %q: %w", bc.ID, err)
	}
	path := BotConfigPath(homeDir, bc.ID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("config: write temp bot file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("config: rename bot file %s: %w", path, err)
	}
	return nil
}

// DeleteBotConfigFile 删除 bot.d/<bot_id>.yaml。文件不存在时返回成功。
func DeleteBotConfigFile(homeDir, botID string) error {
	if err := validBotID(botID); err != nil {
		return err
	}
	path := BotConfigPath(homeDir, botID)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("config: delete %s: %w", path, err)
	}
	return nil
}
