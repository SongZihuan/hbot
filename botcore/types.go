package botcore

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
	mcpclient "github.com/SongZihuan/hbot/botcore/internal/mcp"
)

// 对外公开的哨兵错误，直接复用核心域定义并通过 errors.Is 透传。
var (
	// ErrNotFound 表示目标资源、端点或工具不存在。
	ErrNotFound = engine.ErrNotFound
	// ErrInvalidConfig 表示配置缺少必填项或取值不符合约束。
	ErrInvalidConfig = engine.ErrInvalidConfig
	// ErrBudgetExceeded 表示带外模型调用或 Token 窗口预算已耗尽。
	ErrBudgetExceeded = engine.ErrBudgetExceeded
	// ErrUnsupported 表示请求的功能或协议模式不受支持。
	ErrUnsupported = engine.ErrUnsupported
	// ErrAlreadyRunning 表示引擎正在运行中，禁止并发重复启动。
	ErrAlreadyRunning = engine.ErrAlreadyRunning
	// ErrClosed 表示实例已关闭。
	ErrClosed = errors.New("botcore: closed")
)

// MemoryStore 是长期记忆持久化存储的公开端口别名。
type MemoryStore = engine.MemoryStore

// MemoryHit 是记忆关键词检索命中项的公开类型别名。
type MemoryHit = engine.MemoryHit

// MemoryEditInput 是记忆片段精确替换输入的公开类型别名。
type MemoryEditInput = engine.MemoryEditInput

// TodoStore 是待办任务持久化存储的公开端口别名。
type TodoStore = engine.TodoStore

// TodoItem 是待办任务卡片的公开类型别名。
type TodoItem = engine.TodoItem

// TodoCreateInput 是新建待办任务入参的公开类型别名。
type TodoCreateInput = engine.TodoCreateInput

// TodoUpdateInput 是更新待办任务补丁入参的公开类型别名。
type TodoUpdateInput = engine.TodoUpdateInput

// EmbeddedMCPServer 是可选进程内 MCP 端点的公开接口。
type EmbeddedMCPServer interface {
	Name() string
	ServeStream(ctx context.Context, rw io.ReadWriteCloser) error
}

// HTTPAuthInjector 在 HTTP 传输边界注入凭据，避免密钥进入模型上下文。
type HTTPAuthInjector interface {
	RoundTripper(base http.RoundTripper) http.RoundTripper
}

// EndpointKind 标识 MCP 端点的连接方式。
type EndpointKind = mcpclient.EndpointKind

const (
	// EndpointHTTP 表示通过 HTTP/SSE 连接的 MCP 端点。
	EndpointHTTP = mcpclient.EndpointHTTP
	// EndpointStdio 表示通过标准输入输出拉起的 MCP 端点。
	EndpointStdio = mcpclient.EndpointStdio
	// EndpointEmbedded 表示通过进程内字节流挂载的 MCP 端点。
	EndpointEmbedded = mcpclient.EndpointEmbedded
)
