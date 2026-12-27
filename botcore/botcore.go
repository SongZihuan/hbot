package botcore

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	"github.com/SongZihuan/hbot/botcore/internal/llm"
	mcpclient "github.com/SongZihuan/hbot/botcore/internal/mcp"
	"github.com/SongZihuan/hbot/botcore/internal/memory"
	"github.com/SongZihuan/hbot/contract"
)

// Instance is a single self-contained single-mind Bot microkernel runtime.
type Instance struct {
	cfg     Config
	logger  *slog.Logger
	memory  contract.MemoryStore
	ownMem  bool
	hub     *mcpclient.Hub
	engine  *core.Engine
	mu      sync.Mutex
	started bool
	closed  bool
}

// New constructs a botcore Instance with built-in memory, MCP hub, and single-mind core Engine.
func New(cfg Config, opts ...Option) (*Instance, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	var o options
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	logger := o.logger
	if logger == nil {
		logger = slog.Default()
	}

	mem := o.memory
	ownMem := false
	if mem == nil {
		opened, err := memory.Open(cfg.BotID, cfg.DataDir)
		if err != nil {
			return nil, err
		}
		mem = opened
		ownMem = true
	}

	model := o.model
	if model == nil {
		built, err := llm.NewModel(llm.Config{
			Provider:     cfg.LLM.Provider,
			Model:        cfg.LLM.Model,
			BaseURL:      cfg.LLM.BaseURL,
			WireMode:     cfg.LLM.WireMode,
			MaxTokens:    cfg.LLM.MaxTokens,
			AuthInjector: cfg.LLM.AuthInjector,
			HTTPClient:   cfg.LLM.HTTPClient,
		})
		if err != nil {
			if ownMem {
				_ = mem.Close()
			}
			return nil, err
		}
		model = built
	}

	triage := o.triage
	if triage == nil && cfg.TriageLLM != nil {
		triageModel, err := llm.NewModel(llm.Config{
			Provider:     cfg.TriageLLM.Provider,
			Model:        cfg.TriageLLM.Model,
			BaseURL:      cfg.TriageLLM.BaseURL,
			WireMode:     cfg.TriageLLM.WireMode,
			MaxTokens:    cfg.TriageLLM.MaxTokens,
			AuthInjector: cfg.TriageLLM.AuthInjector,
			HTTPClient:   cfg.TriageLLM.HTTPClient,
		})
		if err != nil {
			if ownMem {
				_ = mem.Close()
			}
			return nil, fmt.Errorf("botcore: init triage llm: %w", err)
		}
		triage = core.NewModelTriage(triageModel)
	}

	epConfigs := make([]mcpclient.EndpointConfig, 0, len(o.endpoints))
	for _, ep := range o.endpoints {
		epConfigs = append(epConfigs, mcpclient.EndpointConfig{
			ID:           ep.ID,
			Kind:         ep.Kind,
			URL:          ep.URL,
			Command:      ep.Command,
			Args:         ep.Args,
			HTTPClient:   ep.HTTPClient,
			AuthInjector: ep.AuthInjector,
			Embedded:     ep.Embedded,
		})
	}

	hub := mcpclient.NewHub(epConfigs, mcpclient.HubOptions{
		Memory:       mem,
		PollInterval: cfg.PollInterval,
		PollWaitSec:  cfg.PollWaitSec,
		Logger:       logger,
	})

	engine := core.NewEngine(core.EngineDeps{
		Config: core.EngineConfig{
			BotID:              cfg.BotID,
			SystemPrompt:       cfg.SystemPrompt,
			MaxSteps:           cfg.MaxSteps,
			MaxTokens:          cfg.MaxTokens,
			TimelineLimit:      cfg.TimelineLimit,
			CompactThreshold:   cfg.CompactThreshold,
			TurnTimeout:        cfg.TurnTimeout,
			MaxToolOutputBytes: cfg.MaxToolOutputBytes,
			MaxInboxAttempts:   cfg.MaxInboxAttempts,
			MaxSleepRejects:    cfg.MaxSleepRejects,
			InterruptGrace:     cfg.InterruptGrace,
			PassiveMaxBatch:    cfg.PassiveMaxBatch,
			PassiveMaxWait:     cfg.PassiveMaxWait,
			DisableSelfMount:   cfg.DisableSelfMount,
			DefaultHooks:       cfg.DefaultHooks,
			DefaultRoutines:    cfg.DefaultRoutines,
		},
		Model:  model,
		Memory: mem,
		Hub:    hub,
		Triage: triage,
		Logger: logger,
	})

	return &Instance{
		cfg:    cfg,
		logger: logger,
		memory: mem,
		ownMem: ownMem,
		hub:    hub,
		engine: engine,
	}, nil
}

// Start initializes MCP connections and starts background event watchers without blocking.
func (i *Instance) Start(ctx context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		return ErrClosed
	}
	if i.started {
		return nil
	}
	if err := i.hub.Start(ctx); err != nil {
		return err
	}
	i.started = true
	return nil
}

// Run starts MCP endpoints and runs the Actor event/work dual-loop until ctx is cancelled.
func (i *Instance) Run(ctx context.Context) error {
	if err := i.Start(ctx); err != nil {
		return err
	}
	return i.engine.Run(ctx)
}

// HandleEvent runs one synchronous wake cycle for ev.
func (i *Instance) HandleEvent(ctx context.Context, ev IncomingEvent) error {
	i.mu.Lock()
	closed := i.closed
	i.mu.Unlock()
	if closed {
		return ErrClosed
	}
	return i.engine.HandleEvent(ctx, ev)
}

// ListTools returns all exposed tool specs (MCP tools, kernel meta-tools, and routines).
func (i *Instance) ListTools() []contract.ToolSpec {
	return i.engine.ListTools()
}

// ListHooks returns persisted lifecycle hooks for slot (or all slots if empty).
func (i *Instance) ListHooks(ctx context.Context, slot HookSlot) ([]HookSpec, error) {
	return i.engine.ListHooks(ctx, slot)
}

// DeleteHook removes a persisted lifecycle hook by ID.
func (i *Instance) DeleteHook(ctx context.Context, id string) error {
	return i.engine.DeleteHook(ctx, id)
}

// ListSavedHooks opens a bot's state bundle offline and lists persisted lifecycle hooks.
func ListSavedHooks(ctx context.Context, botID, dataDir string) ([]HookSpec, error) {
	mem, err := memory.Open(botID, dataDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = mem.Close() }()
	return mem.ListHooks(ctx, "")
}

// DeleteSavedHook opens a bot's state bundle offline and removes a hook by ID.
func DeleteSavedHook(ctx context.Context, botID, dataDir, hookID string) error {
	mem, err := memory.Open(botID, dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = mem.Close() }()
	return mem.DeleteHook(ctx, hookID)
}

// Close shuts down MCP sessions and closes owned memory storage.
func (i *Instance) Close() error {
	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return nil
	}
	i.closed = true
	i.mu.Unlock()

	var firstErr error
	if err := i.hub.Close(); err != nil {
		firstErr = fmt.Errorf("botcore: close hub: %w", err)
	}
	if i.ownMem && i.memory != nil {
		if err := i.memory.Close(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("botcore: close memory: %w", err)
		}
	}
	return firstErr
}
