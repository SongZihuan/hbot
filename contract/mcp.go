package contract

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// EmbeddedMCPServer is implemented by optional in-process modules (such as telegram/)
// that expose a standard MCP server over a bidirectional byte stream (e.g. net.Pipe).
type EmbeddedMCPServer interface {
	Name() string
	ServeStream(ctx context.Context, rw io.ReadWriteCloser) error
}

// HTTPAuthInjector wraps an http.RoundTripper so credentials held in the host vault
// are injected strictly at the transport boundary and never enter reasoning context.
type HTTPAuthInjector interface {
	RoundTripper(base http.RoundTripper) http.RoundTripper
}

// SEP-3415 io.modelcontextprotocol/events (Beta) protocol constants.
const (
	ExtensionEvents                = "io.modelcontextprotocol/events"
	MethodEventsList               = "events/list"
	MethodEventsPoll               = "events/poll"
	MethodEventsSubscribe          = "events/subscribe"
	MethodEventsUnsubscribe        = "events/unsubscribe"
	MethodEventsNotificationPrefix = "notifications/events/"
)

// EventDeliveryMode identifies how an MCP endpoint delivers events.
type EventDeliveryMode string

const (
	EventDeliveryPoll    EventDeliveryMode = "poll"
	EventDeliveryStream  EventDeliveryMode = "stream"
	EventDeliveryWebhook EventDeliveryMode = "webhook"
)

// EventDef describes an event type advertised by events/list.
type EventDef struct {
	Name          string              `json:"name"`
	Description   string              `json:"description,omitempty"`
	InputSchema   json.RawMessage     `json:"inputSchema,omitempty"`
	PayloadSchema json.RawMessage     `json:"payloadSchema,omitempty"`
	DeliveryModes []EventDeliveryMode `json:"deliveryModes,omitempty"`
}

// EventEnvelope carries a single event occurrence along with its opaque cursor.
type EventEnvelope struct {
	EventID   string          `json:"eventId"`
	EventName string          `json:"eventName,omitempty"`
	Cursor    string          `json:"cursor"`
	Timestamp time.Time       `json:"timestamp"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// EventListParams is the request payload for events/list.
type EventListParams struct {
	Cursor string `json:"cursor,omitempty"`
}

// EventListResult is the response payload for events/list.
type EventListResult struct {
	Events     []EventDef `json:"events"`
	NextCursor string     `json:"nextCursor,omitempty"`
}

// EventPollParams is the request payload for events/poll.
type EventPollParams struct {
	EventName   string         `json:"eventName"`
	Cursor      string         `json:"cursor,omitempty"`
	Limit       int            `json:"limit,omitempty"`
	WaitSeconds int            `json:"waitSeconds,omitempty"`
	Arguments   map[string]any `json:"arguments,omitempty"`
}

// EventPollResult is the response payload for events/poll.
type EventPollResult struct {
	Events     []EventEnvelope `json:"events"`
	NextCursor string          `json:"nextCursor,omitempty"`
	HasMore    bool            `json:"hasMore,omitempty"`
}

// EventSubscribeParams is the request payload for events/subscribe.
type EventSubscribeParams struct {
	EventName   string         `json:"eventName"`
	CallbackURL string         `json:"callbackUrl,omitempty"`
	Secret      string         `json:"secret,omitempty"`
	Arguments   map[string]any `json:"arguments,omitempty"`
}

// EventSubscribeResult is the response payload for events/subscribe.
type EventSubscribeResult struct {
	SubscriptionID string `json:"subscriptionId"`
}

// EventUnsubscribeParams is the request payload for events/unsubscribe.
type EventUnsubscribeParams struct {
	SubscriptionID string `json:"subscriptionId"`
}

// EventUnsubscribeResult is the response payload for events/unsubscribe.
type EventUnsubscribeResult struct {
	Removed bool `json:"removed"`
}
