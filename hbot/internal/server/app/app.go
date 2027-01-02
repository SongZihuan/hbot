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
	"sync"
	"sync/atomic"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/localipc"
	commonopsapi "github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
	"github.com/kardianos/service"
	"github.com/thejerf/suture/v4"
)

// supervisorStopTimeout 是宿主 suture 监督树在退出时等待全部服务停止的最长时长。
const supervisorStopTimeout = 20 * time.Second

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

// Run 使用统一的 suture/v4 宿主监督树平级托管本机控制套接字、Ops HTTP 服务与全部 Bot 实例。
//
// 启动前先抢占 `control.sock` 单实例文件锁，避免重复实例触碰数据库或监听端口。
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

	var activePair atomic.Pointer[opsapi.PairManager]
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	ipc, err := localipc.Listen(localipc.Options{
		SocketPath: SocketPath(home),
		Handler:    buildControlMux(&activePair),
		OnShutdown: func(context.Context) error {
			cancelRun()
			return nil
		},
	})
	if err != nil {
		return err
	}
	defer func() { _ = ipc.Close() }()

	sup := suture.New("hbot", suture.Spec{
		Timeout:   supervisorStopTimeout,
		EventHook: newSutureEventHook(logger),
	})
	rt, err := botruntime.New(botruntime.Options{
		HomeDir:    home,
		ConfigPath: configPath,
		LogWriter:  logWriter,
		Supervisor: sup,
	})
	if err != nil {
		return err
	}
	defer func() { _ = rt.Close() }()

	tokens, err := opsapi.OpenTokenStore(rt.Config().OpsTokensPath())
	if err != nil {
		return err
	}
	pair := opsapi.NewPairManager(tokens)
	activePair.Store(pair)
	defer activePair.Store(nil)

	var (
		asyncMu   sync.Mutex
		asyncErrs []error
	)
	recordErr := func(e error) {
		if e == nil {
			return
		}
		asyncMu.Lock()
		asyncErrs = append(asyncErrs, e)
		asyncMu.Unlock()
	}

	sup.Add(&localIPCService{ipc: ipc, recordErr: recordErr})
	sup.Add(newOpsHTTPService(opsServiceOptions{
		rt:        rt,
		tokens:    tokens,
		pair:      pair,
		home:      home,
		logger:    logger,
		recordErr: recordErr,
	}))
	if err := rt.Start(runCtx); err != nil {
		return err
	}

	serveErr := sup.Serve(runCtx)
	if runCtx.Err() != nil {
		serveErr = stripCancelErr(serveErr, context.Canceled, context.DeadlineExceeded)
	}
	activePair.Store(nil)
	rtCloseErr := rt.Close()
	ipcCloseErr := ipc.Close()

	asyncMu.Lock()
	errs := append([]error{serveErr}, asyncErrs...)
	asyncMu.Unlock()
	errs = append(errs, rtCloseErr, ipcCloseErr)
	return errors.Join(errs...)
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
