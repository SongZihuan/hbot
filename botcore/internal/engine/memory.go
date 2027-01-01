package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
	// pinnedMemoryFileName 是每次思考前优先置顶注入的记忆文件名。
	pinnedMemoryFileName = "AGENTS.md"
	// maxPinnedMemoryBytes 限制单次置顶记忆注入的最大字节数。
	maxPinnedMemoryBytes = 8192
)

// memoryService 封装 [storecontract.MemoryStore]，提供思考前上下文快照与内置 memory__* 工具集。
type memoryService struct {
	// store 是长期记忆文档持久化端口。
	store storecontract.MemoryStore
	// logger 用于记录读取快照时的非致命警告。
	logger *slog.Logger
}

// newMemoryService 构造 [memoryService]。
func newMemoryService(store storecontract.MemoryStore, logger *slog.Logger) *memoryService {
	if logger == nil {
		logger = slog.Default()
	}
	return &memoryService{store: store, logger: logger}
}

// ContextSnapshot 返回每次思考前注入到系统提示的记忆快照。
//
// 当记忆目录为空或读取失败时返回空字符串，不会阻断思考。
func (s *memoryService) ContextSnapshot(ctx context.Context) string {
	if s == nil || s.store == nil {
		return ""
	}
	files, err := s.store.ListMemory(ctx)
	if err != nil {
		s.logger.Warn("engine: list memory for snapshot failed", "err", err)
		return ""
	}
	if len(files) == 0 {
		return ""
	}

	pinnedName := findPinnedMemory(files)
	var b strings.Builder
	b.WriteString("[Memory]\n")
	if pinnedName != "" {
		content, rerr := s.store.ReadMemory(ctx, pinnedName, nil)
		if rerr != nil {
			s.logger.Warn("engine: read pinned memory failed", "name", pinnedName, "err", rerr)
		} else if trimmed := strings.TrimSpace(content); trimmed != "" {
			fmt.Fprintf(&b, "Pinned (%s):\n%s\n\n", pinnedName, memoryTruncateUTF8(trimmed, maxPinnedMemoryBytes))
		}
	}
	b.WriteString("Available memory files: ")
	b.WriteString(strings.Join(files, ", "))
	return b.String()
}

// findPinnedMemory 在文件列表中按大小写不敏感查找 [pinnedMemoryFileName]。
func findPinnedMemory(files []string) string {
	for _, f := range files {
		if strings.EqualFold(f, pinnedMemoryFileName) {
			return f
		}
	}
	return ""
}

// ListTools 返回内置记忆工具集的有序说明；超时策略由上层统一补齐为仅允许前台执行。
func (s *memoryService) ListTools() []llmcontract.ToolSpec {
	return []llmcontract.ToolSpec{
		{
			Name:        ToolMemoryRead,
			Description: "Read the exact full content of one or more named Markdown memory files (e.g. AGENTS.md).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"Single document name to read (e.g. AGENTS.md)"},"names":{"type":"array","items":{"type":"string"},"description":"Multiple document names to read in order"}}}`),
		},
		{
			Name:        ToolMemoryWrite,
			Description: "Create or overwrite a named Markdown memory file.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"Document name (e.g. AGENTS.md or prefs.md)"},"content":{"type":"string","description":"Full document content"}},"required":["name","content"]}`),
		},
		{
			Name:        ToolMemoryEdit,
			Description: "Replace an exact text snippet inside an existing named Markdown memory file.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"old_text":{"type":"string"},"new_text":{"type":"string"}},"required":["name","old_text","new_text"]}`),
		},
		{
			Name:        ToolMemoryAppend,
			Description: "Append text to the end of a named Markdown memory file (creating it if missing).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"content":{"type":"string"}},"required":["name","content"]}`),
		},
		{
			Name:        ToolMemorySearch,
			Description: "Search Markdown memory files by keyword.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Space-separated keywords to search for"},"limit":{"type":"integer","description":"Maximum number of matching files to return (default 5)"}},"required":["query"]}`),
		},
		{
			Name:        ToolMemoryList,
			Description: "List all available memory filenames.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		},
		{
			Name:        ToolMemoryDelete,
			Description: "Delete a named Markdown memory file.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
		},
	}
}

// Call 执行内置记忆工具调用。
func (s *memoryService) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	switch call.Name {
	case ToolMemoryRead:
		return s.callRead(ctx, call), nil
	case ToolMemoryWrite:
		return s.callWrite(ctx, call), nil
	case ToolMemoryEdit:
		return s.callEdit(ctx, call), nil
	case ToolMemoryAppend:
		return s.callAppend(ctx, call), nil
	case ToolMemorySearch:
		return s.callSearch(ctx, call), nil
	case ToolMemoryList:
		return s.callList(ctx, call), nil
	case ToolMemoryDelete:
		return s.callDelete(ctx, call), nil
	default:
		return memoryToolErrResult(call, "unknown memory tool "+call.Name), nil
	}
}

// callRead 处理 memory__read 调用。
func (s *memoryService) callRead(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Name  string   `json:"name"`
		Names []string `json:"names"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return memoryToolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	text, err := s.store.ReadMemory(ctx, args.Name, args.Names)
	if err != nil {
		return memoryToolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: text}
}

// callWrite 处理 memory__write 调用。
func (s *memoryService) callWrite(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return memoryToolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	text, err := s.store.WriteMemory(ctx, args.Name, args.Content)
	if err != nil {
		return memoryToolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: text}
}

// callEdit 处理 memory__edit 调用。
func (s *memoryService) callEdit(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args storecontract.MemoryEditInput
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return memoryToolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	text, err := s.store.EditMemory(ctx, args)
	if err != nil {
		return memoryToolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: text}
}

// callAppend 处理 memory__append 调用。
func (s *memoryService) callAppend(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return memoryToolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	text, err := s.store.AppendMemory(ctx, args.Name, args.Content)
	if err != nil {
		return memoryToolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: text}
}

// callSearch 处理 memory__search 调用。
func (s *memoryService) callSearch(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return memoryToolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	hits, err := s.store.SearchMemory(ctx, args.Query, args.Limit)
	if err != nil {
		return memoryToolErrResult(call, err.Error())
	}
	if hits == nil {
		hits = []storecontract.MemoryHit{}
	}
	raw, _ := json.Marshal(hits)
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// callList 处理 memory__list 调用。
func (s *memoryService) callList(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	names, err := s.store.ListMemory(ctx)
	if err != nil {
		return memoryToolErrResult(call, err.Error())
	}
	if names == nil {
		names = []string{}
	}
	raw, _ := json.Marshal(names)
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// callDelete 处理 memory__delete 调用。
func (s *memoryService) callDelete(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return memoryToolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	text, err := s.store.DeleteMemory(ctx, args.Name)
	if err != nil {
		return memoryToolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: text}
}

// memoryToolErrResult 构造记忆工具业务错误结果。
func memoryToolErrResult(call llmcontract.ToolCall, msg string) llmcontract.ToolResult {
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: msg, IsError: true}
}

// memoryTruncateUTF8 按 UTF-8 字符边界截断 s；maxBytes <=0 或未超长时原样返回。
func memoryTruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n...[truncated]"
}
