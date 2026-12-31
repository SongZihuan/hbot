package llm

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

// GuardConfig 配置模型层的带外限流、Token 窗口预算与瞬时错误重试。
//
// 所有资源护栏收敛在 [engine.Model] 装饰器内，避免侵入上层编排循环。
type GuardConfig struct {
	// MaxCallsPerWindow 限制单个时间窗口内的最大调用次数；<=0 表示不限制。
	MaxCallsPerWindow int
	// Window 是限流与 Token 统计窗口长度；<=0 时默认 1 分钟。
	Window time.Duration
	// MaxTokensPerWindow 限制单个时间窗口内的累计 Token；<=0 表示不限制。
	MaxTokensPerWindow int
	// MaxRetries 是调用失败后的额外重试次数；<=0 表示不重试。
	MaxRetries int
	// RetryDelay 是重试前的退避间隔；<=0 时默认 200ms。
	RetryDelay time.Duration
	// Now 可选，用于测试注入时钟；为空时使用 time.Now。
	Now func() time.Time
	// Events 可选；重试时写入 model_retry，为空时不记录。
	Events engine.EventSink
}

// guardedModel 是挂在 [engine.Model] 外层的带外限流与重试装饰器。
type guardedModel struct {
	// base 是被包装的底层模型适配器。
	base engine.Model
	// cfg 是已填充默认值的窗口限流与重试参数。
	cfg GuardConfig
	// now 返回当前时间，便于单测注入可控时钟。
	now func() time.Time

	// mu 保护当前时间窗口的起始时间与用量计数。
	mu sync.Mutex
	// windowStart 是当前统计窗口的起始时刻。
	windowStart time.Time
	// calls 是当前窗口内已发起的模型调用次数。
	calls int
	// tokens 是当前窗口内已累计消耗的 Token 数。
	tokens int
}

// WithGuard 用带外限流、Token 窗口预算与重试能力包装 base。
//
// 分支：
//   - base 为 nil：直接返回 nil。
//   - MaxCallsPerWindow、MaxTokensPerWindow、MaxRetries 均 <=0：原样返回 base，不引入额外开销。
//   - 其余情况：返回带窗口配额检查与退避重试的 [engine.Model] 包装器。
func WithGuard(base engine.Model, cfg GuardConfig) engine.Model {
	if base == nil {
		return nil
	}
	if cfg.MaxCallsPerWindow <= 0 && cfg.MaxTokensPerWindow <= 0 && cfg.MaxRetries <= 0 {
		return base
	}
	if cfg.Window <= 0 {
		cfg.Window = time.Minute
	}
	if cfg.RetryDelay <= 0 {
		cfg.RetryDelay = 200 * time.Millisecond
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &guardedModel{
		base:        base,
		cfg:         cfg,
		now:         nowFn,
		windowStart: nowFn(),
	}
}

// Generate 先检查窗口配额，再按重试策略调用底层 [engine.Model]，最后记账 Token 消耗。
//
// 配额超限时立即返回 [engine.ErrBudgetExceeded]；重试期间会响应 ctx 取消。
func (g *guardedModel) Generate(ctx context.Context, req engine.ThinkRequest) (*engine.ThinkResponse, error) {
	if err := g.acquireSlot(); err != nil {
		return nil, err
	}

	attempts := g.cfg.MaxRetries + 1
	var lastErr error
	for i := 0; i < attempts; i++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		resp, err := g.base.Generate(ctx, req)
		if err == nil {
			total := resp.Usage.TotalTokens
			if total == 0 {
				total = resp.Usage.InputTokens + resp.Usage.OutputTokens
			}
			g.recordTokens(total)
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

// acquireSlot 在时间窗口内预留一次调用配额；超限时返回 [engine.ErrBudgetExceeded]。
func (g *guardedModel) acquireSlot() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rollWindowLocked()
	if g.cfg.MaxTokensPerWindow > 0 && g.tokens >= g.cfg.MaxTokensPerWindow {
		return fmt.Errorf("%w: token window limit %d reached (used %d)", engine.ErrBudgetExceeded, g.cfg.MaxTokensPerWindow, g.tokens)
	}
	if g.cfg.MaxCallsPerWindow > 0 && g.calls >= g.cfg.MaxCallsPerWindow {
		return fmt.Errorf("%w: call window limit %d reached", engine.ErrBudgetExceeded, g.cfg.MaxCallsPerWindow)
	}
	g.calls++
	return nil
}

// recordTokens 累加当前时间窗口的 Token 消耗。
func (g *guardedModel) recordTokens(n int) {
	if n <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rollWindowLocked()
	g.tokens += n
}

// rollWindowLocked 在当前时间超过窗口长度时重置计数。
func (g *guardedModel) rollWindowLocked() {
	now := g.now()
	if now.Sub(g.windowStart) >= g.cfg.Window {
		g.windowStart = now
		g.calls = 0
		g.tokens = 0
	}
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
	if roundID := engine.RoundIDFromContext(ctx); roundID != "" {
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
//   - 丢弃没有前置匹配 assistant(tool_calls) 的孤立 [engine.RoleTool] 消息。
//   - 把每个 tool_call 对应的 [engine.RoleTool] 回复按序紧贴在 [engine.RoleAssistant] 之后，缺失时补中断占位。
//   - 被打断或夹杂在其中的 [engine.RoleUser] 消息移到整组 tool 回复之后。
func sanitizeMessages(msgs []engine.Message) []engine.Message {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]engine.Message, 0, len(msgs))
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role == engine.RoleTool {
			continue
		}
		if m.Role != engine.RoleAssistant || len(m.ToolCalls) == 0 {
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
func repairAssistantToolBlock(msgs []engine.Message, i int) ([]engine.Message, int) {
	m := msgs[i]
	expected := make(map[string]struct{}, len(m.ToolCalls))
	for _, tc := range m.ToolCalls {
		expected[tc.ID] = struct{}{}
	}
	matched := make(map[string]engine.Message, len(m.ToolCalls))
	var interleaved []engine.Message

	j := i + 1
	for ; j < len(msgs); j++ {
		next := msgs[j]
		if next.Role == engine.RoleAssistant {
			break
		}
		if next.Role == engine.RoleTool {
			collectMatchedTool(next, expected, matched)
			continue
		}
		interleaved = append(interleaved, next)
	}

	out := []engine.Message{m}
	out = append(out, orderedToolReplies(m.ToolCalls, matched)...)
	out = append(out, interleaved...)
	return out, j - 1
}

// collectMatchedTool 收集与当前助手 tool_calls 匹配的 tool 回复。
func collectMatchedTool(next engine.Message, expected map[string]struct{}, matched map[string]engine.Message) {
	if next.ToolResult == nil {
		return
	}
	if _, ok := expected[next.ToolResult.ToolCallID]; ok {
		matched[next.ToolResult.ToolCallID] = next
	}
}

// orderedToolReplies 按 tool_calls 顺序重排回复，缺失时补中断占位。
func orderedToolReplies(calls []engine.ToolCall, matched map[string]engine.Message) []engine.Message {
	out := make([]engine.Message, 0, len(calls))
	for _, tc := range calls {
		if tm, ok := matched[tc.ID]; ok {
			out = append(out, tm)
			continue
		}
		out = append(out, engine.Message{
			Role: engine.RoleTool,
			ToolResult: &engine.ToolResult{
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    "[tool call interrupted before completion]",
				IsError:    true,
			},
		})
	}
	return out
}
