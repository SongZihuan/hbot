package localipc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/gofrs/flock"
)

// Server 在 Unix 域套接字上提供 JSON 控制接口，并维护单实例文件锁。
type Server struct {
	// opts 保存服务端创建时传入的配置选项。
	opts Options
	// lock 是单实例文件锁，防止同一路径被多个进程同时监听。
	lock *flock.Flock
	// ln 是已绑定的 Unix 域套接字监听器。
	ln net.Listener
	// httpSrv 是承载控制面路由的 HTTP 服务。
	httpSrv *http.Server
	// stop 在收到停止请求或关闭时关闭，用于通知 [Server.Serve] 退出主循环。
	stop chan struct{}
	// stopOnce 确保 stop 通道只关闭一次。
	stopOnce sync.Once
	// closeOnce 确保 [Server.Close] 幂等执行。
	closeOnce sync.Once
	// closeErr 缓存首次 [Server.Close] 返回的聚合错误。
	closeErr error
}

// Listen 获取单实例文件锁、清理陈旧套接字并开始监听。
//
// 返回值：
//   - 若已有其他进程持有锁，返回包装了 [ErrAlreadyRunning] 的错误。
func Listen(opts Options) (*Server, error) {
	if opts.SocketPath == "" {
		return nil, errors.New("localipc: socket path is required")
	}
	if err := ensureSocketDir(filepath.Dir(opts.SocketPath)); err != nil {
		return nil, err
	}
	lock, err := acquireSocketLock(opts.SocketPath)
	if err != nil {
		return nil, err
	}
	ln, err := listenUnixSocket(opts.SocketPath)
	if err != nil {
		_ = lock.Unlock()
		return nil, err
	}
	s := &Server{opts: opts, lock: lock, ln: ln, stop: make(chan struct{})}
	s.httpSrv = &http.Server{Handler: s.buildMux(), ReadHeaderTimeout: 5 * time.Second}
	return s, nil
}

// ensureSocketDir 确保套接字父目录存在，新建目录在非 Windows 平台上收紧为 [dirMode]。
func ensureSocketDir(dir string) error {
	_, statErr := os.Stat(dir)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("localipc: create socket dir: %w", err)
	}
	if errors.Is(statErr, os.ErrNotExist) {
		return chmodUnix(dir, dirMode)
	}
	return nil
}

// acquireSocketLock 获取套接字配套的 `.lock` 文件锁。
func acquireSocketLock(socketPath string) (*flock.Flock, error) {
	lock := flock.New(socketPath+".lock", flock.SetPermissions(fileMode))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("localipc: acquire lock: %w", err)
	}
	if !locked {
		return nil, fmt.Errorf("%w: %s", ErrAlreadyRunning, socketPath)
	}
	return lock, nil
}

// listenUnixSocket 清理残留套接字文件后绑定 Unix 监听地址并收紧权限。
func listenUnixSocket(socketPath string) (net.Listener, error) {
	if err := removeStaleSocket(socketPath); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("localipc: listen: %w", err)
	}
	if uln, ok := ln.(*net.UnixListener); ok {
		// 禁用 Close 时自动 unlink，确保 control.sock 直到 OnShutdown 返回后才由 Server.Close 删除。
		uln.SetUnlinkOnClose(false)
	}
	if err := chmodUnix(socketPath, fileMode); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, err
	}
	return ln, nil
}

// buildMux 装配内置 /status、/stop 路由以及调用方提供的附加处理器。
func (s *Server) buildMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		if s.opts.StatusFunc != nil {
			writeJSON(w, s.opts.StatusFunc())
			return
		}
		writeJSON(w, Status{OK: true, PID: os.Getpid()})
	})
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]bool{"ok": true})
		go s.requestStop()
	})
	if s.opts.Handler != nil {
		mux.Handle("/", s.opts.Handler)
	}
	return mux
}

// Serve 阻塞处理控制面请求，直至 ctx 结束、收到退出信号、调用 POST /stop 或 [Server.Close]。
func (s *Server) Serve(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		err := s.httpSrv.Serve(s.ln)
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			err = nil
		}
		errCh <- err
	}()
	var serveErr error
	select {
	case <-ctx.Done():
	case <-s.stop:
	case serveErr = <-errCh:
	}
	return errors.Join(serveErr, s.Close())
}

// Close 优雅关闭 HTTP 服务、执行停机回调、删除套接字文件并释放文件锁。
//
// 重复调用是安全的，始终返回首次关闭的结果。
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		s.requestStop()
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		var errs []error
		if s.httpSrv != nil {
			if err := s.httpSrv.Shutdown(ctx); err != nil {
				errs = append(errs, err)
				_ = s.httpSrv.Close()
			}
		}
		if s.opts.OnShutdown != nil {
			errs = append(errs, s.opts.OnShutdown(ctx))
		}
		if s.ln != nil {
			_ = s.ln.Close()
		}
		if err := os.Remove(s.opts.SocketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
		if s.lock != nil {
			errs = append(errs, s.lock.Unlock())
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

// requestStop 幂等地关闭内部停止信号通道。
func (s *Server) requestStop() { s.stopOnce.Do(func() { close(s.stop) }) }

// writeJSON 以 application/json 格式写出响应载荷。
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// chmodUnix 在非 Windows 平台上修改文件或目录权限。
func chmodUnix(path string, mode os.FileMode) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("localipc: chmod %s: %w", path, err)
	}
	return nil
}

// removeStaleSocket 在确认路径不是目录后删除上次异常退出遗留的套接字文件。
func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("localipc: stat socket: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("localipc: socket path is a directory: %s", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("localipc: remove stale socket: %w", err)
	}
	return nil
}
