package botcore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
)

// ErrInvalidConfig 表示配置缺少必填项或取值不符合约束。
var ErrInvalidConfig = errors.New("botcore: invalid config")

// BackgroundTimeoutUnlimited 表示后台任务不设超时上限，直至完成或被模型取消。
const BackgroundTimeoutUnlimited time.Duration = -1

// ToolTimeoutPolicy 声明工具前后台超时策略。
//
// 约束规则与 common/llm 的 ToolTimeoutPolicy 一致：前台超时必须 >= 0；
// 后台超时必须 >= 0 或等于 [BackgroundTimeoutUnlimited]（-1）；两者不能同时为 0；默认值不能超过上限。
type ToolTimeoutPolicy struct {
	// DefaultForeground 是未覆盖时的默认前台等待时长；0 表示立即转后台。
	DefaultForeground time.Duration `json:"default_foreground"`
	// MaxForeground 是允许模型覆盖的前台超时上限。
	MaxForeground time.Duration `json:"max_foreground"`
	// DefaultBackground 是未覆盖时的默认后台运行时长；0 表示禁止转后台，-1 表示不限时。
	DefaultBackground time.Duration `json:"default_background"`
	// MaxBackground 是允许模型覆盖的后台超时上限；0 表示禁止转后台，-1 表示不限时。
	MaxBackground time.Duration `json:"max_background"`
}

// EmbeddedMCPServer 是可选进程内 MCP 端点的公开接口。
type EmbeddedMCPServer interface {
	Name() string
	ServeStream(ctx context.Context, rw io.ReadWriteCloser) error
}

// HTTPAuthInjector 在 HTTP 传输边界注入凭据，避免密钥进入模型上下文。
type HTTPAuthInjector interface {
	RoundTripper(base http.RoundTripper) http.RoundTripper
}

// EndpointKind 标识 MCP 端点的连接方式。
type EndpointKind string

const (
	// EndpointHTTP 表示通过 HTTP/SSE 连接的 MCP 端点。
	EndpointHTTP EndpointKind = "http"
	// EndpointStdio 表示通过标准输入输出拉起的 MCP 端点。
	EndpointStdio EndpointKind = "stdio"
	// EndpointEmbedded 表示通过进程内字节流挂载的 MCP 端点。
	EndpointEmbedded EndpointKind = "embedded"
)

// EndpointConfig 描述一个外部或嵌入式 MCP 端点。
//
// Kind 决定其余字段哪些必填：
//   - [EndpointHTTP]：必须提供 URL。
//   - [EndpointStdio]：必须提供 Command。
//   - [EndpointEmbedded]：必须提供 Embedded。
type EndpointConfig struct {
	// ID 是端点标识，也是工具限定名前缀。
	ID string
	// Kind 指定 embedded、stdio 或 http 连接方式。
	Kind EndpointKind
	// URL 是 HTTP 端点地址；Kind 为 http 时必填。
	URL string
	// Command 是 stdio 端点命令；Kind 为 stdio 时必填。
	Command string
	// Args 是 stdio 命令参数。
	Args []string
	// EnvFunc 可选，在启动 stdio 子进程时返回额外环境变量（每项形如 `KEY=VALUE`），同名键覆盖继承值。
	EnvFunc func() ([]string, error)
	// HTTPClient 可选，用于 HTTP 端点。
	HTTPClient *http.Client
	// AuthInjector 可选，在 HTTP 传输边界注入凭据。
	AuthInjector HTTPAuthInjector
	// Embedded 是进程内 MCP Server；Kind 为 embedded 时必填。
	Embedded EmbeddedMCPServer
}

// LLMConfig 配置内置模型通信适配器。
type LLMConfig struct {
	// Provider 选择 openai 或 anthropic。
	Provider string
	// Model 是提供方模型名；必填。
	Model string
	// BaseURL 可选，覆盖默认 API 地址。
	BaseURL string
	// WireMode 仅对 openai 有效，可选 chat_completions 或 responses。
	WireMode string
	// MaxTokens 限制单次生成 Token；<=0 时由适配器使用各自默认值。
	MaxTokens int
	// AuthInjector 可选，在 HTTP 传输边界注入凭据。
	AuthInjector HTTPAuthInjector
	// HTTPClient 可选，自定义 HTTP 客户端。
	HTTPClient *http.Client
}

