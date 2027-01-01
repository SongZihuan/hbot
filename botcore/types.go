package botcore

import (
	"context"
	"errors"
	"io"
	"net/http"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/internal/engine"
	mcpclient "github.com/SongZihuan/hbot/botcore/mcp"
)

// 对外公开的哨兵错误，直接复用核心域定义并通过 errors.Is 透传。
var (
	// ErrNotFound 表示目标资源、端点或工具不存在。
	ErrNotFound = engine.ErrNotFound
	// ErrInvalidConfig 表示配置缺少必填项或取值不符合约束。
	ErrInvalidConfig = engine.ErrInvalidConfig
	// ErrUnsupported 表示请求的功能或协议模式不受支持。
	ErrUnsupported = engine.ErrUnsupported
	// ErrAlreadyRunning 表示引擎正在运行中，禁止并发重复启动。
	ErrAlreadyRunning = engine.ErrAlreadyRunning
	// ErrClosed 表示实例已关闭。
	ErrClosed = errors.New("botcore: closed")
)

// TodoStatus 是待办条目生命周期状态的公开类型别名。
type TodoStatus = storecontract.TodoStatus

const (
	// TodoPending 表示当前仍待处理的条目。
	TodoPending = storecontract.TodoPending
	// TodoDone 表示已办完的条目。
	TodoDone = storecontract.TodoDone
	// TodoAbandoned 表示已放弃的条目。
	TodoAbandoned = storecontract.TodoAbandoned
	// TodoDeferred 表示已推迟到未来唤醒的条目。
	TodoDeferred = storecontract.TodoDeferred
)

// ToolTimeoutPolicy 是工具前后台超时策略的公开类型别名。
type ToolTimeoutPolicy = llmcontract.ToolTimeoutPolicy

// BackgroundTimeoutUnlimited 表示后台任务不设超时上限，直至完成或被模型取消。
const BackgroundTimeoutUnlimited = llmcontract.BackgroundTimeoutUnlimited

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
