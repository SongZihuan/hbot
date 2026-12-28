package core

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"
)

const (
	// defaultHookTimeoutMs 是单个 Hook 未配置超时时的默认毫秒数。
	defaultHookTimeoutMs = 5000
	// defaultHookMaxBytes 是单个 Hook 输出未配置上限时的默认字节数。
	defaultHookMaxBytes = 4096
	// defaultHookTotalMaxBytes 是同一槽位全部 Hook 合并输出的默认总上限。
	defaultHookTotalMaxBytes = 16384
)

// ToolCaller 执行限定名工具（外部 MCP、Routine 或元工具）。
type ToolCaller func(ctx context.Context, qualifiedName string, args []byte) (ToolResult, error)

// HookRunner 保存并执行挂在 before_system、before_wake、before_sleep 上的生命周期 Hook。
// StateStore 为必填端口。
type HookRunner struct {
	state  StateStore
	logger *slog.Logger
}

// NewHookRunner 构造 HookRunner。store 为必填；传入 nil 会立即 panic。
func NewHookRunner(store StateStore, logger *slog.Logger) *HookRunner {
	if store == nil {
		panic("core: StateStore is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &HookRunner{
		state:  store,
		logger: logger,
	}
}

// Seed 仅在 ID 尚不存在时写入默认 Hook。
func (r *HookRunner) Seed(ctx context.Context, defaults []HookSpec) error {
	if len(defaults) == 0 {
		return nil
	}
	existing, err := r.List(ctx, "")
	if err != nil {
		return err
	}
	have := make(map[string]struct{}, len(existing))
	for _, h := range existing {
		have[h.ID] = struct{}{}
	}
	for _, h := range defaults {
		if _, ok := have[h.ID]; ok {
			continue
		}
		if err := r.Put(ctx, h); err != nil {
			return err
		}
	}
	return nil
}

// Put 保存或更新一条 Hook 定义。
func (r *HookRunner) Put(ctx context.Context, h HookSpec) error {
	return r.state.PutHook(ctx, h)
}

// Delete 按 ID 删除 Hook。
func (r *HookRunner) Delete(ctx context.Context, id string) error {
	return r.state.DeleteHook(ctx, id)
}

// List 返回指定槽位的 Hook；slot 为空时返回全部，并按 slot、order、id 排序。
func (r *HookRunner) List(ctx context.Context, slot HookSlot) ([]HookSpec, error) {
	return r.state.ListHooks(ctx, slot)
}

// RunSlot 执行挂在 slot 上的全部 Hook，并返回受 maxTotalBytes 限制的合并输出。
// 错误与超时不会中止唤醒，也不会误驳回休眠。
func (r *HookRunner) RunSlot(ctx context.Context, slot HookSlot, vars map[string]any, call ToolCaller, maxTotalBytes int) string {
	hooks, err := r.List(ctx, slot)
	if err != nil {
		r.logger.Warn("core: list hooks failed", "slot", slot, "err", err)
		return ""
	}
	if len(hooks) == 0 || call == nil {
		return ""
	}
	if maxTotalBytes <= 0 {
		maxTotalBytes = defaultHookTotalMaxBytes
	}

	var sections []string
	total := 0
	for _, h := range hooks {
		if ctx.Err() != nil {
			break
		}
		text, used, stop := r.runOneHook(ctx, slot, h, vars, call, maxTotalBytes-total)
		if text != "" {
			sections = append(sections, text)
			total += used
		}
		if stop {
			break
		}
	}
	return strings.Join(sections, "\n\n")
}

// runOneHook 执行单个 Hook，并把错误收敛为可注入文本，避免 Hook 失败中断唤醒。
func (r *HookRunner) runOneHook(ctx context.Context, slot HookSlot, h HookSpec, vars map[string]any, call ToolCaller, remainBytes int) (string, int, bool) {
	timeout := time.Duration(h.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = defaultHookTimeoutMs * time.Millisecond
	}
	maxBytes := h.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultHookMaxBytes
	}

	args, err := RenderJSONTemplate(h.ArgsTemplate, vars)
	if err != nil {
		r.logger.Warn("core: render hook args failed", "hook", h.ID, "slot", slot, "err", err)
		if slot != HookBeforeSleep {
			return "[hook " + h.ID + " error: " + err.Error() + "]", 0, false
		}
		return "", 0, false
	}

	hookCtx, cancel := context.WithTimeout(ctx, timeout)
	res, callErr := call(hookCtx, h.Tool, json.RawMessage(args))
	cancel()

	if callErr != nil {
		r.logger.Warn("core: hook execution failed", "hook", h.ID, "slot", slot, "tool", h.Tool, "err", callErr)
		if slot != HookBeforeSleep {
			return "[hook " + h.ID + " error: " + callErr.Error() + "]", 0, false
		}
		return "", 0, false
	}
	if res.IsError {
		r.logger.Warn("core: hook tool returned error", "hook", h.ID, "slot", slot, "tool", h.Tool, "content", TruncateUTF8(res.Content, 256))
		if slot != HookBeforeSleep {
			return "[hook " + h.ID + " error: " + TruncateUTF8(strings.TrimSpace(res.Content), maxBytes) + "]", 0, false
		}
		return "", 0, false
	}
	text := strings.TrimSpace(res.Content)
	if text == "" {
		return "", 0, false
	}
	text = TruncateUTF8(text, maxBytes)
	if len(text) > remainBytes {
		if remainBytes > 0 {
			return TruncateUTF8(text, remainBytes), remainBytes, true
		}
		return "", 0, true
	}
	return text, len(text), false
}
