package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
	"github.com/thejerf/suture/v4"
)

// opsShutdownTimeout 是 Ops HTTP 服务收到取消信号后的优雅停止超时。
const opsShutdownTimeout = 5 * time.Second

// hostRunOptions 汇聚启动宿主监督树与运行时所需的参数。
type hostRunOptions struct {
	// home 是宿主根目录绝对路径。
	home string
	// configPath 是可选的配置文件路径覆写。
	configPath string
	// logWriter 是运行时与服务日志写入目标。
	logWriter io.Writer
	// logger 是宿主结构化日志器。
	logger *slog.Logger
	// activePair 用于向外部本机 IPC 控制面发布当前配对管理器。
	activePair *atomic.Pointer[opsapi.PairManager]
}

// runHost 装配并运行托管 Ops HTTP 与全部 Bot 的 suture 监督树，并在退出后关闭运行时资源。
//
// 正常取消且无真实错误时返回 nil；监督树、异步停机或 Runtime.Close 出错时合并返回。
func runHost(runCtx context.Context, opts hostRunOptions) error {
	if runCtx.Err() != nil {
		return nil
	}
	sup := suture.New("hbot", suture.Spec{
		Timeout:   supervisorStopTimeout,
		EventHook: newSutureEventHook(opts.logger),
	})
	rt, err := botruntime.New(botruntime.Options{
		HomeDir:    opts.home,
		ConfigPath: opts.configPath,
		LogWriter:  opts.logWriter,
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
	opts.activePair.Store(pair)
	defer opts.activePair.Store(nil)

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

	sup.Add(newOpsHTTPService(opsServiceOptions{
		rt:        rt,
		tokens:    tokens,
		pair:      pair,
		home:      opts.home,
		logger:    opts.logger,
		recordErr: recordErr,
	}))
	if err := rt.Start(runCtx); err != nil {
		return err
	}

	serveErr := sup.Serve(runCtx)
	if runCtx.Err() != nil {
		serveErr = stripCancelErr(serveErr, context.Canceled, context.DeadlineExceeded)
	}
	warnAfter := supervisorStopTimeout
	if report, _ := sup.UnstoppedServiceReport(); len(report) > 0 {
		warnAfter = 0
	}
	rt.WaitBotsStopped(warnAfter)
	opts.activePair.Store(nil)
	rtCloseErr := rt.Close()

	asyncMu.Lock()
	errs := append([]error{serveErr}, asyncErrs...)
	asyncMu.Unlock()
	errs = append(errs, rtCloseErr)
	return errors.Join(errs...)
}

// opsServiceOptions 汇聚构造 [opsHTTPService] 所需的依赖参数。
type opsServiceOptions struct {
	// rt 是通过管理接口暴露 Bot 与状态包能力的运行时管理器。
	rt *botruntime.Runtime
	// tokens 是持久化管理员令牌存储。
	tokens *opsapi.TokenStore
	// pair 是仅存内存的一次性配对管理器。
	pair *opsapi.PairManager
	// home 是宿主根目录绝对路径，用于日志尾读。
	home string
	// logger 是服务端结构化日志器。
	logger *slog.Logger
	// recordErr 用于在关闭期间记录真实运行或关闭错误。
	recordErr func(error)
}

// opsHTTPService 将 `/v1/ops/*` HTTP 服务适配为与各 Bot 平级的 suture.Service。
type opsHTTPService struct {
	// addr 是监听地址。
	addr string
	// server 是底层 HTTP 服务实例。
	server *http.Server
	// logger 是错误日志输出器。
	logger *slog.Logger
	// recordErr 上报非预期运行或关闭错误。
	recordErr func(error)
}

// newOpsHTTPService 通过管理接口装配 [opsHTTPService]，不直接持有任何 botcore 实例。
func newOpsHTTPService(opts opsServiceOptions) *opsHTTPService {
	opsAddr := opts.rt.Config().Server.OpsAddr
	handler := opsapi.NewHandler(opsapi.Options{
		Bots:      opts.rt,
		Bundles:   opts.rt,
		Secrets:   opts.rt.Secrets(),
		Tokens:    opts.tokens,
		Pair:      opts.pair,
		Version:   config.Version,
		OpsAddr:   opsAddr,
		StartedAt: time.Now().UTC(),
		ReadLogs: func(_ context.Context, lines int, w io.Writer) error {
			return readLogTail(opts.home, lines, w)
		},
	})
	return &opsHTTPService{
		addr: opts.addrOrDefault(opsAddr),
		server: &http.Server{
			Addr:              opsAddr,
			Handler:           handler,
			ReadHeaderTimeout: 5 * time.Second,
		},
		logger:    opts.logger,
		recordErr: opts.recordErr,
	}
}

// addrOrDefault 返回非空监听地址；为空时回退到 [config.DefaultOpsAddr]。
func (opsServiceOptions) addrOrDefault(addr string) string {
	if addr == "" {
		return config.DefaultOpsAddr
	}
	return addr
}

// String 返回 Ops HTTP 服务在 suture 事件日志中的标识名。
func (s *opsHTTPService) String() string { return "http-ops" }

// Serve 同步绑定 Ops TCP 端口并处理请求，直至 ctx 取消或出现致命监听/运行错误。
func (s *opsHTTPService) Serve(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("%w: app: listen ops %s: %w", suture.ErrTerminateSupervisorTree, s.addr, err)
	}
	errCh := make(chan error, 1)
	go func() {
		err := s.server.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			err = nil
		}
		errCh <- err
	}()
	select {
	case err := <-errCh:
		_ = ln.Close()
		if err != nil && ctx.Err() == nil {
			s.logger.Error("app: opsapi server failed", "addr", s.addr, "err", err)
			return fmt.Errorf("%w: app: opsapi %s: %w", suture.ErrTerminateSupervisorTree, s.addr, err)
		}
		return suture.ErrDoNotRestart
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), opsShutdownTimeout)
		defer cancel()
		if err := s.server.Shutdown(shutdownCtx); err != nil {
			s.recordErr(fmt.Errorf("app: shutdown ops %s: %w", s.addr, err))
			_ = s.server.Close()
		}
		_ = ln.Close()
		if err := <-errCh; err != nil {
			s.recordErr(fmt.Errorf("app: opsapi %s: %w", s.addr, err))
		}
		return ctx.Err()
	}
}

// newSutureEventHook 构造把 suture 监督事件写入结构化日志的回调。
func newSutureEventHook(logger *slog.Logger) suture.EventHook {
	return func(ev suture.Event) {
		logger.Warn("app: supervisor event", "event", ev.String())
	}
}

// stripCancelErr 从单错误或 errors.Join 多错误树中剔除与 cancelErrs 精确匹配的取消哨兵错误，
// 保留其他真实运行或关闭错误。
func stripCancelErr(err error, cancelErrs ...error) error {
	if err == nil {
		return nil
	}
	for _, target := range cancelErrs {
		if err == target {
			return nil
		}
	}
	type multiUnwrapper interface {
		Unwrap() []error
	}
	if multi, ok := err.(multiUnwrapper); ok {
		parts := multi.Unwrap()
		kept := make([]error, 0, len(parts))
		for _, part := range parts {
			if rem := stripCancelErr(part, cancelErrs...); rem != nil {
				kept = append(kept, rem)
			}
		}
		return errors.Join(kept...)
	}
	return err
}
