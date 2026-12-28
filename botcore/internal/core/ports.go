package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// EmbeddedMCPServer is the consumer-side interface for optional in-process modules
// (such as telegram/, notes/, workboard/, clock/) that expose a standard MCP server
// over a bidirectional byte stream (e.g. net.Pipe).
type EmbeddedMCPServer interface {
	Name() string
	ServeStream(ctx context.Context, rw io.ReadWriteCloser) error
}

// HTTPAuthInjector is the consumer-side interface that wraps an http.RoundTripper so
// credentials held in the host vault are injected strictly at the transport boundary
// and never enter reasoning context.
type HTTPAuthInjector interface {
	RoundTripper(base http.RoundTripper) http.RoundTripper
}

// MCPHub defines the capability and event port consumed by core.Engine.
type MCPHub interface {
	Start(ctx context.Context) error
	ListTools() []ToolSpec
	CallTool(ctx context.Context, qualifiedName string, args []byte) (ToolResult, error)
	Events() <-chan IncomingEvent
	Close() error
}

// EventTriage classifies inbound events into scheduling policies outside the main work loop.
type EventTriage interface {
	Triage(ctx context.Context, in TriageInput) (TriageAction, error)
}

// DefaultTriage implements zero-config scheduling: inject mid-turn if busy, otherwise wake next turn.
type DefaultTriage struct{}

// Triage implements EventTriage.
func (DefaultTriage) Triage(_ context.Context, in TriageInput) (TriageAction, error) {
	if in.EngineBusy {
		return TriageInject, nil
	}
	return TriageNextTurn, nil
}

// ModelTriage wraps a fast, lightweight Model to classify incoming events.
// On any error or invalid response, it falls back safely to DefaultTriage.
type ModelTriage struct {
	model    Model
	fallback DefaultTriage
}

// NewModelTriage constructs a model-backed EventTriage classifier.
func NewModelTriage(m Model) *ModelTriage {
	return &ModelTriage{model: m}
}

const triageSystemPrompt = `You are a fast event triage dispatcher for a single-mind digital employee.
Given an incoming event and whether the main brain is currently busy, respond ONLY with a JSON object:
{"action":"<action>"}
Allowed actions:
- "interrupt": urgent stop/cancel command or critical P0 alert requiring immediate interruption
- "inject": follow-up or relevant update to fold into the current busy turn at the next step
- "next_turn": normal event to handle right after the current turn (or wake now if idle)
- "passive": low-priority notification to accumulate without waking immediately
- "drop": clear spam/noise to discard`

// Triage classifies in using the configured lightweight model.
func (t *ModelTriage) Triage(ctx context.Context, in TriageInput) (TriageAction, error) {
	if t == nil || t.model == nil {
		return t.fallback.Triage(ctx, in)
	}
	payload := fmt.Sprintf("engine_busy: %v\ncurrent_activity: %s\nendpoint: %s\nevent_name: %s\ntext: %s",
		in.EngineBusy, in.CurrentActivity, in.Event.EndpointID, in.Event.EventName, TruncateUTF8(in.Event.Text, 1024))
	resp, err := t.model.Generate(ctx, ModelRequest{
		System:    triageSystemPrompt,
		Messages:  []Message{{Role: RoleUser, Content: payload}},
		MaxTokens: 64,
	})
	if err != nil {
		return t.fallback.Triage(ctx, in)
	}
	action := parseTriageAction(resp.Content)
	if !action.Valid() {
		return t.fallback.Triage(ctx, in)
	}
	return action, nil
}

func parseTriageAction(raw string) TriageAction {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	var parsed struct {
		Action string `json:"action"`
	}
	if err := json.Unmarshal([]byte(s), &parsed); err == nil {
		return TriageAction(strings.ToLower(strings.TrimSpace(parsed.Action)))
	}
	// Accept bare token fallback just in case.
	return TriageAction(strings.ToLower(strings.Trim(s, `"'`)))
}
