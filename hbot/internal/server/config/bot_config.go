package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	yamlv3 "gopkg.in/yaml.v3"
)

// BotConfigDirName 是每个 Bot 独立定义文件所在目录，位于 home_dir 下。
//
// 运行时轻状态仍在 `bots/<bot_id>/`，避免把业务定义和状态包混在一起。
const BotConfigDirName = "bot.d"

// BotConfig 定义单个受管单一主体 Bot 实例的配置。
type BotConfig struct {
	// ID 是 Bot 的唯一标识符，必须与 `bot.d/<id>.yaml` 文件名一致。
	ID string `koanf:"id" yaml:"id"`
	// SystemPrompt 是注入模型上下文的系统提示词。
	SystemPrompt string `koanf:"system_prompt" yaml:"system_prompt,omitempty"`
	// MaxTokens 是兼容顶层配置项的 token 上限预留字段。
	MaxTokens int `koanf:"max_tokens" yaml:"max_tokens,omitempty"`
	// TimelineLimit 是传给 botcore 的时间线最近消息窗口上限。
	TimelineLimit int `koanf:"timeline_limit" yaml:"timeline_limit,omitempty"`
	// CompactThreshold 是触发时间线滚动摘要压缩的阈值。
	CompactThreshold int `koanf:"compact_threshold" yaml:"compact_threshold,omitempty"`
	// PollInterval 是 MCP 事件轮询间隔（Go duration 字符串，如 `2s`）。
	PollInterval string `koanf:"poll_interval" yaml:"poll_interval,omitempty"`
	// LLM 描述模型服务端点与凭据 scope。
	LLM LLMConfig `koanf:"llm" yaml:"llm"`
	// Telegram 配置可选的内嵌 Telegram MCP 通道。
	Telegram TelegramConfig `koanf:"telegram" yaml:"telegram,omitempty"`
	// IRC 配置可选的内嵌 IRC 开发私聊 MCP 通道。
	IRC IRCConfig `koanf:"irc" yaml:"irc,omitempty"`
	// Endpoints 列出挂载到该 Bot 的全部外部标准 MCP 端点。
	Endpoints []EndpointConfig `koanf:"endpoints" yaml:"endpoints,omitempty"`
	// EventLogDisabled 为 true 时关闭结构化运行事件日志；默认 false 保持开启。
	EventLogDisabled bool `koanf:"event_log_disabled" yaml:"event_log_disabled,omitempty"`
	// EventLogRetainDays 指定事件日志 JSONL 文件保留天数；0 表示采用 botcore 默认值 30，负数表示永久保留。
	EventLogRetainDays int `koanf:"event_log_retain_days" yaml:"event_log_retain_days,omitempty"`
}

// LLMConfig 描述 Bot 使用的大模型端点配置。
//
// API 密钥只存放在 `secret.db` 的 SecretScope 条目下，不写入 YAML。
type LLMConfig struct {
	// Provider 是模型提供商标识（openai 或 anthropic）。
	Provider string `koanf:"provider" yaml:"provider"`
	// Model 是目标模型名称。
	Model string `koanf:"model" yaml:"model"`
	// BaseURL 是可选的自定义 API 基础地址。
	BaseURL string `koanf:"base_url" yaml:"base_url,omitempty"`
	// WireMode 指定 OpenAI 兼容协议模式（如 chat_completions）。
	WireMode string `koanf:"wire_mode" yaml:"wire_mode,omitempty"`
	// MaxTokens 指定单次模型响应的最大输出 token 数。
	MaxTokens int `koanf:"max_tokens" yaml:"max_tokens,omitempty"`
	// SecretScope 是 `secret.db` 中的密钥条目名；为空时默认 `llm`。
	SecretScope string `koanf:"secret_scope" yaml:"secret_scope,omitempty"`
}

// TelegramConfig 启用官方起步模块 `telegram` 的内嵌 MCP 服务。
//
// Bot Token 只存放在 `secret.db` 的 SecretScope 下（默认 `telegram`）。
type TelegramConfig struct {
	// Enabled 为 true 时启用 Telegram 通道。
	Enabled bool `koanf:"enabled" yaml:"enabled"`
	// AllowedChatIDs 限制允许与 Bot 交互的 Telegram 会话 ID 列表。
	AllowedChatIDs []int64 `koanf:"allowed_chat_ids" yaml:"allowed_chat_ids,omitempty"`
	// APIBaseURL 是可选的 Telegram Bot API 覆盖地址（常用于代理或测试桩）。
	APIBaseURL string `koanf:"api_base_url" yaml:"api_base_url,omitempty"`
	// SecretScope 是 `secret.db` 中的 Token 条目名；为空时默认 `telegram`。
	SecretScope string `koanf:"secret_scope" yaml:"secret_scope,omitempty"`
}

