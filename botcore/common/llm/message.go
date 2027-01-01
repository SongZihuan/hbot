package llm

import (
	"encoding/json"
	"time"
)

// BackgroundTimeoutUnlimited 表示后台任务不设超时上限，直至完成或被模型取消。
const BackgroundTimeoutUnlimited time.Duration = -1

// Role 标识对话消息的发言角色。
type Role string

const (
	// RoleSystem 表示系统提示消息。
	RoleSystem Role = "system"
	// RoleUser 表示用户或外部观察消息。
	RoleUser Role = "user"
	// RoleAssistant 表示模型回复。
	RoleAssistant Role = "assistant"
	// RoleTool 表示工具执行结果。
	RoleTool Role = "tool"
)

// ToolTimeoutPolicy 声明单个工具的前后台超时默认值与上限。
//
// 约束规则：
//   - 前台超时（DefaultForeground / MaxForeground）必须 >= 0，禁止 -1 及其他负数；0 表示一开始就转后台。
//   - 后台超时（DefaultBackground / MaxBackground）必须 >= 0 或等于 [BackgroundTimeoutUnlimited]（-1）；
//     0 表示不允许转后台，-1 表示不限时直至完成或取消。
//   - DefaultForeground 与 DefaultBackground 不能同时为 0。
//   - 默认值不能超过对应上限；仅当 MaxBackground 为 -1 时，DefaultBackground 或模型覆盖值才允许为 -1。
//   - 幂等约定：后台超时为 0（禁止转后台）且有副作用的工具必须自行保证幂等（例如使用去重 ID），
//     因为前台超时或突发思考取消时引擎不等待协程退出，结果会标注「副作用不确定」。
type ToolTimeoutPolicy struct {
	// DefaultForeground 是未覆盖时的默认前台等待时长；0 表示立即转后台。
	DefaultForeground time.Duration `json:"default_foreground"`
	// MaxForeground 是允许模型覆盖的前台超时上限。
	MaxForeground time.Duration `json:"max_foreground"`
	// DefaultBackground 是未覆盖时的默认后台运行时长；0 表示禁止转后台，-1 表示不限时。
	DefaultBackground time.Duration `json:"default_background"`
	// MaxBackground 是允许模型覆盖的后台超时上限；0 表示禁止转后台，-1 表示不限时。
	MaxBackground time.Duration `json:"max_background"`
}

// ToolSpec 描述暴露给语言模型的工具说明。
type ToolSpec struct {
	// Name 是限定工具名。
	Name string `json:"name"`
	// Description 是给模型看的用途说明。
	Description string `json:"description,omitempty"`
	// InputSchema 是入参 JSON Schema。
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	// Timeout 可选，声明该工具的前后台超时默认值与上限；为空时使用引擎默认外部工具策略。
	Timeout *ToolTimeoutPolicy `json:"timeout,omitempty"`
}

// ToolCall 描述一次待执行或已发起的工具调用。
type ToolCall struct {
	// ID 是调用唯一标识，用于配对工具结果。
	ID string `json:"id"`
	// Name 是目标工具名。
	Name string `json:"name"`
	// Arguments 是工具入参 JSON。
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// ToolResult 保存执行 [ToolCall] 后的输出。
type ToolResult struct {
	// ToolCallID 对应前置 [ToolCall.ID]。
	ToolCallID string `json:"tool_call_id"`
	// Name 是目标工具名。
	Name string `json:"name"`
	// Content 是返回给模型观察的文本结果。
	Content string `json:"content"`
	// IsError 标记该结果是否为业务错误。
	IsError bool `json:"is_error,omitempty"`
}

// Message 是单一连续时间线及模型请求中的单条消息记录。
type Message struct {
	// ID 是持久化自增 ID；尚未落盘或仅用于拼装时为 0。
	ID int64 `json:"id,omitempty"`
	// Role 标识消息角色。
	Role Role `json:"role"`
	// Content 是纯文本内容。
	Content string `json:"content,omitempty"`
	// ToolCalls 是助手发起的工具调用列表。
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ToolResult 是工具角色对应的执行结果。
	ToolResult *ToolResult `json:"tool_result,omitempty"`
	// CreatedAt 是消息创建时间。
	CreatedAt time.Time `json:"created_at,omitempty"`
}
