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

func (e *Engine) toolExists(ctx context.Context, name string) bool {
	for _, t := range e.listAllTools(ctx) {
		if t.Name == name {
			return true
		}
	}
	return false
}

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
