package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/contract"
)

// Budget bounds a single reasoning turn / wakeup execution.
type Budget struct {
	MaxSteps  int
	MaxTokens int
	Timeout   time.Duration
}

// BudgetTracker tracks consumption against a Budget for one wakeup turn.
type BudgetTracker struct {
	budget Budget
	steps  int
	tokens int
	start  time.Time
}

// NewBudgetTracker creates a new tracker for a wakeup turn.
func NewBudgetTracker(b Budget) *BudgetTracker {
	return &BudgetTracker{
		budget: b,
		start:  time.Now(),
	}
}

// CheckStep increments the step count and verifies budget limits.
func (t *BudgetTracker) CheckStep(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.budget.Timeout > 0 && time.Since(t.start) > t.budget.Timeout {
		return fmt.Errorf("%w: timeout after %v", contract.ErrBudgetExceeded, t.budget.Timeout)
	}
	t.steps++
	if t.budget.MaxSteps > 0 && t.steps > t.budget.MaxSteps {
		return fmt.Errorf("%w: max steps %d reached", contract.ErrBudgetExceeded, t.budget.MaxSteps)
	}
	return nil
}

// AddTokens records token usage and checks the max token cap if configured.
func (t *BudgetTracker) AddTokens(n int) error {
	if n > 0 {
		t.tokens += n
	}
	if t.budget.MaxTokens > 0 && t.tokens > t.budget.MaxTokens {
		return fmt.Errorf("%w: max tokens %d reached (used %d)", contract.ErrBudgetExceeded, t.budget.MaxTokens, t.tokens)
	}
	return nil
}

// Steps returns how many reasoning steps have been consumed.
func (t *BudgetTracker) Steps() int { return t.steps }

// Tokens returns how many tokens have been consumed.
func (t *BudgetTracker) Tokens() int { return t.tokens }

// IncomingEvent is a normalized wakeup signal entering the reasoning loop.
type IncomingEvent struct {
	EndpointID string          `json:"endpoint_id"`
	EventID    string          `json:"event_id"`
	EventName  string          `json:"event_name"`
	Cursor     string          `json:"cursor,omitempty"`
	SessionID  string          `json:"session_id,omitempty"`
	Text       string          `json:"text"`
	RawData    json.RawMessage `json:"raw_data,omitempty"`
	Timestamp  time.Time       `json:"timestamp"`
}

// ToolBinding maps a model-visible qualified tool name back to its endpoint and original tool name.
type ToolBinding struct {
	QualifiedName string
	EndpointID    string
	OriginalName  string
	Spec          contract.ToolSpec
}

// ErrToolNotFound is returned when a requested qualified tool is not in the registry.
var ErrToolNotFound = errors.Join(contract.ErrNotFound, errors.New("core: tool not found"))
