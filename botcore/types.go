package botcore

import (
	"net/http"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	mcpclient "github.com/SongZihuan/hbot/botcore/internal/mcp"
)

// Re-exported public types matching botgate's single-root-package convention.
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

// EndpointConfig describes one external or embedded MCP endpoint.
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

// LLMConfig configures the built-in LLM communication adapter.
type LLMConfig struct {
	Provider     string
	Model        string
	BaseURL      string
	WireMode     string
	MaxTokens    int
	AuthInjector HTTPAuthInjector
	HTTPClient   *http.Client
}

// Re-export sentinel errors.
var (
	ErrNotFound       = core.ErrNotFound
	ErrInvalidConfig  = core.ErrInvalidConfig
	ErrBudgetExceeded = core.ErrBudgetExceeded
	ErrUnsupported    = core.ErrUnsupported
	ErrClosed         = core.ErrClosed
)

func defaultTurnTimeout() time.Duration { return 5 * time.Minute }