// IRCConfig 启用内嵌 `irc` MCP 开发通道。hbot 只作为客户端连接外部 IRC 服务器。
//
// 服务器密码或 SASL 密码只存放在 `secret.db` 的 SecretScope 下（默认 `irc`）。
type IRCConfig struct {
	// Enabled 为 true 时连接 IRC 并把私聊注入同一个 Bot。
	Enabled bool `koanf:"enabled" yaml:"enabled"`
	// Addr 是 IRC 服务器地址，例如 `127.0.0.1:6667`。
	Addr string `koanf:"addr" yaml:"addr,omitempty"`
	// Nick 是 Bot 在 IRC 上使用的昵称。
	Nick string `koanf:"nick" yaml:"nick,omitempty"`
	// TLS 为 true 时使用 TLS 连接。
	TLS bool `koanf:"tls" yaml:"tls,omitempty"`
	// SecretScope 是 `secret.db` 中的密码条目名；空则默认 `irc`。
	SecretScope string `koanf:"secret_scope" yaml:"secret_scope,omitempty"`
}

// EndpointConfig 配置单个外部标准 MCP 端点。
type EndpointConfig struct {
	// ID 是端点在当前 Bot 内的唯一标识。
	ID string `koanf:"id" yaml:"id"`
	// Kind 指定传输类型，必须为 `http` 或 `stdio`。
	Kind string `koanf:"kind" yaml:"kind"`
	// URL 是 `http` 类型端点的服务地址。
	URL string `koanf:"url" yaml:"url,omitempty"`
	// Command 是 `stdio` 类型端点启动子进程的可执行命令。
	Command string `koanf:"command" yaml:"command,omitempty"`
	// Args 是传给 `stdio` 子进程的命令行参数。
	Args []string `koanf:"args" yaml:"args,omitempty"`
	// SecretScope 是可选的凭据条目名，用于在 HTTP 请求边界注入鉴权头。
	SecretScope string `koanf:"secret_scope" yaml:"secret_scope,omitempty"`
	// AuthHeader 指定注入凭据时使用的 HTTP 请求头名称。
	AuthHeader string `koanf:"auth_header" yaml:"auth_header,omitempty"`
}

// BotConfigDir 返回 homeDir 下的独立 Bot 定义目录。
func BotConfigDir(homeDir string) string {
	return filepath.Join(homeDir, BotConfigDirName)
}

// BotConfigPath 返回指定 botID 的定义文件路径。
func BotConfigPath(homeDir, botID string) string {
	return filepath.Join(BotConfigDir(homeDir), botID+".yaml")
}

// attachBotConfigs 从 `bot.d/` 加载全部独立 Bot 定义。
//
// 单个 Bot 定义损坏时只记入 BotErrors，不让 [Load] 失败。
// `bot.d/` 存在但无法读取时返回错误，避免把全部文件型 Bot 静默丢掉。
func (c *Config) attachBotConfigs() error {
	c.Bots = nil
	c.BotErrors = make(map[string]string)

	items, err := readBotConfigDir(c.HomeDir)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.err != nil {
			c.BotErrors[item.id] = item.err.Error()
			continue
		}
		c.Bots = append(c.Bots, item.cfg)
	}
	sort.Slice(c.Bots, func(i, j int) bool { return c.Bots[i].ID < c.Bots[j].ID })
	return nil
}

// botFileResult 保存单个 `bot.d/*.yaml` 文件的解析结果或错误。
type botFileResult struct {
	// id 是从文件名推导出的 bot_id。
	id string
	// cfg 是成功加载并校验后的 Bot 定义。
	cfg BotConfig
	// err 是加载或校验失败时的错误；成功时为 nil。
	err error
}

// readBotConfigDir 读取 `bot.d/` 下每个 `.yaml` 文件。
//
// 目录不存在时返回空列表；其他读取错误会返回，避免把已配置 Bot 当成不存在。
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

// loadBotFile 加载单个 Bot YAML 文件，确认其 ID 与 expectID 一致并执行校验。
func loadBotFile(path, expectID string) (BotConfig, error) {
	k := koanf.New(".")
	if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
		return BotConfig{}, fmt.Errorf("config: parse bot file %s: %w", path, err)
	}
	var bc BotConfig
	// 禁用弱类型转换并要求所有键都映射到字段：字符串数字和未知字段（如已删除的
	// max_steps）都必须报错，不能静默接受或忽略。
	if err := k.UnmarshalWithConf("", &bc, koanf.UnmarshalConf{
		DecoderConfig: &mapstructure.DecoderConfig{
			WeaklyTypedInput: false,
			ErrorUnused:      true,
		},
	}); err != nil {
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

// ParseBotYAML 解析一份 Bot 定义并校验；expectID 非空时必须与定义中的 ID 一致。
//
// 解析复用 `bot.d/` 文件加载，数字字段必须是 YAML 数字类型，未知字段会报错。校验失败不会写入 `bot.d/`。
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

// WriteBotConfig 把单个 Bot 定义原子写入 `bot.d/<bot_id>.yaml`。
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

// DeleteBotConfigFile 删除 `bot.d/<bot_id>.yaml`；文件不存在时返回成功。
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

// MarshalBotYAML 把 Bot 定义编码为 YAML，供远程 get 接口返回。
func MarshalBotYAML(bc BotConfig) ([]byte, error) {
	raw, err := yamlv3.Marshal(&bc)
	if err != nil {
		return nil, fmt.Errorf("config: marshal bot %q: %w", bc.ID, err)
	}
	return raw, nil
}
