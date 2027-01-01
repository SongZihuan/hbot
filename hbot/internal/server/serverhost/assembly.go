package serverhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
)

// serverRunOptions 汇聚 [runServer] 所需的宿主装配参数。
type serverRunOptions struct {
	// home 是宿主根目录绝对路径。
	home string
	// configPath 是可选的 `config.yaml` 路径覆写。
	configPath string
	// logWriter 是运行时与 Ops 错误日志输出目标。
	logWriter io.Writer
	// activePair 用于把本实例新建的 [opsapi.PairManager] 发布给本机 control.sock 路由。
	activePair *atomic.Pointer[opsapi.PairManager]
}

// runServer 装配并启动 [botruntime.Runtime]、令牌存储、配对管理器与 Ops HTTP 服务。
//
// 会同步绑定 `server.ops_addr` 端口；若端口绑定失败则立即返回错误且不发布配对管理器。
func runServer(ctx context.Context, opts serverRunOptions) error {
	rt, err := botruntime.New(botruntime.Options{
		HomeDir:    opts.home,
		ConfigPath: opts.configPath,
		LogWriter:  opts.logWriter,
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
	opsSrv, opsLn, err := startOpsServer(rt, tokens, pair, opts)
	if err != nil {
		return err
	}
	opts.activePair.Store(pair)
	defer opts.activePair.Store(nil)

	if err := rt.Start(ctx); err != nil {
		shutdownOpsServer(opsSrv, opsLn)
		return err
	}
	<-ctx.Done()
	shutdownOpsServer(opsSrv, opsLn)
	return rt.Close()
}

// startOpsServer 同步监听 `server.ops_addr` 并在后台协程启动 `/v1/ops/*` HTTP 服务。
func startOpsServer(
	rt *botruntime.Runtime,
	tokens *opsapi.TokenStore,
	pair *opsapi.PairManager,
	opts serverRunOptions,
) (*http.Server, net.Listener, error) {
	opsAddr := rt.Config().Server.OpsAddr
	opsLn, err := net.Listen("tcp", opsAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("serverhost: listen ops %s: %w", opsAddr, err)
	}
	srv := &http.Server{
		Addr: opsAddr,
		Handler: opsapi.NewHandler(opsapi.Options{
			Bots:      rt,
			Bundles:   rt,
			Secrets:   rt.Secrets(),
			Tokens:    tokens,
			Pair:      pair,
			Version:   config.Version,
			OpsAddr:   opsAddr,
			StartedAt: time.Now().UTC(),
			ReadLogs: func(_ context.Context, lines int, w io.Writer) error {
				return readLogTail(opts.home, lines, w)
			},
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := srv.Serve(opsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			_, _ = fmt.Fprintf(opts.logWriter, "opsapi server error (%s): %v\n", opsAddr, err)
		}
	}()
	return srv, opsLn, nil
}

// shutdownOpsServer 在 5 秒超时内优雅关闭 Ops HTTP 服务并关闭底层监听器。
func shutdownOpsServer(srv *http.Server, ln net.Listener) {
	if srv != nil {
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = srv.Shutdown(sCtx)
		sCancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
}
