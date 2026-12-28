package core

import (
	"context"
	"sort"
	"strings"
)

// ListTools 返回全部对外工具：外部 MCP 工具、内核元工具与 Routine。
func (e *Engine) ListTools() []ToolSpec {
	return e.listAllTools(context.Background())
}

// listAllTools 汇总 MCP 工具、内核元工具与 Routine，并按名称排序保证稳定暴露。
func (e *Engine) listAllTools(ctx context.Context) []ToolSpec {
	var out []ToolSpec
	if e.hub != nil {
		out = append(out, e.hub.ListTools()...)
	}
	out = append(out, e.metaToolSpecs()...)
	out = append(out, e.routines.ToolSpecs(ctx)...)
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

// toolExists 判断限定名工具当前是否可调用，供 Hook 挂载校验。
func (e *Engine) toolExists(ctx context.Context, name string) bool {
	for _, t := range e.listAllTools(ctx) {
		if t.Name == name {
			return true
		}
	}
	return false
}

// callAnyTool 按元工具、Routine、MCP 的顺序路由一次工具调用。
//
// 参数：
//   - markTurnRead：inbox__mark_read 成功后的回调，用于把本轮未读集合与落盘状态对齐。
func (e *Engine) callAnyTool(ctx context.Context, name string, args []byte, markTurnRead func([]int64)) (ToolResult, error) {
	if isMetaTool(name) {
		return e.callMetaTool(ctx, name, args, markTurnRead)
	}
	if strings.HasPrefix(name, routinePrefix) {
		return e.routines.Execute(ctx, name, args, func(subCtx context.Context, subName string, subArgs []byte) (ToolResult, error) {
			return e.callAnyTool(subCtx, subName, subArgs, markTurnRead)
		})
	}
	if e.hub == nil {
		return ToolResult{Name: name, Content: "no MCP hub configured", IsError: true}, nil
	}
	return e.hub.CallTool(ctx, name, args)
}
