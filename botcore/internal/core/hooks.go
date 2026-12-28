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
//
// [StateStore] 为必填端口。
type HookRunner struct {
	state  StateStore
	logger *slog.Logger
}

// NewHookRunner 构造 [HookRunner]。
//
// store 为必填；传入 nil 会立即 panic。logger 为空时使用 slog.Default。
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

// hookSlotInput 汇总一次槽位 Hook 执行所需的上下文，避免 RunSlot 参数超过上限。
type hookSlotInput struct {
	// Slot 是要执行的生命周期槽位。
	Slot HookSlot
	// Vars 是渲染 Hook 参数模板的变量。
	Vars map[string]any
	// Call 执行 Hook 绑定的工具；为空时 RunSlot 直接返回空输出。
	Call ToolCaller
	// MaxTotalBytes 限制该槽位全部 Hook 合并输出；<=0 时使用 defaultHookTotalMaxBytes。
	MaxTotalBytes int
}

// hookRunInput 汇总执行单个 Hook 所需的上下文。
type hookRunInput struct {
	// Slot 决定失败时是否把错误文本注入上下文；before_sleep 失败时不注入，以免误驳回休眠。
	Slot HookSlot
	// Spec 是当前要执行的 Hook 定义。
	Spec HookSpec
	// Vars 是渲染参数模板的变量。
	Vars map[string]any
	// Call 执行 Hook 绑定的工具。
	Call ToolCaller
	// RemainBytes 是该槽位剩余可写入的输出字节数。
	RemainBytes int
}

// hookRunResult 是单个 Hook 的执行结果。
type hookRunResult struct {
	// Text 是可注入本轮上下文的 Hook 输出；空字符串表示无输出。
	Text string
	// Used 是 Text 占用的字节数，用于扣减槽位剩余配额。
	Used int
	// Stop 为 true 表示槽位总输出已达上限，后续 Hook 应停止。
	Stop bool
}

// RunSlot 执行挂在 in.Slot 上的全部 Hook，并返回受 in.MaxTotalBytes 限制的合并输出。
//
// 错误与超时不会中止唤醒，也不会误驳回休眠。
//
// 返回值：
//   - 非空字符串：该槽位可注入本轮上下文的合并文本。
//   - 空字符串：没有可注入文本，或列表/调用失败。
func (r *HookRunner) RunSlot(ctx context.Context, in hookSlotInput) string {
	hooks, err := r.List(ctx, in.Slot)
	if err != nil {
		r.logger.Warn("core: list hooks failed", "slot", in.Slot, "err", err)
		return ""
	}
	if len(hooks) == 0 || in.Call == nil {
		return ""
	}
	maxTotalBytes := in.MaxTotalBytes
	if maxTotalBytes <= 0 {
		maxTotalBytes = defaultHookTotalMaxBytes
	}

	var sections []string
	total := 0
	for _, h := range hooks {
		if ctx.Err() != nil {
			break
		}
		out := r.runOneHook(ctx, hookRunInput{
			Slot:        in.Slot,
			Spec:        h,
			Vars:        in.Vars,
			Call:        in.Call,
			RemainBytes: maxTotalBytes - total,
		})
		if out.Text != "" {
			sections = append(sections, out.Text)
			total += out.Used
		}
		if out.Stop {
			break
		}
	}
	return strings.Join(sections, "\n\n")
}

// runOneHook 执行单个 Hook，并把错误收敛为可注入文本，避免 Hook 失败中断唤醒。
func (r *HookRunner) runOneHook(ctx context.Context, in hookRunInput) hookRunResult {
	h := in.Spec
	timeout := time.Duration(h.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = defaultHookTimeoutMs * time.Millisecond
	}
	maxBytes := h.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultHookMaxBytes
	}

	args, err := RenderJSONTemplate(h.ArgsTemplate, in.Vars)
	if err != nil {
		r.logger.Warn("core: render hook args failed", "hook", h.ID, "slot", in.Slot, "err", err)
		if in.Slot != HookBeforeSleep {
			return hookRunResult{Text: "[hook " + h.ID + " error: " + err.Error() + "]"}
		}
		return hookRunResult{}
	}

	hookCtx, cancel := context.WithTimeout(ctx, timeout)
	res, callErr := in.Call(hookCtx, h.Tool, json.RawMessage(args))
	cancel()

	if callErr != nil {
		r.logger.Warn("core: hook execution failed", "hook", h.ID, "slot", in.Slot, "tool", h.Tool, "err", callErr)
		if in.Slot != HookBeforeSleep {
			return hookRunResult{Text: "[hook " + h.ID + " error: " + callErr.Error() + "]"}
		}
		return hookRunResult{}
	}
	if res.IsError {
		r.logger.Warn("core: hook tool returned error", "hook", h.ID, "slot", in.Slot, "tool", h.Tool, "content", TruncateUTF8(res.Content, 256))
		if in.Slot != HookBeforeSleep {
			return hookRunResult{Text: "[hook " + h.ID + " error: " + TruncateUTF8(strings.TrimSpace(res.Content), maxBytes) + "]"}
		}
		return hookRunResult{}
	}
	text := strings.TrimSpace(res.Content)
	if text == "" {
		return hookRunResult{}
	}
	text = TruncateUTF8(text, maxBytes)
	if len(text) > in.RemainBytes {
		if in.RemainBytes > 0 {
			return hookRunResult{Text: TruncateUTF8(text, in.RemainBytes), Used: in.RemainBytes, Stop: true}
		}
		return hookRunResult{Stop: true}
	}
	return hookRunResult{Text: text, Used: len(text)}
}
