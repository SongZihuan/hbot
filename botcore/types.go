package botcore

import (
	"net/http"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	mcpclient "github.com/SongZihuan/hbot/botcore/internal/mcp"
)

// 按单根包约定重新导出的公开类型。
type (
	EmbeddedMCPServer = core.EmbeddedMCPServer
	HTTPAuthInjector  = core.HTTPAuthInjector
	ToolSpec          = core.ToolSpec
	IncomingEvent     = core.IncomingEvent
	EndpointKind      = mcpclient.EndpointKind
	HookSlot          = core.HookSlot
	HookSpec          = core.HookSpec
	RoutineStep       = core.RoutineStep
	RoutineSpec       = core.RoutineSpec
	TriageAction      = core.TriageAction
	TriageInput       = core.TriageInput
	EventTriage       = core.EventTriage
)

const (
	// EndpointHTTP 表示通过 HTTP/SSE 连接的 MCP 端点。
	EndpointHTTP = mcpclient.EndpointHTTP
	// EndpointStdio 表示通过标准输入输出拉起的 MCP 端点。
	EndpointStdio = mcpclient.EndpointStdio
	// EndpointEmbedded 表示通过进程内字节流挂载的 MCP 端点。
	EndpointEmbedded = mcpclient.EndpointEmbedded

	// HookBeforeSystem 在组装系统提示前执行，用于注入稳定上下文。
	HookBeforeSystem = core.HookBeforeSystem
	// HookBeforeWake 在唤醒消息写入前执行，用于补充本轮事件相关材料。
	HookBeforeWake = core.HookBeforeWake
	// HookBeforeSleep 在模型试图休眠时执行，返回非空文本即驳回休眠。
	HookBeforeSleep = core.HookBeforeSleep

	// TriageInterrupt 表示紧急打断当前推理或工具调用。
	TriageInterrupt = core.TriageInterrupt
	// TriageInject 表示把事件折叠进当前忙碌轮次的下一步。
	TriageInject = core.TriageInject
	// TriageNextTurn 表示空闲时立即唤醒，忙碌时等本轮结束后再处理。
	TriageNextTurn = core.TriageNextTurn
	// TriagePassive 表示低优先级事件先积压，达到批量或等待上限再唤醒。
	TriagePassive = core.TriagePassive
	// TriageDrop 表示丢弃噪声事件，但仍推进上游 cursor。
	TriageDrop = core.TriageDrop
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
	// Command 是 stdio 端点要拉起的命令；Kind 为 stdio 时必填。
	Command string
	// Args 是 stdio 命令参数。
	Args []string
	// HTTPClient 可选，用于 HTTP 端点；为空时使用默认客户端。
	HTTPClient *http.Client
	// AuthInjector 可选，在 HTTP 传输边界注入凭据。
	AuthInjector HTTPAuthInjector
	// Embedded 是进程内 MCP Server；Kind 为 embedded 时必填。
	Embedded EmbeddedMCPServer
}

// LLMConfig 配置内置模型通信适配器。
//
// Provider 选择 openai 或 anthropic；WireMode 仅对 openai 有效。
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

// 重新导出的哨兵错误。
var (
	ErrNotFound       = core.ErrNotFound
	ErrInvalidConfig  = core.ErrInvalidConfig
	ErrBudgetExceeded = core.ErrBudgetExceeded
	ErrUnsupported    = core.ErrUnsupported
	ErrClosed         = core.ErrClosed
)

// defaultTurnTimeout 返回单次唤醒周期的默认超时，供 [Config.Validate] 在未配置时使用。
func defaultTurnTimeout() time.Duration { return 5 * time.Minute }
