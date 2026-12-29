package star

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

const (
	// defaultProgramName 是默认持久化主程序名。
	defaultProgramName = "main"
	// toolGetProgram 是读取当前 Starlark 编排源码的工具名。
	toolGetProgram = "harness__get_program"
	// toolSetProgram 是校验、热替换并持久化 Starlark 编排源码的工具名。
	toolSetProgram = "harness__set_program"
)

// ToolsetOptions 配置 [Toolset]，避免在构造函数中传递布尔控制参数。
type ToolsetOptions struct {
	// Store 可选；用于加载与持久化编排源码。
	Store engine.ProgramStore
	// ProgramName 是持久化程序名；为空时默认 "main"。
	ProgramName string
	// DisableSelfWrite 为 true 时不暴露且拒绝 harness__set_program。
	DisableSelfWrite bool
	// Logger 可选；为空时使用 slog.Default。
	Logger *slog.Logger
}

// Toolset 把 [Runtime] 的读取与热替换能力暴露为 [engine.Toolset]。
type Toolset struct {
	// rt 是被管理的并发安全 Starlark 运行时。
	rt *Runtime
	// store 是可选的程序持久化存储。
	store engine.ProgramStore
	// name 是持久化的程序名。
	name string
	// disableSelfWrite 标记是否禁止通过工具修改源码。
	disableSelfWrite bool
	// logger 用于记录加载或持久化警告。
	logger *slog.Logger
}

// NewToolset 构造 [Toolset]。
func NewToolset(rt *Runtime, opts ToolsetOptions) *Toolset {
	name := opts.ProgramName
	if name == "" {
		name = defaultProgramName
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Toolset{
		rt:               rt,
		store:            opts.Store,
		name:             name,
		disableSelfWrite: opts.DisableSelfWrite,
		logger:           logger,
	}
}

// LoadSaved 在装配阶段从 [engine.ProgramStore] 恢复已持久化编排程序；坏脚本仅记警告。
func (t *Toolset) LoadSaved(ctx context.Context) {
	if t.store == nil || t.rt == nil {
		return
	}
	rec, err := t.store.GetProgram(ctx, t.name)
	if err != nil || rec == nil || rec.Source == "" {
		return
	}
	if uerr := t.rt.Update(rec.Source); uerr != nil {
		t.logger.Warn("star: load persisted program failed", "name", t.name, "err", uerr)
	}
}

// ListTools 返回本工具集暴露的编排程序管理工具有序清单。
func (t *Toolset) ListTools() []engine.ToolSpec {
	specs := []engine.ToolSpec{
		{
			Name:        toolGetProgram,
			Description: "Read the active Starlark orchestration program.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		},
	}
	if !t.disableSelfWrite {
		specs = append(specs, engine.ToolSpec{
			Name:        toolSetProgram,
			Description: "Validate, hot-swap, and persist the Starlark orchestration program (must define on_event(state, event)).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"source":{"type":"string"}},"required":["source"]}`),
		})
	}
	return specs
}

// Call 执行 harness__get_program 或 harness__set_program。
func (t *Toolset) Call(ctx context.Context, call engine.ToolCall) (engine.ToolResult, error) {
	switch call.Name {
	case toolGetProgram:
		return engine.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: t.rt.Source()}, nil
	case toolSetProgram:
		if t.disableSelfWrite {
			return toolErr(call, "self-programming is disabled"), nil
		}
		var args struct {
			Source string `json:"source"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return toolErr(call, fmt.Sprintf("invalid arguments JSON: %v", err)), nil
		}
		if err := t.rt.Update(args.Source); err != nil {
			return toolErr(call, fmt.Sprintf("invalid program: %v", err)), nil
		}
		if t.store != nil {
			if _, err := t.store.PutProgram(ctx, t.name, args.Source); err != nil {
				t.logger.Warn("star: persist program failed", "name", t.name, "err", err)
			}
		}
		return engine.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: "program updated"}, nil
	default:
		return toolErr(call, "unknown star tool "+call.Name), nil
	}
}

// toolErr 构造业务错误工具结果。
func toolErr(call engine.ToolCall, msg string) engine.ToolResult {
	return engine.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: msg, IsError: true}
}
