package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	"github.com/SongZihuan/hbot/botcore/internal/engine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// refreshTools 分页拉取端点工具并替换注册表中该端点的条目。
func (h *Hub) refreshTools(ctx context.Context, endpointID string, cs *mcp.ClientSession) error {
	var specs []llmcontract.ToolSpec
	cursor := ""
	for {
		res, err := cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return err
		}
		for _, t := range res.Tools {
			var schema json.RawMessage
			if t.InputSchema != nil {
				if raw, err := json.Marshal(t.InputSchema); err == nil {
					schema = raw
				}
			}
			specs = append(specs, llmcontract.ToolSpec{
				Name:        t.Name,
				Description: t.Description,
				InputSchema: schema,
			})
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	h.registry.ReplaceEndpointTools(endpointID, specs)
	return nil
}

// ListTools 返回跨端点发现的全部限定工具，实现 [engine.Toolset]。
func (h *Hub) ListTools() []llmcontract.ToolSpec {
	return h.registry.ToolSpecs()
}

// Call 在所属 MCP 端点上执行一次工具调用，实现 [engine.Toolset]。
func (h *Hub) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	res, err := h.CallTool(ctx, call.Name, call.Arguments)
	if err != nil {
		return llmcontract.ToolResult{}, err
	}
	res.ToolCallID = call.ID
	return res, nil
}

// CallTool 在所属 MCP 端点上调用限定名工具。
//
// 入参 JSON 非法时返回 IsError 结果，而不是 error，避免把协议错误直接抛给模型循环。
func (h *Hub) CallTool(ctx context.Context, qualifiedName string, args []byte) (llmcontract.ToolResult, error) {
	binding, err := h.registry.Resolve(qualifiedName)
	if err != nil {
		return llmcontract.ToolResult{}, err
	}
	h.mu.RLock()
	handle, ok := h.handles[binding.EndpointID]
	h.mu.RUnlock()
	if !ok {
		return llmcontract.ToolResult{}, fmt.Errorf("%w: endpoint %s not connected", engine.ErrNotFound, binding.EndpointID)
	}

	var parsedArgs any = map[string]any{}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &parsedArgs); err != nil {
			return llmcontract.ToolResult{
				Name:    qualifiedName,
				Content: fmt.Sprintf("invalid tool arguments JSON: %v", err),
				IsError: true,
			}, nil
		}
	}

	res, err := handle.session.CallTool(ctx, &mcp.CallToolParams{
		Name:      binding.OriginalName,
		Arguments: parsedArgs,
	})
	if err != nil {
		return llmcontract.ToolResult{}, err
	}
	return llmcontract.ToolResult{
		Name:    qualifiedName,
		Content: extractToolText(res),
		IsError: res.IsError,
	}, nil
}

// extractToolText 把 MCP 工具结果压成模型可读文本。
func extractToolText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
			continue
		}
		if raw, err := json.Marshal(c); err == nil {
			parts = append(parts, string(raw))
		}
	}
	if len(parts) == 0 && res.StructuredContent != nil {
		if raw, err := json.Marshal(res.StructuredContent); err == nil {
			return string(raw)
		}
	}
	return strings.Join(parts, "\n")
}
