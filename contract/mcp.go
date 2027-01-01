package contract

import (
	"encoding/json"
	"time"
)

// ExtensionEvents 定义 SEP-3415 io.modelcontextprotocol/events（Beta）协议扩展名。
const ExtensionEvents = "io.modelcontextprotocol/events"

const (
	// MethodEventsList 是 events/list 方法名。
	MethodEventsList = "events/list"
	// MethodEventsPoll 是 events/poll 方法名。
	MethodEventsPoll = "events/poll"
	// MethodEventsSubscribe 是 events/subscribe 方法名。
	MethodEventsSubscribe = "events/subscribe"
	// MethodEventsUnsubscribe 是 events/unsubscribe 方法名。
	MethodEventsUnsubscribe = "events/unsubscribe"
	// MethodEventsNotificationPrefix 是事件通知方法名前缀。
	MethodEventsNotificationPrefix = "notifications/events/"
)

// EventDeliveryMode 标识 MCP 端点投递事件的方式。
type EventDeliveryMode string

const (
	// EventDeliveryPoll 表示通过轮询投递事件。
	EventDeliveryPoll EventDeliveryMode = "poll"
	// EventDeliveryStream 表示通过流式连接投递事件。
	EventDeliveryStream EventDeliveryMode = "stream"
	// EventDeliveryWebhook 表示通过 Webhook 投递事件。
	EventDeliveryWebhook EventDeliveryMode = "webhook"
)

// EventDef 描述通过 events/list 通告的事件类型。
type EventDef struct {
	Name          string              `json:"name"`
	Description   string              `json:"description,omitempty"`
	InputSchema   json.RawMessage     `json:"inputSchema,omitempty"`
	PayloadSchema json.RawMessage     `json:"payloadSchema,omitempty"`
	DeliveryModes []EventDeliveryMode `json:"deliveryModes,omitempty"`
}

// EventEnvelope 携带单次事件发生及其不透明游标。
type EventEnvelope struct {
	EventID   string          `json:"eventId"`
	EventName string          `json:"eventName,omitempty"`
	Cursor    string          `json:"cursor"`
	Timestamp time.Time       `json:"timestamp"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// EventListParams 是 events/list 的请求载荷。
type EventListParams struct {
	Cursor string `json:"cursor,omitempty"`
}

// EventListResult 是 events/list 的响应载荷。
type EventListResult struct {
	Events     []EventDef `json:"events"`
	NextCursor string     `json:"nextCursor,omitempty"`
}

// EventPollParams 是 events/poll 的请求载荷。
type EventPollParams struct {
	EventName   string         `json:"eventName"`
	Cursor      string         `json:"cursor,omitempty"`
	Limit       int            `json:"limit,omitempty"`
	WaitSeconds int            `json:"waitSeconds,omitempty"`
	Arguments   map[string]any `json:"arguments,omitempty"`
}

// EventPollResult 是 events/poll 的响应载荷。
type EventPollResult struct {
	Events     []EventEnvelope `json:"events"`
	NextCursor string          `json:"nextCursor,omitempty"`
	HasMore    bool            `json:"hasMore,omitempty"`
}

// EventSubscribeParams 是 events/subscribe 的请求载荷。
type EventSubscribeParams struct {
	EventName   string         `json:"eventName"`
	CallbackURL string         `json:"callbackUrl,omitempty"`
	Secret      string         `json:"secret,omitempty"`
	Arguments   map[string]any `json:"arguments,omitempty"`
}

// EventSubscribeResult 是 events/subscribe 的响应载荷。
type EventSubscribeResult struct {
	SubscriptionID string `json:"subscriptionId"`
}

// EventUnsubscribeParams 是 events/unsubscribe 的请求载荷。
type EventUnsubscribeParams struct {
	SubscriptionID string `json:"subscriptionId"`
}

// EventUnsubscribeResult 是 events/unsubscribe 的响应载荷。
type EventUnsubscribeResult struct {
	Removed bool `json:"removed"`
}
