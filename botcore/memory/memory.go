package memory

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
	// pinnedMemoryFileName 是每次思考前优先置顶注入的记忆文件名。
	pinnedMemoryFileName = "AGENTS.md"
	// maxPinnedMemoryBytes 限制单次置顶记忆注入的最大字节数。
	maxPinnedMemoryBytes = 8192
)

// Service 封装 [storecontract.MemoryStore]，提供思考前上下文快照与内置 memory__* 工具集。
type Service struct {
	// store 是长期记忆文档持久化端口。
	store storecontract.MemoryStore
	// logger 用于记录读取快照时的非致命警告。
	logger *slog.Logger
}

// New 构造 [Service]。
func New(store storecontract.MemoryStore, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{store: store, logger: logger}
}

// ContextSnapshot 返回每次思考前注入到系统提示的记忆快照。
//
// 当记忆目录为空或读取失败时返回空字符串，不会阻断思考。
func (s *Service) ContextSnapshot(ctx context.Context) string {
	if s == nil || s.store == nil {
		return ""
	}
	files, err := s.store.ListMemory(ctx)
	if err != nil {
		s.logger.Warn("memory: list memory for snapshot failed", "err", err)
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
			s.logger.Warn("memory: read pinned memory failed", "name", pinnedName, "err", rerr)
		} else if trimmed := strings.TrimSpace(content); trimmed != "" {
			fmt.Fprintf(&b, "Pinned (%s):\n%s\n\n", pinnedName, truncateUTF8(trimmed, maxPinnedMemoryBytes))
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

// truncateUTF8 按 UTF-8 字符边界截断 s；maxBytes <=0 或未超长时原样返回。
func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n...[truncated]"
}
