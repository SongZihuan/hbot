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
	// ErrInvalidConfig 表示配置缺少必填项、脚本非法或取值不符合约束。
	ErrInvalidConfig = engine.ErrInvalidConfig
	// ErrBudgetExceeded 表示带外模型调用或 Token 窗口预算已耗尽。
	ErrBudgetExceeded = engine.ErrBudgetExceeded
	// ErrUnsupported 表示请求的功能或协议模式不受支持。
	ErrUnsupported = engine.ErrUnsupported
	// ErrClosed 表示实例已关闭。
	ErrClosed = errors.New("botcore: closed")
)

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
