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
	EndpointHTTP     = mcpclient.EndpointHTTP
	EndpointStdio    = mcpclient.EndpointStdio
	EndpointEmbedded = mcpclient.EndpointEmbedded

	HookBeforeSystem = core.HookBeforeSystem
	HookBeforeWake   = core.HookBeforeWake
	HookBeforeSleep  = core.HookBeforeSleep

	TriageInterrupt = core.TriageInterrupt
	TriageInject    = core.TriageInject
	TriageNextTurn  = core.TriageNextTurn
	TriagePassive   = core.TriagePassive
	TriageDrop      = core.TriageDrop
)

// EndpointConfig 描述一个外部或嵌入式 MCP 端点。
type EndpointConfig struct {
	ID           string
	Kind         EndpointKind
	URL          string
	Command      string
	Args         []string
	HTTPClient   *http.Client
	AuthInjector HTTPAuthInjector
	Embedded     EmbeddedMCPServer
}

// LLMConfig 配置内置模型通信适配器。
type LLMConfig struct {
	Provider     string
	Model        string
	BaseURL      string
	WireMode     string
	MaxTokens    int
	AuthInjector HTTPAuthInjector
	HTTPClient   *http.Client
}

// 重新导出的哨兵错误。
var (
	ErrNotFound       = core.ErrNotFound
	ErrInvalidConfig  = core.ErrInvalidConfig
	ErrBudgetExceeded = core.ErrBudgetExceeded
	ErrUnsupported    = core.ErrUnsupported
	ErrClosed         = core.ErrClosed
)

func defaultTurnTimeout() time.Duration { return 5 * time.Minute }
