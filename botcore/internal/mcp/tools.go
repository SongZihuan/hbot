package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// refreshTools 分页拉取端点工具并替换注册表中该端点的条目。
func (h *Hub) refreshTools(ctx context.Context, endpointID string, cs *mcp.ClientSession) error {
	var specs []core.ToolSpec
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
			specs = append(specs, core.ToolSpec{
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

// ListTools 返回跨端点发现的全部限定工具。
func (h *Hub) ListTools() []core.ToolSpec {
	return h.registry.ToolSpecs()
}

// CallTool 在所属 MCP 端点上调用限定名工具。
//
// 入参 JSON 非法时返回 IsError 结果，而不是 error，避免把协议错误直接抛给模型循环。
func (h *Hub) CallTool(ctx context.Context, qualifiedName string, args []byte) (core.ToolResult, error) {
	binding, err := h.registry.Resolve(qualifiedName)
	if err != nil {
		return core.ToolResult{}, err
	}
	h.mu.RLock()
	handle, ok := h.handles[binding.EndpointID]
	h.mu.RUnlock()
	if !ok {
		return core.ToolResult{}, fmt.Errorf("%w: endpoint %s not connected", core.ErrNotFound, binding.EndpointID)
	}

	var parsedArgs any = map[string]any{}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &parsedArgs); err != nil {
			return core.ToolResult{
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
		return core.ToolResult{}, err
	}
	return core.ToolResult{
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
