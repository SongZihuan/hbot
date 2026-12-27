package core

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/contract"
)

// EngineConfig configures the core reasoning engine (Think -> Tool Call -> Observe).
type EngineConfig struct {
	BotID        string
	SystemPrompt string
	MaxSteps     int
	MaxTokens    int
	HistoryLimit int
	TurnTimeout  time.Duration
}

// EngineDeps groups the driven ports and configuration injected into Engine.
type EngineDeps struct {
	Config EngineConfig
	Model  contract.Model
	Memory contract.MemoryStore
	Hub    MCPHub
	Logger *slog.Logger
}

// Engine is the core single-bot runtime engine. It depends strictly on abstract
// ports (contract.Model, contract.MemoryStore, MCPHub) and never imports peer
// internal implementation packages.
type Engine struct {
	cfg    EngineConfig
	model  contract.Model
	memory contract.MemoryStore
	hub    MCPHub
	logger *slog.Logger
}

// NewEngine constructs a core Engine from its injected ports.
func NewEngine(deps EngineDeps) *Engine {
	cfg := deps.Config
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = 12
	}
	if cfg.HistoryLimit <= 0 {
		cfg.HistoryLimit = 30
	}
	if cfg.TurnTimeout <= 0 {
		cfg.TurnTimeout = 5 * time.Minute
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Engine{
		cfg:    cfg,
		model:  deps.Model,
		memory: deps.Memory,
		hub:    deps.Hub,
		logger: logger,
	}
}

// Run consumes incoming events from the MCP hub and dispatches them serially
// until ctx is cancelled.
func (e *Engine) Run(ctx context.Context) error {
	if e.hub == nil {
		<-ctx.Done()
		return nil
	}
	events := e.hub.Events()
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-events:
			if err := e.HandleEvent(ctx, ev); err != nil && ctx.Err() == nil {
				e.logger.Error("core: handle event failed",
					"bot_id", e.cfg.BotID,
					"endpoint", ev.EndpointID,
					"event_id", ev.EventID,
					"err", err,
				)
			}
		}
	}
}

// ListTools returns all currently discovered qualified MCP tool specs.
func (e *Engine) ListTools() []contract.ToolSpec {
	if e.hub == nil {
		return nil
	}
	return e.hub.ListTools()
}

