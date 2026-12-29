package star

import (
	"errors"
	"fmt"
	"sync"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

const (
	// defaultMaxSteps 是单次 Starlark 编译或求值的默认最大执行步数。
	defaultMaxSteps uint64 = 50000
	// entryFuncName 是编排脚本必须导出的入口函数名。
	entryFuncName = "on_event"
)

// 本包导出的哨兵错误；[ErrInvalidScript] 包装 [engine.ErrInvalidConfig] 供根包直接透传。
var (
	// ErrInvalidScript 表示脚本存在语法错误、缺少 on_event 入口或返回值结构非法。
	ErrInvalidScript = errors.Join(engine.ErrInvalidConfig, errors.New("star: invalid script"))
	// ErrExecFailed 表示脚本执行期出错或超出步数上限。
	ErrExecFailed = errors.New("star: execution failed")
)

// DefaultSource 是内置默认编排程序，实现基础 O/T/A 屏障、休眠门禁与动作超时取消。
const DefaultSource = `def on_event(state, event):
    kind = event["kind"]
    if kind == "external":
        if not state["thinking"] and state["active_actions"] == 0:
            return [{"kind": "think"}]
        return []
    if kind == "think_done":
        calls = event["tool_calls"]
        if len(calls) > 0:
            return [
                {"kind": "act", "call_id": tc["id"], "tool": tc["name"], "args": tc["arguments"]}
                for tc in calls
            ]
        if len(state["unread_ids"]) > 0 and state["gate_rejects"] < 2:
            return [
                {
                    "kind": "note",
                    "text": "` + engine.SleepGateMarker + `\nUnread inbox events remain unacknowledged: "
                    + str(state["unread_ids"])
                    + ". Call ` + engine.ToolInboxMarkRead + ` with their inbox_id before finishing.",
                },
                {"kind": "think"},
            ]
        if state["pending_count"] > 0:
            return [{"kind": "think"}]
        return [{"kind": "compact"}]
    if kind == "action_done" or kind == "action_failed":
        if state["active_actions"] == 0 and not state["thinking"]:
            return [{"kind": "think"}]
        return []
    if kind == "internal":
        if event["name"] == "` + engine.EventNameKick + `" and not state["thinking"] and state["active_actions"] == 0:
            if len(state["unread_ids"]) > 0 or state["pending_count"] > 0:
                return [{"kind": "think"}]
        if event["name"] == "` + engine.EventNameActionTimeout + `" and event["call_id"] != "":
            return [{"kind": "cancel_action", "call_id": event["call_id"]}]
    return []
`

// Runtime 持有已编译冻结的 Starlark 编排程序，实现 [engine.Program] 并支持并发安全求值。
//
// 由 [New] 构造，运行期可通过 [Runtime.Update] 原子替换脚本。
type Runtime struct {
	// mu 保护热替换期间对 source 与 onEvent 的并发读写。
	mu sync.RWMutex
	// source 保存当前生效的 Starlark 源码，供查询或持久化。
	source string
	// maxSteps 限制每次编译与求值的最大 Starlark 执行步数。
	maxSteps uint64
	// onEvent 是编译冻结后的入口函数 on_event(state, event)。
	onEvent starlark.Callable
}

// New 编译并冻结 source，返回可执行 [Runtime]。
//
// 参数：
//   - source：Starlark 源码；为空时默认使用 [DefaultSource]。
//   - maxSteps：单次编译或求值步数上限；为 0 时默认 [defaultMaxSteps]。
func New(source string, maxSteps uint64) (*Runtime, error) {
	if source == "" {
		source = DefaultSource
	}
	if maxSteps == 0 {
		maxSteps = defaultMaxSteps
	}
	fn, err := compileProgram(source, maxSteps)
	if err != nil {
		return nil, err
	}
	return &Runtime{source: source, maxSteps: maxSteps, onEvent: fn}, nil
}

// Validate 校验 source 的语法与 on_event 入口合法性。
//
// 仅做限步编译检查，不产生副作用；不合法时返回 [ErrInvalidScript]。
func Validate(source string) error {
	_, err := compileProgram(source, defaultMaxSteps)
	return err
}

// compileProgram 在限步线程上加载脚本、校验 on_event 并冻结全局环境。
func compileProgram(source string, maxSteps uint64) (starlark.Callable, error) {
	thread := &starlark.Thread{Name: "compile"}
	thread.SetMaxExecutionSteps(maxSteps)
	opts := &syntax.FileOptions{}
	globals, err := starlark.ExecFileOptions(opts, thread, "harness.star", source, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidScript, err)
	}
	raw, ok := globals[entryFuncName]
	if !ok {
		return nil, fmt.Errorf("%w: missing %s(state, event)", ErrInvalidScript, entryFuncName)
	}
	fn, ok := raw.(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("%w: %s is not callable", ErrInvalidScript, entryFuncName)
	}
	globals.Freeze()
	return fn, nil
}

// Source 返回当前生效的 Starlark 源码。
func (r *Runtime) Source() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.source
}

// Update 编译新脚本并原子替换当前入口函数。
//
// 编译失败时返回 [ErrInvalidScript]，不会覆盖当前正在生效的脚本。
func (r *Runtime) Update(source string) error {
	r.mu.RLock()
	maxSteps := r.maxSteps
	r.mu.RUnlock()
	fn, err := compileProgram(source, maxSteps)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.source = source
	r.onEvent = fn
	r.mu.Unlock()
	return nil
}

// Decide 在限步线程中执行 on_event(state, event)，并解码返回的 [engine.Directive] 列表。
//
// 实现 [engine.Program]。传入的 [engine.StateView] 与 [engine.Event] 会被转为冻结字典，
// 防止脚本修改输入状态；执行异常或超步数时返回 [ErrExecFailed]；返回结构非法时返回 [ErrInvalidScript]。
func (r *Runtime) Decide(state engine.StateView, ev engine.Event) ([]engine.Directive, error) {
	r.mu.RLock()
	fn := r.onEvent
	maxSteps := r.maxSteps
	r.mu.RUnlock()

	thread := &starlark.Thread{Name: "eval"}
	thread.SetMaxExecutionSteps(maxSteps)
	res, err := starlark.Call(thread, fn, starlark.Tuple{stateToDict(state), eventToDict(ev)}, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrExecFailed, err)
	}
	return decodeDirectives(res)
}
