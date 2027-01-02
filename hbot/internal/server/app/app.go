package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/localipc"
	commonopsapi "github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
	"github.com/kardianos/service"
)

// supervisorStopTimeout 是宿主 suture 监督树在退出时等待全部服务停止的告警阈值；
// 超期后仅记录警告日志并继续等待所有 Bot 真正退出。定义为包内变量以便内部测试临时改短。
var supervisorStopTimeout = 20 * time.Second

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

// Run 在 suture/v4 托管树之外运行本机控制套接字，并用同一宿主监督树平级托管 Ops HTTP 服务与全部 Bot 实例。
//
// 启动前先抢占 `control.sock` 单实例文件锁，避免重复实例触碰数据库或监听端口。
// 收到 POST /stop、退出信号或外部 ctx 取消后，先停止监督树内的 Ops HTTP 与全部 Bot，
// 再等待 [botruntime.Runtime.Close] 释放密钥库等资源完成，最后才关闭本机 IPC、删除 `control.sock` 并释放单实例锁。
// ctx 正常取消且所有关闭步骤成功时返回 nil；任意运行或关闭步骤出错时返回真实错误。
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
	logger := slog.New(slog.NewTextHandler(logWriter, &slog.HandlerOptions{Level: slog.LevelInfo}))

	var (
		activePair atomic.Pointer[opsapi.PairManager]
		hostErr    error
	)
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	hostDone := make(chan struct{})

	ipc, err := localipc.Listen(localipc.Options{
		SocketPath: SocketPath(home),
		Handler:    buildControlMux(&activePair),
		OnShutdown: func(context.Context) error {
			// 等待托管树停止与 Runtime.Close 完成后再放行 Server.Close 删除套接字并解锁。
			cancelRun()
			<-hostDone
			return nil
		},
	})
	if err != nil {
		return err
	}

	ipcErrCh := make(chan error, 1)
	go func() {
		ipcErrCh <- ipc.Serve(ctx)
	}()
	go func() {
		defer close(hostDone)
		hostErr = runHost(runCtx, hostRunOptions{
			home:       home,
			configPath: configPath,
			logWriter:  logWriter,
			logger:     logger,
			activePair: &activePair,
		})
	}()

	select {
	case ipcErr := <-ipcErrCh:
		cancelRun()
		<-hostDone
		return errors.Join(hostErr, ipcErr)
	case <-hostDone:
		_ = ipc.Close()
		return errors.Join(hostErr, <-ipcErrCh)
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
