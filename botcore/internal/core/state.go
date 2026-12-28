package core

import (
	"context"
	"encoding/json"
	"time"
)

// InboxStatus 表示持久化 Inbox 事件的最小生命周期状态。
type InboxStatus string

const (
	// InboxUnread 表示事件已落盘但尚未被模型确认。
	InboxUnread InboxStatus = "unread"
	// InboxRead 表示模型已显式确认该事件。
	InboxRead InboxStatus = "read"
	// InboxDead 表示事件失败次数达到上限，不再自动重试。
	InboxDead InboxStatus = "dead"
)

// InboxEvent 是已落盘、等待 Bot 显式确认的入站事件。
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

// TimelineSummary 保存较早统一时间线条目压缩后的摘要。
type TimelineSummary struct {
	Summary       string    `json:"summary"`
	CompactedUpTo int64     `json:"compacted_up_to"`
	StepCount     int       `json:"step_count"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// HookSlot 标识 botcore 引擎内的生命周期 Hook 槽位。
type HookSlot string

const (
	// HookBeforeSystem 在组装系统提示前执行，用于注入稳定上下文。
	HookBeforeSystem HookSlot = "before_system"
	// HookBeforeWake 在唤醒消息写入前执行，用于补充本轮事件相关材料。
	HookBeforeWake HookSlot = "before_wake"
	// HookBeforeSleep 在模型试图休眠时执行，返回非空文本即驳回休眠。
	HookBeforeSleep HookSlot = "before_sleep"
)

// Valid 报告 s 是否为受支持的 Hook 槽位。
func (s HookSlot) Valid() bool {
	switch s {
	case HookBeforeSystem, HookBeforeWake, HookBeforeSleep:
		return true
	default:
		return false
	}
}

// HookSpec 描述挂载到生命周期 Hook 槽位上的工具。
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

// RoutineStep 定义 RoutineSpec 中的一次确定性工具调用。
type RoutineStep struct {
	ID      string          `json:"id"`
	Tool    string          `json:"tool"`
	Args    json.RawMessage `json:"args,omitempty"`
	OnError string          `json:"on_error,omitempty"` // "stop"（默认）或 "continue"
}

// RoutineSpec 描述会被编译为标准工具的声明式多步宏。
type RoutineSpec struct {
	Name           string          `json:"name"`
	Description    string          `json:"description,omitempty"`
	InputSchema    json.RawMessage `json:"input_schema,omitempty"`
	Steps          []RoutineStep   `json:"steps"`
	OutputTemplate string          `json:"output_template,omitempty"`
	UpdatedAt      time.Time       `json:"updated_at,omitempty"`
}

// EventCursor 记录某端点事件流最近一次已消费的 SEP-3415 cursor。
type EventCursor struct {
	EndpointID string    `json:"endpoint_id"`
	EventName  string    `json:"event_name"`
	Cursor     string    `json:"cursor"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// StateStore 是单一主体 Bot 轻状态包的持久化契约。
//
// [Engine] 依赖它保存时间线、Inbox、事件位点、Hook 与 Routine。
type StateStore interface {
	// 统一连续时间线与滚动压缩摘要。
	AppendTimeline(ctx context.Context, msg Message) (int64, error)
	ListActiveTimeline(ctx context.Context, limit int) ([]Message, error)
	CompactTimeline(ctx context.Context, upToID int64, summary TimelineSummary) error
	LoadSummary(ctx context.Context) (*TimelineSummary, error)

	// 持久化 Inbox 与上游 SEP-3415 事件位点。
	//
	// EnqueueInbox 原子插入（或按 endpoint_id+event_id 去重）ev。
	// 当 ev.Cursor 与 ev.EventName 非空时同步推进 event_cursors。
	//
	// 返回值：
	//   - newly == true：这是新事件。
	//   - newly == false：重复 event_id 被忽略，但仍可能推进 cursor。
	EnqueueInbox(ctx context.Context, ev InboxEvent) (id int64, newly bool, err error)
	ListInbox(ctx context.Context, status InboxStatus, limit int) ([]InboxEvent, error)
	MarkInboxRead(ctx context.Context, ids []int64) error
	RecordInboxFailure(ctx context.Context, ids []int64, errMsg string, maxAttempts int) error
	GetEventCursor(ctx context.Context, endpointID, eventName string) (string, error)
	SaveEventCursor(ctx context.Context, cursor EventCursor) error

	// 内核生命周期 Hook。
	PutHook(ctx context.Context, h HookSpec) error
	DeleteHook(ctx context.Context, id string) error
	ListHooks(ctx context.Context, slot HookSlot) ([]HookSpec, error)

	// 内核声明式 Routine。
	PutRoutine(ctx context.Context, r RoutineSpec) error
	DeleteRoutine(ctx context.Context, name string) error
	ListRoutines(ctx context.Context) ([]RoutineSpec, error)

	Close() error
}
