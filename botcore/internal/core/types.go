package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/contract"
)

// Budget bounds a single wake cycle execution.
type Budget struct {
	MaxSteps  int
	MaxTokens int
	Timeout   time.Duration
}

// BudgetTracker tracks consumption against a Budget for one wake cycle.
type BudgetTracker struct {
	budget Budget
	steps  int
	tokens int
	start  time.Time
}

// NewBudgetTracker creates a new tracker for a wake cycle.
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

// IncomingEvent is a normalized wakeup signal entering the single-mind bot inbox.
type IncomingEvent struct {
	EndpointID string          `json:"endpoint_id"`
	EventID    string          `json:"event_id"`
	EventName  string          `json:"event_name"`
	Cursor     string          `json:"cursor,omitempty"`
	Text       string          `json:"text"`
	RawData    json.RawMessage `json:"raw_data,omitempty"`
	Timestamp  time.Time       `json:"timestamp"`
}

// TriageAction specifies how an inbound event should be scheduled relative to the main loop.
type TriageAction string

const (
	TriageInterrupt TriageAction = "interrupt"
	TriageInject    TriageAction = "inject"
	TriageNextTurn  TriageAction = "next_turn"
	TriagePassive   TriageAction = "passive"
	TriageDrop      TriageAction = "drop"
)

// Valid reports whether a is a known triage action.
func (a TriageAction) Valid() bool {
	switch a {
	case TriageInterrupt, TriageInject, TriageNextTurn, TriagePassive, TriageDrop:
		return true
	default:
		return false
	}
}

// TriageInput carries context presented to an EventTriage classifier when a new event arrives.
type TriageInput struct {
	Event           IncomingEvent
	EngineBusy      bool
	CurrentActivity string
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
