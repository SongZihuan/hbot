package botcore

import (
	"net/http"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	mcpclient "github.com/SongZihuan/hbot/botcore/internal/mcp"
	"github.com/SongZihuan/hbot/contract"
)

// Re-exported public types matching botgate's single-root-package convention.
type (
	IncomingEvent = core.IncomingEvent
	EndpointKind  = mcpclient.EndpointKind
	HookSlot      = contract.HookSlot
	HookSpec      = contract.HookSpec
	RoutineStep   = contract.RoutineStep
	RoutineSpec   = contract.RoutineSpec
	TriageAction  = core.TriageAction
	TriageInput   = core.TriageInput
	EventTriage   = core.EventTriage
)

const (
	EndpointHTTP     = mcpclient.EndpointHTTP
	EndpointStdio    = mcpclient.EndpointStdio
	EndpointEmbedded = mcpclient.EndpointEmbedded

	HookBeforeSystem = contract.HookBeforeSystem
	HookBeforeWake   = contract.HookBeforeWake
	HookBeforeSleep  = contract.HookBeforeSleep

	TriageInterrupt = core.TriageInterrupt
	TriageInject    = core.TriageInject
	TriageNextTurn  = core.TriageNextTurn
	TriagePassive   = core.TriagePassive
	TriageDrop      = core.TriageDrop
)

// NewModelTriage constructs a lightweight model-backed EventTriage dispatcher.
func NewModelTriage(m contract.Model) EventTriage {
	return core.NewModelTriage(m)
}

// EndpointConfig describes one external or embedded MCP endpoint.
type EndpointConfig struct {
	ID           string
	Kind         EndpointKind
	URL          string
	Command      string
	Args         []string
	HTTPClient   *http.Client
	AuthInjector contract.HTTPAuthInjector
	Embedded     contract.EmbeddedMCPServer
}

// LLMConfig configures the built-in LLM communication adapter.
type LLMConfig struct {
	Provider     string
	Model        string
	BaseURL      string
	WireMode     string
	MaxTokens    int
	AuthInjector contract.HTTPAuthInjector
	HTTPClient   *http.Client
}

// Re-export sentinel errors.
var (
	ErrNotFound       = contract.ErrNotFound
	ErrInvalidConfig  = contract.ErrInvalidConfig
	ErrBudgetExceeded = contract.ErrBudgetExceeded
	ErrUnsupported    = contract.ErrUnsupported
	ErrClosed         = contract.ErrClosed
)

func defaultTurnTimeout() time.Duration { return 5 * time.Minute }
