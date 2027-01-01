package localipc

import (
	"context"
	"errors"
	"net/http"
	"time"
)

const (
	// dirMode 是套接字所在目录的默认权限。
	dirMode = 0o700
	// fileMode 是套接字与锁文件的默认权限。
	fileMode = 0o600
	// DefaultTimeout 是客户端未指定超时时使用的默认请求超时。
	DefaultTimeout = 5 * time.Second
	// shutdownTimeout 是服务端关闭时等待 HTTP 与停机钩子退出的最长时长。
	shutdownTimeout = 10 * time.Second
)

var (
	// ErrAlreadyRunning 表示已有其他进程持有该套接字的单实例锁。
	ErrAlreadyRunning = errors.New("localipc: instance already running")
	// ErrNotRunning 表示客户端无法连接到目标控制套接字。
	ErrNotRunning = errors.New("localipc: socket not available")
)

// Status 描述 GET /status 返回的默认控制面状态载荷。
type Status struct {
	// OK 表示控制服务端已就绪。
	OK bool `json:"ok"`
	// PID 是当前服务进程的操作系统进程号。
	PID int `json:"pid"`
}

// Options 配置 [Server] 的监听路径、附加路由、停机回调与状态回调。
type Options struct {
	// SocketPath 是 Unix 域套接字文件路径，必填。
	SocketPath string
	// Handler 是挂载到控制面根路径下的附加 HTTP 处理器；为空时仅提供内置状态与停止接口。
	Handler http.Handler
	// OnShutdown 在 HTTP 服务优雅关闭后执行，用于联动停止宿主组件。
	OnShutdown func(context.Context) error
	// StatusFunc 自定义 GET /status 的响应体；为空时返回包含进程号的 [Status]。
	StatusFunc func() any
}
