package contract

import (
	"context"
	"encoding/json"
	"time"
)

// InboxStatus represents the minimal lifecycle state of a persisted inbox event.
type InboxStatus string

const (
	InboxUnread InboxStatus = "unread"
	InboxRead   InboxStatus = "read"
	InboxDead   InboxStatus = "dead"
)

// InboxEvent is a persisted inbound event awaiting explicit acknowledgement by the bot.
type InboxEvent struct {
	ID         int64           `json:"id"`
	EndpointID string          `json:"endpoint_id"`
	EventID    string          `json:"event_id,omitempty"`
	EventName  string          `json:"event_name"`
	Cursor     string          `json:"cursor,omitempty"`
	Text       string          `json:"text"`
	RawData    json.RawMessage `json:"raw_data,omitempty"`
	Status     InboxStatus     `json:"status"`
	Policy     string          `json:"policy,omitempty"`
	Attempts   int             `json:"attempts"`
	LastError  string          `json:"last_error,omitempty"`
	Timestamp  time.Time       `json:"timestamp"`
	ReceivedAt time.Time       `json:"received_at"`
}

// TimelineSummary stores the compacted summary of older unified timeline entries.
type TimelineSummary struct {
	Summary       string    `json:"summary"`
	CompactedUpTo int64     `json:"compacted_up_to"`
	StepCount     int       `json:"step_count"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// HookSlot identifies a lifecycle hook slot inside botcore's engine.
type HookSlot string

const (
	HookBeforeSystem HookSlot = "before_system"
	HookBeforeWake   HookSlot = "before_wake"
	HookBeforeSleep  HookSlot = "before_sleep"
)

// Valid reports whether s is a supported hook slot.
func (s HookSlot) Valid() bool {
	switch s {
	case HookBeforeSystem, HookBeforeWake, HookBeforeSleep:
		return true
	default:
		return false
	}
}

// HookSpec describes a tool mounted onto a lifecycle hook slot.
type HookSpec struct {
	ID           string          `json:"id"`
	Slot         HookSlot        `json:"slot"`
	Tool         string          `json:"tool"`
	ArgsTemplate json.RawMessage `json:"args_template,omitempty"`
	Order        int             `json:"order"`
	TimeoutMs    int             `json:"timeout_ms,omitempty"`
	MaxBytes     int             `json:"max_bytes,omitempty"`
	UpdatedAt    time.Time       `json:"updated_at,omitempty"`
}

// RoutineStep defines one deterministic tool invocation inside a RoutineSpec.
type RoutineStep struct {
	ID      string          `json:"id"`
	Tool    string          `json:"tool"`
	Args    json.RawMessage `json:"args,omitempty"`
	OnError string          `json:"on_error,omitempty"` // "stop" (default) or "continue"
}

// RoutineSpec describes a declarative multi-step tool macro compiled into a standard tool.
type RoutineSpec struct {
	Name           string          `json:"name"`
	Description    string          `json:"description,omitempty"`
	InputSchema    json.RawMessage `json:"input_schema,omitempty"`
	Steps          []RoutineStep   `json:"steps"`
	OutputTemplate string          `json:"output_template,omitempty"`
	UpdatedAt      time.Time       `json:"updated_at,omitempty"`
}

// EventCursor records the latest consumed SEP-3415 cursor for an endpoint event stream.
type EventCursor struct {
	EndpointID string    `json:"endpoint_id"`
	EventName  string    `json:"event_name"`
	Cursor     string    `json:"cursor"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// MemoryStore is the persistence contract for a single-mind bot's light state bundle.
type MemoryStore interface {
	// Unified continuous timeline & rolling compaction summary.
	AppendTimeline(ctx context.Context, msg Message) (int64, error)
	ListActiveTimeline(ctx context.Context, limit int) ([]Message, error)
	CompactTimeline(ctx context.Context, upToID int64, summary TimelineSummary) error
	LoadSummary(ctx context.Context) (*TimelineSummary, error)

	// Persistent inbox & upstream SEP-3415 event cursors.
	// EnqueueInbox atomically inserts (or deduplicates by endpoint_id+event_id) ev and
	// advances event_cursors when ev.Cursor and ev.EventName are non-empty.
	EnqueueInbox(ctx context.Context, ev InboxEvent) (id int64, newly bool, err error)
	ListInbox(ctx context.Context, status InboxStatus, limit int) ([]InboxEvent, error)
	MarkInboxRead(ctx context.Context, ids []int64) error
	RecordInboxFailure(ctx context.Context, ids []int64, errMsg string, maxAttempts int) error
	GetEventCursor(ctx context.Context, endpointID, eventName string) (string, error)
	SaveEventCursor(ctx context.Context, cursor EventCursor) error

	// Kernel lifecycle hooks.
	PutHook(ctx context.Context, h HookSpec) error
	DeleteHook(ctx context.Context, id string) error
	ListHooks(ctx context.Context, slot HookSlot) ([]HookSpec, error)

	// Kernel declarative routines.
	PutRoutine(ctx context.Context, r RoutineSpec) error
	DeleteRoutine(ctx context.Context, name string) error
	ListRoutines(ctx context.Context) ([]RoutineSpec, error)

	Close() error
}
