package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Budget 限制单次唤醒周期的执行预算。
type Budget struct {
	MaxSteps  int
	MaxTokens int
	Timeout   time.Duration
}

// BudgetTracker 跟踪单次唤醒周期相对 [Budget] 的消耗。
type BudgetTracker struct {
	budget Budget
	steps  int
	tokens int
	start  time.Time
}

// NewBudgetTracker 为一次唤醒周期创建跟踪器。
func NewBudgetTracker(b Budget) *BudgetTracker {
	return &BudgetTracker{
		budget: b,
		start:  time.Now(),
	}
}

// CheckStep 增加步数并检查预算上限。
//
// 超时、步数超限或 ctx 取消时返回错误，调用方应结束本轮唤醒。
func (t *BudgetTracker) CheckStep(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.budget.Timeout > 0 && time.Since(t.start) > t.budget.Timeout {
		return fmt.Errorf("%w: timeout after %v", ErrBudgetExceeded, t.budget.Timeout)
	}
	t.steps++
	if t.budget.MaxSteps > 0 && t.steps > t.budget.MaxSteps {
		return fmt.Errorf("%w: max steps %d reached", ErrBudgetExceeded, t.budget.MaxSteps)
	}
	return nil
}

// AddTokens 记录 Token 用量；若配置了上限则同时检查。
func (t *BudgetTracker) AddTokens(n int) error {
	if n > 0 {
		t.tokens += n
	}
	if t.budget.MaxTokens > 0 && t.tokens > t.budget.MaxTokens {
		return fmt.Errorf("%w: max tokens %d reached (used %d)", ErrBudgetExceeded, t.budget.MaxTokens, t.tokens)
	}
	return nil
}

// Steps 返回已消耗的推理步数。
func (t *BudgetTracker) Steps() int { return t.steps }

// Tokens 返回已消耗的 Token 数。
func (t *BudgetTracker) Tokens() int { return t.tokens }

// IncomingEvent 是进入单一主体 Bot Inbox 的规范化唤醒信号。
type IncomingEvent struct {
	EndpointID string          `json:"endpoint_id"`
	EventID    string          `json:"event_id"`
	EventName  string          `json:"event_name"`
	Cursor     string          `json:"cursor,omitempty"`
	Text       string          `json:"text"`
	RawData    json.RawMessage `json:"raw_data,omitempty"`
	Timestamp  time.Time       `json:"timestamp"`
}

// TriageAction 指定入站事件相对主循环的调度方式。
type TriageAction string

const (
	// TriageInterrupt 表示紧急打断当前推理或工具调用。
	TriageInterrupt TriageAction = "interrupt"
	// TriageInject 表示把事件折叠进当前忙碌轮次的下一步。
	TriageInject TriageAction = "inject"
	// TriageNextTurn 表示空闲时立即唤醒，忙碌时等本轮结束后再处理。
	TriageNextTurn TriageAction = "next_turn"
	// TriagePassive 表示低优先级事件先积压，达到批量或等待上限再唤醒。
	TriagePassive TriageAction = "passive"
	// TriageDrop 表示丢弃噪声事件，但仍推进上游 cursor。
	TriageDrop TriageAction = "drop"
)

// Valid 报告 a 是否为已知分流行动。
func (a TriageAction) Valid() bool {
	switch a {
	case TriageInterrupt, TriageInject, TriageNextTurn, TriagePassive, TriageDrop:
		return true
	default:
		return false
	}
}

// TriageInput 携带新事件到达时交给 EventTriage 分类器的上下文。
type TriageInput struct {
	Event           IncomingEvent
	EngineBusy      bool
	CurrentActivity string
}

// ToolBinding 把模型可见的限定工具名映射回端点与原始工具名。
type ToolBinding struct {
	QualifiedName string
	EndpointID    string
	OriginalName  string
	Spec          ToolSpec
}

// ErrToolNotFound 在请求的限定工具不在注册表中时返回。
var ErrToolNotFound = errors.Join(ErrNotFound, errors.New("core: tool not found"))
