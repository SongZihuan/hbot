package loop

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	"github.com/SongZihuan/hbot/contract"
)

// Config configures the self-owned agent reasoning loop (Harness).
type Config struct {
	SystemPrompt string
	MaxSteps     int
	MaxTokens    int
	HistoryLimit int
	TurnTimeout  time.Duration
}

// Runner executes Think -> Tool Call -> Observe cycles for incoming events.
type Runner struct {
	cfg    Config
	model  contract.Model
	memory contract.MemoryStore
	hub    core.MCPHub
	logger *slog.Logger
}

// NewRunner constructs a Harness Runner.
func NewRunner(cfg Config, model contract.Model, memory contract.MemoryStore, hub core.MCPHub, logger *slog.Logger) *Runner {
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = 12
	}
	if cfg.HistoryLimit <= 0 {
		cfg.HistoryLimit = 30
	}
	if cfg.TurnTimeout <= 0 {
		cfg.TurnTimeout = 5 * time.Minute
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Runner{
		cfg:    cfg,
		model:  model,
		memory: memory,
		hub:    hub,
		logger: logger,
	}
}

// HandleEvent runs one complete wakeup turn and persists state before returning to sleep.
func (r *Runner) HandleEvent(ctx context.Context, ev core.IncomingEvent) error {
	if ev.SessionID == "" {
		ev.SessionID = ev.EndpointID
		if ev.SessionID == "" {
			ev.SessionID = "default"
		}
	}
	if r.memory != nil && ev.EventID != "" {
		newly, err := r.memory.MarkEventSeen(ctx, ev.EndpointID, ev.EventID)
		if err != nil {
			return fmt.Errorf("loop: dedup event: %w", err)
		}
		if !newly {
			r.logger.Debug("loop: skipping duplicate event", "endpoint", ev.EndpointID, "event_id", ev.EventID)
			return nil
		}
	}

	turnCtx, cancel := context.WithTimeout(ctx, r.cfg.TurnTimeout)
	defer cancel()

	var messages []contract.Message
	var cp *contract.Checkpoint
	systemPrompt := r.cfg.SystemPrompt

	if r.memory != nil {
		var err error
		cp, err = r.memory.LoadCheckpoint(turnCtx, ev.SessionID)
		if err != nil {
			return fmt.Errorf("loop: load checkpoint: %w", err)
		}
		if cp != nil && cp.Summary != "" {
			systemPrompt = strings.TrimSpace(systemPrompt + "\n\nSession summary:\n" + cp.Summary)
		}
		if hits, err := r.memory.SearchMemory(turnCtx, ev.Text, 5); err == nil && len(hits) > 0 {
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
		messages, err = r.memory.ListMessages(turnCtx, ev.SessionID, r.cfg.HistoryLimit)
		if err != nil {
			return fmt.Errorf("loop: list messages: %w", err)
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
	if r.memory != nil {
		if err := r.memory.AppendMessage(turnCtx, ev.SessionID, userMsg); err != nil {
			return fmt.Errorf("loop: append user message: %w", err)
		}
	}

	r.logger.Info("loop: wakeup received",
		"endpoint", ev.EndpointID,
		"event", ev.EventName,
		"event_id", ev.EventID,
		"session", ev.SessionID,
	)

	budget := core.NewBudgetTracker(core.Budget{
		MaxSteps:  r.cfg.MaxSteps,
		MaxTokens: r.cfg.MaxTokens,
		Timeout:   r.cfg.TurnTimeout,
	})

	var finalSummary string
	for {
		if err := budget.CheckStep(turnCtx); err != nil {
			return err
		}
		var tools []contract.ToolSpec
		if r.hub != nil {
			tools = r.hub.ListTools()
		}
		stepStart := time.Now()
		resp, err := r.model.Generate(turnCtx, contract.ModelRequest{
			System:    systemPrompt,
			Messages:  messages,
			Tools:     tools,
			MaxTokens: 0,
		})
		if err != nil {
			return fmt.Errorf("loop: model generate: %w", err)
		}
		totalTokens := resp.Usage.TotalTokens
		if totalTokens == 0 {
			totalTokens = resp.Usage.InputTokens + resp.Usage.OutputTokens
		}
		r.logger.Info("loop: model step completed",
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
		if r.memory != nil {
			if err := r.memory.AppendMessage(turnCtx, ev.SessionID, assistantMsg); err != nil {
				return fmt.Errorf("loop: append assistant message: %w", err)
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
			if r.hub == nil {
				tr.IsError = true
				tr.Content = "no MCP hub configured"
			} else {
				res, err := r.hub.CallTool(turnCtx, tc.Name, tc.Arguments)
				if err != nil {
					tr.IsError = true
					tr.Content = err.Error()
				} else {
					tr.Content = res.Content
					tr.IsError = res.IsError
				}
			}
			r.logger.Info("loop: tool call completed",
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
			if r.memory != nil {
				if err := r.memory.AppendMessage(turnCtx, ev.SessionID, toolMsg); err != nil {
					return fmt.Errorf("loop: append tool message: %w", err)
				}
			}
		}
	}

	r.logger.Info("loop: turn completed",
		"session", ev.SessionID,
		"steps", budget.Steps(),
		"tokens", budget.Tokens(),
	)

	if r.memory != nil {
		stepCount := budget.Steps()
		if cp != nil {
			stepCount += cp.StepCount
		}
		if len(finalSummary) > 512 {
			finalSummary = finalSummary[:512]
		}
		if err := r.memory.SaveCheckpoint(turnCtx, contract.Checkpoint{
			SessionID:   ev.SessionID,
			Summary:     finalSummary,
			LastEventID: ev.EventID,
			StepCount:   stepCount,
			UpdatedAt:   time.Now().UTC(),
		}); err != nil {
			return fmt.Errorf("loop: save checkpoint: %w", err)
		}
		if ev.Cursor != "" && ev.EventName != "" {
			if err := r.memory.SaveEventCursor(turnCtx, contract.EventCursor{
				EndpointID: ev.EndpointID,
				EventName:  ev.EventName,
				Cursor:     ev.Cursor,
				UpdatedAt:  time.Now().UTC(),
			}); err != nil {
				return fmt.Errorf("loop: save cursor: %w", err)
			}
		}
	}
	return nil
}

func formatEventMessage(ev core.IncomingEvent) string {
	if len(ev.RawData) > 0 {
		return fmt.Sprintf("[event endpoint=%s name=%s id=%s]\n%s", ev.EndpointID, ev.EventName, ev.EventID, string(ev.RawData))
	}
	return ev.Text
}
