package memory

import (
	"context"
	"encoding/json"
	"fmt"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
	// ToolRead 是读取一篇或多篇记忆文档的内置工具名。
	ToolRead = "memory__read"
	// ToolWrite 是创建或覆盖记忆文档的内置工具名。
	ToolWrite = "memory__write"
	// ToolEdit 是精确替换记忆文档片段的内置工具名。
	ToolEdit = "memory__edit"
	// ToolAppend 是向记忆文档末尾追加内容的内置工具名。
	ToolAppend = "memory__append"
	// ToolSearch 是按关键词检索记忆文档的内置工具名。
	ToolSearch = "memory__search"
	// ToolList 是列出所有记忆文档名的内置工具名。
	ToolList = "memory__list"
	// ToolDelete 是删除指定记忆文档的内置工具名。
	ToolDelete = "memory__delete"
)

// ListTools 返回内置记忆工具集的有序说明；超时策略由上层统一补齐为仅允许前台执行。
func (s *Service) ListTools() []llmcontract.ToolSpec {
	return []llmcontract.ToolSpec{
		{
			Name:        ToolRead,
			Description: "Read the exact full content of one or more named Markdown memory files (e.g. AGENTS.md).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"Single document name to read (e.g. AGENTS.md)"},"names":{"type":"array","items":{"type":"string"},"description":"Multiple document names to read in order"}}}`),
		},
		{
			Name:        ToolWrite,
			Description: "Create or overwrite a named Markdown memory file.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"Document name (e.g. AGENTS.md or prefs.md)"},"content":{"type":"string","description":"Full document content"}},"required":["name","content"]}`),
		},
		{
			Name:        ToolEdit,
			Description: "Replace an exact text snippet inside an existing named Markdown memory file.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"old_text":{"type":"string"},"new_text":{"type":"string"}},"required":["name","old_text","new_text"]}`),
		},
		{
			Name:        ToolAppend,
			Description: "Append text to the end of a named Markdown memory file (creating it if missing).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"content":{"type":"string"}},"required":["name","content"]}`),
		},
		{
			Name:        ToolSearch,
			Description: "Search Markdown memory files by keyword.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Space-separated keywords to search for"},"limit":{"type":"integer","description":"Maximum number of matching files to return (default 5)"}},"required":["query"]}`),
		},
		{
			Name:        ToolList,
			Description: "List all available memory filenames.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		},
		{
			Name:        ToolDelete,
			Description: "Delete a named Markdown memory file.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
		},
	}
}

// Call 执行内置记忆工具调用。
func (s *Service) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	switch call.Name {
	case ToolRead:
		return s.callRead(ctx, call), nil
	case ToolWrite:
		return s.callWrite(ctx, call), nil
	case ToolEdit:
		return s.callEdit(ctx, call), nil
	case ToolAppend:
		return s.callAppend(ctx, call), nil
	case ToolSearch:
		return s.callSearch(ctx, call), nil
	case ToolList:
		return s.callList(ctx, call), nil
	case ToolDelete:
		return s.callDelete(ctx, call), nil
	default:
		return toolErrResult(call, "unknown memory tool "+call.Name), nil
	}
}

// callRead 处理 memory__read 调用。
func (s *Service) callRead(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Name  string   `json:"name"`
		Names []string `json:"names"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	text, err := s.store.ReadMemory(ctx, args.Name, args.Names)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: text}
}

// callWrite 处理 memory__write 调用。
func (s *Service) callWrite(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	text, err := s.store.WriteMemory(ctx, args.Name, args.Content)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: text}
}

// callEdit 处理 memory__edit 调用。
func (s *Service) callEdit(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args storecontract.MemoryEditInput
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	text, err := s.store.EditMemory(ctx, args)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: text}
}

// callAppend 处理 memory__append 调用。
func (s *Service) callAppend(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	text, err := s.store.AppendMemory(ctx, args.Name, args.Content)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: text}
}

// callSearch 处理 memory__search 调用。
func (s *Service) callSearch(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	hits, err := s.store.SearchMemory(ctx, args.Query, args.Limit)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if hits == nil {
		hits = []storecontract.MemoryHit{}
	}
	raw, _ := json.Marshal(hits)
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// callList 处理 memory__list 调用。
func (s *Service) callList(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	names, err := s.store.ListMemory(ctx)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if names == nil {
		names = []string{}
	}
	raw, _ := json.Marshal(names)
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// callDelete 处理 memory__delete 调用。
func (s *Service) callDelete(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	text, err := s.store.DeleteMemory(ctx, args.Name)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: text}
}

// toolErrResult 构造记忆工具业务错误结果。
func toolErrResult(call llmcontract.ToolCall, msg string) llmcontract.ToolResult {
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: msg, IsError: true}
}
