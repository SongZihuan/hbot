package botcore

import (
	"context"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
)

// mcpToolsetAdapter 把 [mcpcontract.Toolset] 包装为使用 common/llm 类型的 [toolset]。
type mcpToolsetAdapter struct {
	// inner 是被包装的 MCP 端点工具集。
	inner mcpcontract.Toolset
}

// adaptMCPToolset 把 [mcpcontract.Toolset] 适配为根包内部统一的 [toolset]。
//
// 仅做字段照抄转换，不附加任何业务逻辑；ts 为 nil 时返回 nil。
func adaptMCPToolset(ts mcpcontract.Toolset) toolset {
	if ts == nil {
		return nil
	}
	return mcpToolsetAdapter{inner: ts}
}

// ListTools 把 MCP 工具定义逐字段转换为 [llmcontract.ToolSpec]。
func (a mcpToolsetAdapter) ListTools() []llmcontract.ToolSpec {
	src := a.inner.ListTools()
	if src == nil {
		return nil
	}
	out := make([]llmcontract.ToolSpec, len(src))
	for i, spec := range src {
		out[i] = llmcontract.ToolSpec{
			Name:        spec.Name,
			Description: spec.Description,
			InputSchema: spec.InputSchema,
		}
	}
	return out
}

// Call 把 [llmcontract.ToolCall] 转为 [mcpcontract.ToolCall] 执行，并将结果逐字段转回 [llmcontract.ToolResult]。
func (a mcpToolsetAdapter) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	res, err := a.inner.Call(ctx, mcpcontract.ToolCall{
		ID:        call.ID,
		Name:      call.Name,
		Arguments: call.Arguments,
	})
	if err != nil {
		return llmcontract.ToolResult{}, err
	}
	return llmcontract.ToolResult{
		ToolCallID: res.ToolCallID,
		Name:       res.Name,
		Content:    res.Content,
		IsError:    res.IsError,
	}, nil
}
