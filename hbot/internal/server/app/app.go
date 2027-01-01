package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/SongZihuan/hbot/hbot/internal/common/localipc"
	commonopsapi "github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
	"github.com/kardianos/service"
)

// ResolveHome 解析并返回宿主根目录的绝对路径。
func ResolveHome(explicit string) (string, error) {
	homeDir, _, err := config.ResolvePaths(explicit, "")
	if err != nil {
		return "", err
	}
	return filepath.Abs(homeDir)
}

// SocketPath 返回宿主根目录下的本机控制套接字路径 `control.sock`。
func SocketPath(home string) string { return filepath.Join(home, "control.sock") }

// LogPath 返回宿主根目录下的守护进程日志文件路径 `server.log`。
func LogPath(home string) string { return filepath.Join(home, "server.log") }

// ipcClient 创建一个拨号到 home 下 `control.sock` 的本地控制面客户端。
func ipcClient(home string) *localipc.Client {
	return localipc.NewClient(SocketPath(home), 0)
}

// Pair 通过本机 `control.sock` 向运行中的服务端申请一次性内存配对码。
func Pair(ctx context.Context, home string, req commonopsapi.PairIssueRequest) (commonopsapi.PairIssueResponse, error) {
	var res commonopsapi.PairIssueResponse
	err := ipcClient(home).DoJSON(ctx, localipc.JSONRequest{
		Method: http.MethodPost,
		Path:   "/pair",
		In:     req,
		Out:    &res,
	})
	return res, err
}

// Run 同时启动本机控制套接字、botruntime 运行时与可选的 Ops HTTP 控制面，直至收到停止信号。
func Run(ctx context.Context, home, configPath string, logWriter io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("app: create home dir: %w", err)
	}
	if logWriter == nil {
		logWriter = os.Stderr
	}

	var activePair atomic.Pointer[opsapi.PairManager]
	controlMux := buildControlMux(&activePair)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	serverDone := make(chan struct{})
	var serverErr error

	ipc, err := localipc.Listen(localipc.Options{
		SocketPath: SocketPath(home),
		Handler:    controlMux,
		OnShutdown: func(context.Context) error {
			cancel()
			<-serverDone
			return serverErr
		},
	})
	if err != nil {
		return err
	}

	ipcErr := make(chan error, 1)
	go func() { ipcErr <- ipc.Serve(ctx) }()

	go func() {
		defer close(serverDone)
		serverErr = runServer(runCtx, serverRunOptions{
			home:       home,
			configPath: configPath,
			logWriter:  logWriter,
			activePair: &activePair,
		})
	}()

	select {
	case err := <-ipcErr:
		cancel()
		<-serverDone
		return errors.Join(err, serverErr)
	case <-serverDone:
		_ = ipc.Close()
		return errors.Join(serverErr, <-ipcErr)
	}
}

// buildControlMux 装配挂载在 `control.sock` 上的本机配对路由。
func buildControlMux(activePair *atomic.Pointer[opsapi.PairManager]) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /pair", func(w http.ResponseWriter, r *http.Request) {
		pm := activePair.Load()
		if pm == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"pairing is not ready"}`))
			return
		}
		pm.HandleControlIssue(w, r)
	})
	return mux
}

// RunForeground 在交互终端下直接运行 [Run]；在 launchd/systemd 托管启动时通过系统服务框架运行。
func RunForeground(ctx context.Context, home, configPath string) error {
	if service.Interactive() {
		return Run(ctx, home, configPath, os.Stderr)
	}
	svc, err := newService(home, configPath, ctx)
	if err != nil {
		return err
	}
	return svc.Run()
}
