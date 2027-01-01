package llm

import (
	"context"
	"log/slog"
)

// Model 是供上层主循环同步调用的推理模型契约接口。
type Model interface {
	Generate(ctx context.Context, req ThinkRequest) (*ThinkResponse, error)
}

// EventSink 接收运行事件；实现方必须自行吞掉写入失败，不得影响思考与工具执行。
type EventSink interface {
	Emit(event string, attrs ...slog.Attr)
}

// roundCtxKey 把当前 round_id 放进模型调用上下文，供重试装饰器串联事件。
type roundCtxKey struct{}

// ContextWithRoundID 把 round_id 写入 ctx；id 为空时原样返回。
func ContextWithRoundID(ctx context.Context, id string) context.Context {
	if ctx == nil || id == "" {
		return ctx
	}
	return context.WithValue(ctx, roundCtxKey{}, id)
}

// RoundIDFromContext 读取 [ContextWithRoundID] 写入的 round_id；没有时返回空串。
func RoundIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(roundCtxKey{}).(string)
	return id
}

// Usage 记录模型提供方回报的 Token 消耗。
type Usage struct {
	// InputTokens 是输入 Token 数。
	InputTokens int `json:"input_tokens"`
	// OutputTokens 是输出 Token 数。
	OutputTokens int `json:"output_tokens"`
	// TotalTokens 是输入与输出总计 Token 数。
	TotalTokens int `json:"total_tokens"`
}

// StopReason 说明模型生成为何停止。
type StopReason string

const (
	// StopReasonEndTurn 表示模型正常结束本步。
	StopReasonEndTurn StopReason = "end_turn"
	// StopReasonToolUse 表示模型请求调用工具。
	StopReasonToolUse StopReason = "tool_use"
	// StopReasonMaxTokens 表示生成因 Token 上限停止。
	StopReasonMaxTokens StopReason = "max_tokens"
	// StopReasonStopSequence 表示命中停止序列。
	StopReasonStopSequence StopReason = "stop_sequence"
	// StopReasonError 表示生成过程出错。
	StopReasonError StopReason = "error"
)

// ThinkRequest 是发给 [Model] 的单次思考输入快照。
type ThinkRequest struct {
	// System 是系统提示词。
	System string `json:"system,omitempty"`
	// Messages 是有序对话消息。
	Messages []Message `json:"messages"`
	// Tools 是本次允许模型调用的工具列表。
	Tools []ToolSpec `json:"tools,omitempty"`
	// MaxTokens 可选，覆盖本次生成的最大 Token 数。
	MaxTokens int `json:"max_tokens,omitempty"`
}

// ThinkResponse 是 [Model] 返回的单次思考产出。
type ThinkResponse struct {
	// Content 是模型文本输出。
	Content string `json:"content,omitempty"`
	// Reasoning 是模型推理或 thinking 全文；提供方未返回时为空。
	Reasoning string `json:"reasoning,omitempty"`
	// ToolCalls 是模型请求的动作列表。
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// Usage 是本次调用的 Token 消耗。
	Usage Usage `json:"usage"`
	// StopReason 说明本次生成停止原因。
	StopReason StopReason `json:"stop_reason"`
}
