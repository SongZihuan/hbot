package contract

import (
	"context"
	"time"
)

// Checkpoint stores a compact snapshot of a session's progress across sleep/wake cycles.
type Checkpoint struct {
	SessionID   string    `json:"session_id"`
	Summary     string    `json:"summary"`
	LastEventID string    `json:"last_event_id,omitempty"`
	StepCount   int       `json:"step_count"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// MemoryEntry represents a persistent long-term memory document.
type MemoryEntry struct {
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updated_at"`
}

// EventCursor records the latest consumed SEP-3415 cursor for an endpoint event stream.
type EventCursor struct {
	EndpointID string    `json:"endpoint_id"`
	EventName  string    `json:"event_name"`
	Cursor     string    `json:"cursor"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// MemoryStore is the persistence contract for a single bot's light state bundle.
type MemoryStore interface {
	AppendMessage(ctx context.Context, sessionID string, msg Message) error
	ListMessages(ctx context.Context, sessionID string, limit int) ([]Message, error)

	SaveCheckpoint(ctx context.Context, cp Checkpoint) error
	LoadCheckpoint(ctx context.Context, sessionID string) (*Checkpoint, error)

	PutMemory(ctx context.Context, entry MemoryEntry) error
	SearchMemory(ctx context.Context, query string, limit int) ([]MemoryEntry, error)

	GetEventCursor(ctx context.Context, endpointID, eventName string) (string, error)
	SaveEventCursor(ctx context.Context, cursor EventCursor) error

	// MarkEventSeen records (endpointID, eventID) as processed.
	// It returns true if the event was newly recorded, or false if it was already seen.
	MarkEventSeen(ctx context.Context, endpointID, eventID string) (bool, error)

	Close() error
}