// HandleEvent runs one complete wakeup turn and persists state before returning to sleep.
func (e *Engine) HandleEvent(ctx context.Context, ev IncomingEvent) error {
	if ev.SessionID == "" {
		ev.SessionID = ev.EndpointID
		if ev.SessionID == "" {
			ev.SessionID = "default"
		}
	}
	if e.memory != nil && ev.EventID != "" {
		newly, err := e.memory.MarkEventSeen(ctx, ev.EndpointID, ev.EventID)
		if err != nil {
			return fmt.Errorf("core: dedup event: %w", err)
		}
		if !newly {
			e.logger.Debug("core: skipping duplicate event", "endpoint", ev.EndpointID, "event_id", ev.EventID)
			return nil
		}
	}

	turnCtx, cancel := context.WithTimeout(ctx, e.cfg.TurnTimeout)
	defer cancel()

	var messages []contract.Message
	var cp *contract.Checkpoint
	systemPrompt := e.cfg.SystemPrompt

	if e.memory != nil {
		var err error
		cp, err = e.memory.LoadCheckpoint(turnCtx, ev.SessionID)
		if err != nil {
			return fmt.Errorf("core: load checkpoint: %w", err)
		}
		if cp != nil && cp.Summary != "" {
			systemPrompt = strings.TrimSpace(systemPrompt + "\n\nSession summary:\n" + cp.Summary)
		}
		if hits, err := e.memory.SearchMemory(turnCtx, ev.Text, 5); err == nil && len(hits) > 0 {
			var b strings.Builder
			b.WriteString(systemPrompt)
			b.WriteString("\n\nRelevant long-term memory:\n")
			for _, h := range hits {
				b.WriteString("- ")
				b.WriteString(h.Title)
				b.WriteString(": ")
				b.WriteString(h.Content)
				b.WriteByte('\n')
			}
			systemPrompt = strings.TrimSpace(b.String())
		}
		messages, err = e.memory.ListMessages(turnCtx, ev.SessionID, e.cfg.HistoryLimit)
		if err != nil {
			return fmt.Errorf("core: list messages: %w", err)
		}
	}

	userMsg := contract.Message{
		Role:      contract.RoleUser,
		Content:   formatEventMessage(ev),
		CreatedAt: ev.Timestamp,
	}
	if userMsg.CreatedAt.IsZero() {
		userMsg.CreatedAt = time.Now().UTC()
	}
	messages = append(messages, userMsg)
	if e.memory != nil {
		if err := e.memory.AppendMessage(turnCtx, ev.SessionID, userMsg); err != nil {
			return fmt.Errorf("core: append user message: %w", err)
		}
	}

	e.logger.Info("core: wakeup received",
		"endpoint", ev.EndpointID,
		"event", ev.EventName,
		"event_id", ev.EventID,
		"session", ev.SessionID,
	)

	budget := NewBudgetTracker(Budget{
		MaxSteps:  e.cfg.MaxSteps,
		MaxTokens: e.cfg.MaxTokens,
		Timeout:   e.cfg.TurnTimeout,
	})

	var finalSummary string
	for {
		if err := budget.CheckStep(turnCtx); err != nil {
			return err
		}
		var tools []contract.ToolSpec
		if e.hub != nil {
			tools = e.hub.ListTools()
		}
		stepStart := time.Now()
		resp, err := e.model.Generate(turnCtx, contract.ModelRequest{
			System:    systemPrompt,
			Messages:  messages,
			Tools:     tools,
			MaxTokens: 0,
		})
		if err != nil {
			return fmt.Errorf("core: model generate: %w", err)
		}
		totalTokens := resp.Usage.TotalTokens
		if totalTokens == 0 {
			totalTokens = resp.Usage.InputTokens + resp.Usage.OutputTokens
		}
		e.logger.Info("core: model step completed",
			"session", ev.SessionID,
			"step", budget.Steps(),
			"tool_calls", len(resp.ToolCalls),
			"tokens", totalTokens,
			"duration", time.Since(stepStart).Round(time.Millisecond),
		)
		if err := budget.AddTokens(totalTokens); err != nil {
			return err
		}

		assistantMsg := contract.Message{
			Role:      contract.RoleAssistant,
			Content:   resp.Content,
			ToolCalls: resp.ToolCalls,
			CreatedAt: time.Now().UTC(),
		}
		messages = append(messages, assistantMsg)
		if e.memory != nil {
			if err := e.memory.AppendMessage(turnCtx, ev.SessionID, assistantMsg); err != nil {
				return fmt.Errorf("core: append assistant message: %w", err)
			}
		}

		if len(resp.ToolCalls) == 0 {
			finalSummary = resp.Content
			break
		}

		for _, tc := range resp.ToolCalls {
			tr := contract.ToolResult{
				ToolCallID: tc.ID,
				Name:       tc.Name,
			}
			toolStart := time.Now()
			if e.hub == nil {
				tr.IsError = true
				tr.Content = "no MCP hub configured"
			} else {
				res, err := e.hub.CallTool(turnCtx, tc.Name, tc.Arguments)
				if err != nil {
					tr.IsError = true
					tr.Content = err.Error()
				} else {
					tr.Content = res.Content
					tr.IsError = res.IsError
				}
			}
			e.logger.Info("core: tool call completed",
				"session", ev.SessionID,
				"tool", tc.Name,
				"is_error", tr.IsError,
				"duration", time.Since(toolStart).Round(time.Millisecond),
			)
			toolMsg := contract.Message{
				Role:       contract.RoleTool,
				ToolResult: &tr,
				CreatedAt:  time.Now().UTC(),
			}
			messages = append(messages, toolMsg)
			if e.memory != nil {
				if err := e.memory.AppendMessage(turnCtx, ev.SessionID, toolMsg); err != nil {
					return fmt.Errorf("core: append tool message: %w", err)
				}
			}
		}
	}

	e.logger.Info("core: turn completed",
		"session", ev.SessionID,
		"steps", budget.Steps(),
		"tokens", budget.Tokens(),
	)

	if e.memory != nil {
		stepCount := budget.Steps()
		if cp != nil {
			stepCount += cp.StepCount
		}
		if len(finalSummary) > 512 {
			finalSummary = finalSummary[:512]
		}
		if err := e.memory.SaveCheckpoint(turnCtx, contract.Checkpoint{
			SessionID:   ev.SessionID,
			Summary:     finalSummary,
			LastEventID: ev.EventID,
			StepCount:   stepCount,
			UpdatedAt:   time.Now().UTC(),
		}); err != nil {
			return fmt.Errorf("core: save checkpoint: %w", err)
		}
		if ev.Cursor != "" && ev.EventName != "" {
			if err := e.memory.SaveEventCursor(turnCtx, contract.EventCursor{
				EndpointID: ev.EndpointID,
				EventName:  ev.EventName,
				Cursor:     ev.Cursor,
				UpdatedAt:  time.Now().UTC(),
			}); err != nil {
				return fmt.Errorf("core: save cursor: %w", err)
			}
		}
	}
	return nil
}

func formatEventMessage(ev IncomingEvent) string {
	if len(ev.RawData) > 0 {
		return fmt.Sprintf("[event endpoint=%s name=%s id=%s]\n%s", ev.EndpointID, ev.EventName, ev.EventID, string(ev.RawData))
	}
	return ev.Text
}
