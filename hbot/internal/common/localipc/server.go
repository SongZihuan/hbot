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

// Server serves JSON control endpoints over a Unix domain socket.
type Server struct {
	opts                Options
	lock                *flock.Flock
	ln                  net.Listener
	httpSrv             *http.Server
	stop                chan struct{}
	stopOnce, closeOnce sync.Once
	closeErr            error
}

// Listen acquires the single-instance lock, removes any stale socket, and starts listening.
func Listen(opts Options) (*Server, error) {
	if opts.SocketPath == "" {
		return nil, errors.New("localipc: socket path is required")
	}
	dir := filepath.Dir(opts.SocketPath)
	_, statErr := os.Stat(dir)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, fmt.Errorf("localipc: create socket dir: %w", err)
	}
	if errors.Is(statErr, os.ErrNotExist) {
		if err := chmodUnix(dir, dirMode); err != nil {
			return nil, err
		}
	}
	lock := flock.New(opts.SocketPath+".lock", flock.SetPermissions(fileMode))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("localipc: acquire lock: %w", err)
	}
	if !locked {
		return nil, fmt.Errorf("%w: %s", ErrAlreadyRunning, opts.SocketPath)
	}
	if err := removeStaleSocket(opts.SocketPath); err != nil {
		_ = lock.Unlock()
		return nil, err
	}
	ln, err := net.Listen("unix", opts.SocketPath)
	if err != nil {
		_ = lock.Unlock()
		return nil, fmt.Errorf("localipc: listen: %w", err)
	}
	if err := chmodUnix(opts.SocketPath, fileMode); err != nil {
		_ = ln.Close()
		_ = os.Remove(opts.SocketPath)
		_ = lock.Unlock()
		return nil, err
	}
	s := &Server{opts: opts, lock: lock, ln: ln, stop: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		if opts.StatusFunc != nil {
			writeJSON(w, opts.StatusFunc())
			return
		}
		writeJSON(w, Status{OK: true, PID: os.Getpid()})
	})
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]bool{"ok": true})
		go s.requestStop()
	})
	if opts.Handler != nil {
		mux.Handle("/", opts.Handler)
	}
	s.httpSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return s, nil
}

// Serve handles control requests until ctx ends, SIGINT/SIGTERM, POST /stop, or Close.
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

// Close shuts down HTTP, runs OnShutdown, removes the socket, and releases the lock.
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

func (s *Server) requestStop() { s.stopOnce.Do(func() { close(s.stop) }) }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func chmodUnix(path string, mode os.FileMode) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("localipc: chmod %s: %w", path, err)
	}
	return nil
}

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
