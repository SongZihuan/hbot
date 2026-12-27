package botcore

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/SongZihuan/hbot/botcore/internal/llm"
	"github.com/SongZihuan/hbot/botcore/internal/loop"
	mcpclient "github.com/SongZihuan/hbot/botcore/internal/mcp"
	"github.com/SongZihuan/hbot/botcore/internal/memory"
	"github.com/SongZihuan/hbot/contract"
)

// Instance is a single self-contained Bot microkernel runtime.
type Instance struct {
	cfg      Config
	logger   *slog.Logger
	model    contract.Model
	memory   contract.MemoryStore
	ownMem   bool
	hub      *mcpclient.Hub
	runner   *loop.Runner
	mu       sync.Mutex
	started  bool
	closed   bool
}

// New constructs a botcore Instance with built-in memory, MCP hub, and Harness loop.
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

	runner := loop.NewRunner(loop.Config{
		SystemPrompt: cfg.SystemPrompt,
		MaxSteps:     cfg.MaxSteps,
		MaxTokens:    cfg.MaxTokens,
		HistoryLimit: cfg.HistoryLimit,
		TurnTimeout:  cfg.TurnTimeout,
	}, model, mem, hub, logger)

	return &Instance{
		cfg:    cfg,
		logger: logger,
		model:  model,
		memory: mem,
		ownMem: ownMem,
		hub:    hub,
		runner: runner,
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

// Run starts MCP endpoints and processes incoming events until ctx is cancelled.
func (i *Instance) Run(ctx context.Context) error {
	if err := i.Start(ctx); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-i.hub.Events():
			if err := i.HandleEvent(ctx, ev); err != nil && ctx.Err() == nil {
				i.logger.Error("botcore: handle event failed",
					"bot_id", i.cfg.BotID,
					"endpoint", ev.EndpointID,
					"event_id", ev.EventID,
					"err", err,
				)
			}
		}
	}
}

// HandleEvent runs one reasoning wakeup turn for ev.
func (i *Instance) HandleEvent(ctx context.Context, ev IncomingEvent) error {
	i.mu.Lock()
	closed := i.closed
	i.mu.Unlock()
	if closed {
		return ErrClosed
	}
	return i.runner.HandleEvent(ctx, ev)
}

// ListTools returns all currently discovered qualified MCP tool specs.
func (i *Instance) ListTools() []contract.ToolSpec {
	return i.hub.ListTools()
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
