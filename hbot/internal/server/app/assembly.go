package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/localipc"
	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
	"github.com/thejerf/suture/v4"
)

// opsShutdownTimeout 是 Ops HTTP 服务收到取消信号后的优雅停止超时。
const opsShutdownTimeout = 5 * time.Second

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

// localIPCService 将本机 Unix 域套接字控制服务适配为与各 Bot 平级的 suture.Service。
type localIPCService struct {
	// ipc 是已成功抢占单实例锁并开始监听的本机控制服务端。
	ipc *localipc.Server
	// recordErr 上报退出期间发生的真实关闭错误。
	recordErr func(error)
}

// String 返回本机 IPC 服务在 suture 事件日志中的标识名。
func (s *localIPCService) String() string { return "local-ipc" }

// Serve 阻塞处理本机控制面请求，直至 ctx 取消、收到 POST /stop 或出现错误。
func (s *localIPCService) Serve(ctx context.Context) error {
	err := s.ipc.Serve(ctx)
	if err != nil {
		if ctx.Err() == nil {
			return fmt.Errorf("%w: app: localipc: %w", suture.ErrTerminateSupervisorTree, err)
		}
		if realErr := stripCancelErr(err, context.Canceled, context.DeadlineExceeded); realErr != nil {
			s.recordErr(realErr)
			return realErr
		}
		return ctx.Err()
	}
	return suture.ErrDoNotRestart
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
