package store

import (
	"encoding/json"
	"time"
)

// ObservationRecord 是写入持久化待办队列的外部观察记录。
type ObservationRecord struct {
	// ID 是持久化主键；未落盘时为 0。
	ID int64 `json:"id,omitempty"`
	// EndpointID 是产生该事件的端点 ID。
	EndpointID string `json:"endpoint_id"`
	// EventID 是上游事件唯一标识，用于幂等去重。
	EventID string `json:"event_id,omitempty"`
	// EventName 是事件类型名。
	EventName string `json:"event_name"`
	// Cursor 是上游事件游标。
	Cursor string `json:"cursor,omitempty"`
	// Text 是可读事件文本。
	Text string `json:"text"`
	// RawData 是原始 JSON 载荷。
	RawData json.RawMessage `json:"raw_data,omitempty"`
	// Timestamp 是事件产生时间。
	Timestamp time.Time `json:"timestamp"`
}

// CursorRecord 对应上游事件消费游标记录。
type CursorRecord struct {
	// EndpointID 是端点 ID。
	EndpointID string `json:"endpoint_id"`
	// EventName 是事件类型名。
	EventName string `json:"event_name"`
	// Cursor 是最新消费游标。
	Cursor string `json:"cursor"`
	// UpdatedAt 是游标更新时间。
	UpdatedAt time.Time `json:"updated_at"`
}

// TodoStatus 表示统一待办队列条目的生命周期状态。
type TodoStatus string

const (
	// TodoPending 表示当前仍待处理，主循环会持续唤醒模型直到关闭。
	TodoPending TodoStatus = "pending"
	// TodoDone 表示该待办已办完。
	TodoDone TodoStatus = "done"
	// TodoAbandoned 表示该待办已放弃。
	TodoAbandoned TodoStatus = "abandoned"
	// TodoDeferred 表示该待办已推迟到定时唤醒。
	TodoDeferred TodoStatus = "deferred"
)

// TodoItem 描述统一持久化待办队列中的一条事项。
type TodoItem struct {
	// ID 是任务唯一标识（例如 T1）。
	ID string `json:"id"`
	// Title 是事项简短标题。
	Title string `json:"title"`
	// Detail 是补充说明或外部事件原始内容。
	Detail string `json:"detail,omitempty"`
	// Source 标识来源（如外部端点 ID 或 self）。
	Source string `json:"source,omitempty"`
	// EventName 是外部事件类型名；自建待办为空。
	EventName string `json:"event_name,omitempty"`
	// EventID 是上游事件唯一标识，配合 Source 做幂等去重。
	EventID string `json:"event_id,omitempty"`
	// Status 是当前状态，仅 pending 会留在活跃队列中驱动主循环。
	Status TodoStatus `json:"status"`
	// Resolution 记录办完备注、放弃原因或推迟调度结果。
	Resolution string `json:"resolution,omitempty"`
	// CreatedAt 是创建时间。
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt 是最近更新时间。
	UpdatedAt time.Time `json:"updated_at"`
}

// TodoCreateInput 描述新建待办条目的入参。
type TodoCreateInput struct {
	// ID 可选；为空时由存储层自动生成递增 ID。
	ID string `json:"id,omitempty"`
	// Title 是事项简短标题；必填。
	Title string `json:"title"`
	// Detail 是事项补充详情。
	Detail string `json:"detail,omitempty"`
	// Source 标识来源；为空时默认 self。
	Source string `json:"source,omitempty"`
}

// TodoUpdateInput 描述更新既有待办条目的补丁入参；nil 字段保持不变。
type TodoUpdateInput struct {
	// ID 是目标待办 ID；必填。
	ID string `json:"id"`
	// Title 可选，更新事项标题。
	Title *string `json:"title,omitempty"`
	// Detail 可选，更新事项详情。
	Detail *string `json:"detail,omitempty"`
}

// TodoResolveInput 描述将一条 pending 待办移出队列的结局入参。
type TodoResolveInput struct {
	// ID 是目标待办 ID；必填。
	ID string `json:"id"`
	// Status 是目标结局状态，仅允许 [TodoDone]、[TodoAbandoned] 或 [TodoDeferred]。
	Status TodoStatus `json:"status"`
	// Resolution 记录办完备注、放弃原因或推迟调度结果。
	Resolution string `json:"resolution,omitempty"`
}