// Config 配置单个嵌入式单一主体 [Instance]。
type Config struct {
	// BotID 标识当前 Bot，并作为轻状态包归属；必填。
	BotID string
	// DataDir 是该 Bot 的轻状态包目录；必填。
	DataDir string
	// SystemPrompt 是宿主侧系统提示。
	SystemPrompt string
	// ActionTimeout 是兼容默认前台超时（及内置工具前台上限）；<=0 时默认 2 分钟。
	//
	// 未显式声明超时策略的外部/MCP 工具默认以 ActionTimeout 作为前台默认与上限，
	// 后台默认 10 分钟、上限 30 分钟（不小于 ActionTimeout）。
	ActionTimeout time.Duration
	// MaxBackgroundJobs 是允许同时运行的后台任务上限；0 时默认 8，负数返回 [ErrInvalidConfig]。
	MaxBackgroundJobs int
	// DefaultToolTimeout 可选；覆盖未声明超时策略的外部/MCP 工具默认值与上限。
	DefaultToolTimeout *ToolTimeoutPolicy
	// TimelineLimit 是组装上下文时读取的活跃时间线条数；<=0 时默认 40。
	TimelineLimit int
	// CompactThreshold 是触发滚动压缩的活跃时间线条数；<=0 时默认 50。
	CompactThreshold int
	// PollInterval 是 MCP 事件 poll 空结果后的等待间隔；<=0 时默认 2 秒。
	PollInterval time.Duration
	// PollWaitSec 是单次 events/poll 的长轮询等待秒数；<=0 时默认 10。
	PollWaitSec int
	// MaxToolOutputBytes 截断单次工具输出；<=0 时默认 16384。
	MaxToolOutputBytes int
	// LLM 配置主推理模型。
	LLM LLMConfig
	// EventLogDisabled 关闭结构化运行事件日志；默认 false，即默认开启。
	EventLogDisabled bool
	// EventLogRetainDays 是事件日志保留天数。
	//
	// 取值语义：
	//   - 0：使用默认 30 天。
	//   - 正数：保留最近 N 个日历日（含当天），更早的 JSONL 在启动与跨日切换时删除。
	//   - 负数：永久保留，不做过期清理。
	EventLogRetainDays int
	// EventLogSecrets 是写入事件日志前要替换成占位符的已知密钥值。
	//
	// 由宿主从凭据库填入；这些值本身不会写入事件文件。
	EventLogSecrets []string
	// EventLogSecretsFunc 可选，在写入每条事件时动态返回当前已知密钥值，避免运行中轮换密钥后漏脱敏。
	EventLogSecretsFunc func() []string
}

// Validate 检查必填字段并填充默认值。
//
// BotID 或 DataDir 为空时返回 [ErrInvalidConfig]；其余数值字段在 <=0 时写入安全默认值。
// [Config.EventLogRetainDays] 仅在等于 0 时写成默认 30；负数表示永久保留。
func (c *Config) Validate() error {
	if strings.TrimSpace(c.BotID) == "" {
		return fmt.Errorf("%w: bot ID is required", ErrInvalidConfig)
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return fmt.Errorf("%w: data dir is required", ErrInvalidConfig)
	}
	if c.TimelineLimit <= 0 {
		c.TimelineLimit = 40
	}
	if c.CompactThreshold <= 0 {
		c.CompactThreshold = 50
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 2 * time.Second
	}
	if c.PollWaitSec <= 0 {
		c.PollWaitSec = 10
	}
	if c.MaxToolOutputBytes <= 0 {
		c.MaxToolOutputBytes = 16384
	}
	if c.ActionTimeout <= 0 {
		c.ActionTimeout = 2 * time.Minute
	}
	if c.MaxBackgroundJobs < 0 {
		return fmt.Errorf("%w: max background jobs must be >= 0", ErrInvalidConfig)
	}
	if c.MaxBackgroundJobs == 0 {
		c.MaxBackgroundJobs = 8
	}
	if c.DefaultToolTimeout != nil {
		if err := validateToolTimeoutPolicy(*toLLMTimeoutPolicy(c.DefaultToolTimeout)); err != nil {
			return err
		}
	}
	if c.EventLogRetainDays == 0 {
		c.EventLogRetainDays = 30
	}
	return nil
}

// toLLMTimeoutPolicy 把根包 [ToolTimeoutPolicy] 逐字段转换为 [llmcontract.ToolTimeoutPolicy]。
func toLLMTimeoutPolicy(p *ToolTimeoutPolicy) *llmcontract.ToolTimeoutPolicy {
	if p == nil {
		return nil
	}
	return &llmcontract.ToolTimeoutPolicy{
		DefaultForeground: p.DefaultForeground,
		MaxForeground:     p.MaxForeground,
		DefaultBackground: p.DefaultBackground,
		MaxBackground:     p.MaxBackground,
	}
}

// wrapConfigError 将下层契约返回的配置错误包装为根包 [ErrInvalidConfig]，同时保留原始错误链。
//
// 当 err 匹配 [llmcontract.ErrInvalidConfig] 或 [mcpcontract.ErrInvalidConfig]
// 且尚未包装 [ErrInvalidConfig] 时，返回 fmt.Errorf("%w: %w", ErrInvalidConfig, err)；其余错误原样返回。
func wrapConfigError(err error) error {
	if err == nil || errors.Is(err, ErrInvalidConfig) {
		return err
	}
	if errors.Is(err, llmcontract.ErrInvalidConfig) ||
		errors.Is(err, mcpcontract.ErrInvalidConfig) {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return err
}
