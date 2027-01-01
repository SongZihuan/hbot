package store

import (
	"encoding/json"
	"time"
)

// CronStatus 标识定时唤醒条目的生命周期状态。
type CronStatus string

const (
	// CronPending 表示定时条目尚未到点，等待后台协程触发。
	CronPending CronStatus = "pending"
	// CronFired 表示定时条目已到点并已写入统一待办队列。
	CronFired CronStatus = "fired"
	// CronCancelled 表示定时条目已被取消，不会再触发。
	CronCancelled CronStatus = "cancelled"
)

// CronEntry 描述一条持久化的定时唤醒记录。
type CronEntry struct {
	// Seq 是存储层单调递增序号，用于构造唯一唤醒事件 ID 并稳定排序。
	Seq int64 `json:"-"`
	// ID 是定时条目的逻辑标识；同一时刻仅允许存在一条同 ID 的 pending 记录。
	ID string `json:"id"`
	// FireAt 是触发时间（UTC）。
	FireAt time.Time `json:"fire_at"`
	// Reason 是唤醒时展示给模型的提示原因。
	Reason string `json:"reason,omitempty"`
	// Payload 是可选的附加 JSON 载荷。
	Payload json.RawMessage `json:"payload,omitempty"`
	// TodoID 是可选的关联待办 ID；待办办完或放弃时会自动清理仍为 pending 的关联定时。
	TodoID string `json:"todo_id,omitempty"`
	// Status 是当前状态（pending / fired / cancelled）。
	Status CronStatus `json:"status"`
	// FiredAt 是实际触发时间（UTC）；未触发时为零值。
	FiredAt time.Time `json:"fired_at,omitempty"`
	// CreatedAt 是记录创建时间（UTC）。
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt 是记录最近更新时间（UTC）。
	UpdatedAt time.Time `json:"updated_at"`
}

// CronScheduleInput 描述创建或覆盖一条 pending 定时条目的入参。
type CronScheduleInput struct {
	// ID 可选；为空时由存储层生成递增编号，指定时若已有同 ID 的 pending 记录则就地更新。
	ID string
	// FireAt 是目标触发时间（UTC）；必填。
	FireAt time.Time
	// Reason 是唤醒原因说明。
	Reason string
	// Payload 是可选的附加 JSON 载荷。
	Payload json.RawMessage
	// TodoID 可选，绑定到某条待办 ID 以便办完或放弃时自动清理。
	TodoID string
	// Now 是创建或更新时间；零值时由存储层填充当前 UTC 时间。
	Now time.Time
}

// CronFireResult 汇总一次到点扫描的结果。
type CronFireResult struct {
	// Fired 是本次事务内从 pending 推进为 fired 的全部定时条目。
	Fired []CronEntry
	// NewlyNotified 是本次新写入统一待办队列的条数。
	NewlyNotified int
	// NextFireAt 是剩余 pending 条目中最早的触发时间；队列为空时为零值。
	NextFireAt time.Time
}
