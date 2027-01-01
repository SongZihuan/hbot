package llm

import (
	"context"
	"log/slog"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
)

// GuardConfig 配置模型层的瞬时错误重试。
//
// 重试逻辑收敛在 [llmcontract.Model] 装饰器内，避免侵入上层编排循环。
type GuardConfig struct {
	// MaxRetries 是调用失败后的额外重试次数；<=0 表示不重试。
	MaxRetries int
	// RetryDelay 是重试前的退避间隔；<=0 时默认 200ms。
	RetryDelay time.Duration
	// Events 可选；重试时写入 model_retry，为空时不记录。
	Events llmcontract.EventSink
}

// guardedModel 是挂在 [llmcontract.Model] 外层的瞬时错误重试装饰器。
type guardedModel struct {
	// base 是被包装的底层模型适配器。
	base llmcontract.Model
	// cfg 是已填充默认值的重试参数。
	cfg GuardConfig
}

// WithGuard 用瞬时错误重试能力包装 base。
//
// 分支：
//   - base 为 nil：直接返回 nil。
//   - MaxRetries <=0：原样返回 base，不引入额外开销。
//   - 其余情况：返回带退避重试的 [llmcontract.Model] 包装器。
func WithGuard(base llmcontract.Model, cfg GuardConfig) llmcontract.Model {
	if base == nil {
		return nil
	}
	if cfg.MaxRetries <= 0 {
		return base
	}
	if cfg.RetryDelay <= 0 {
		cfg.RetryDelay = 200 * time.Millisecond
	}
	return &guardedModel{
		base: base,
		cfg:  cfg,
	}
}

// Generate 按重试策略调用底层 [llmcontract.Model]；重试期间会响应 ctx 取消。
func (g *guardedModel) Generate(ctx context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
	attempts := g.cfg.MaxRetries + 1
	var lastErr error
	for i := 0; i < attempts; i++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		resp, err := g.base.Generate(ctx, req)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if ctx.Err() != nil || i == attempts-1 {
			break
		}
		g.emitRetry(ctx, i+1, err)
		if err := waitRetry(ctx, g.cfg.RetryDelay); err != nil {
			return nil, err
		}
	}
	return nil, lastErr
}

// emitRetry 记录一次即将发生的模型重试；事件槽为空时忽略。
func (g *guardedModel) emitRetry(ctx context.Context, attempt int, err error) {
	if g.cfg.Events == nil || err == nil {
		return
	}
	attrs := []slog.Attr{
		slog.Int("attempt", attempt),
		slog.String("error", err.Error()),
	}
	if roundID := llmcontract.RoundIDFromContext(ctx); roundID != "" {
		attrs = append(attrs, slog.String("round_id", roundID))
	}
	g.cfg.Events.Emit("model_retry", attrs...)
}

// waitRetry 在重试前短暂等待，并响应 ctx 取消。
func waitRetry(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// sanitizeMessages 修复消息序列中 assistant(tool_calls) 与 tool 的邻接关系。
//
// 该规则属于 LLM 线协议硬约束，下沉到本包执行：
//   - 丢弃没有前置匹配 assistant(tool_calls) 的孤立 [llmcontract.RoleTool] 消息。
//   - 把每个 tool_call 对应的 [llmcontract.RoleTool] 回复按序紧贴在 [llmcontract.RoleAssistant] 之后，缺失时补中断占位。
//   - 被打断或夹杂在其中的 [llmcontract.RoleUser] 消息移到整组 tool 回复之后。
func sanitizeMessages(msgs []llmcontract.Message) []llmcontract.Message {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]llmcontract.Message, 0, len(msgs))
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role == llmcontract.RoleTool {
			continue
		}
		if m.Role != llmcontract.RoleAssistant || len(m.ToolCalls) == 0 {
			out = append(out, m)
			continue
		}
		repaired, next := repairAssistantToolBlock(msgs, i)
		out = append(out, repaired...)
		i = next
	}
	return out
}

// repairAssistantToolBlock 修复单个助手工具块的回复邻接关系。
func repairAssistantToolBlock(msgs []llmcontract.Message, i int) ([]llmcontract.Message, int) {
	m := msgs[i]
	expected := make(map[string]struct{}, len(m.ToolCalls))
	for _, tc := range m.ToolCalls {
		expected[tc.ID] = struct{}{}
	}
	matched := make(map[string]llmcontract.Message, len(m.ToolCalls))
	var interleaved []llmcontract.Message

	j := i + 1
	for ; j < len(msgs); j++ {
		next := msgs[j]
		if next.Role == llmcontract.RoleAssistant {
			break
		}
		if next.Role == llmcontract.RoleTool {
			collectMatchedTool(next, expected, matched)
			continue
		}
		interleaved = append(interleaved, next)
	}

	out := []llmcontract.Message{m}
	out = append(out, orderedToolReplies(m.ToolCalls, matched)...)
	out = append(out, interleaved...)
	return out, j - 1
}

// collectMatchedTool 收集与当前助手 tool_calls 匹配的 tool 回复。
func collectMatchedTool(next llmcontract.Message, expected map[string]struct{}, matched map[string]llmcontract.Message) {
	if next.ToolResult == nil {
		return
	}
	if _, ok := expected[next.ToolResult.ToolCallID]; ok {
		matched[next.ToolResult.ToolCallID] = next
	}
}

// orderedToolReplies 按 tool_calls 顺序重排回复，缺失时补中断占位。
func orderedToolReplies(calls []llmcontract.ToolCall, matched map[string]llmcontract.Message) []llmcontract.Message {
	out := make([]llmcontract.Message, 0, len(calls))
	for _, tc := range calls {
		if tm, ok := matched[tc.ID]; ok {
			out = append(out, tm)
			continue
		}
		out = append(out, llmcontract.Message{
			Role: llmcontract.RoleTool,
			ToolResult: &llmcontract.ToolResult{
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    "[tool call interrupted before completion]",
				IsError:    true,
			},
		})
	}
	return out
}
