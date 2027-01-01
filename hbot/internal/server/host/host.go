package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/SongZihuan/hbot/hbot/internal/common/localipc"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
	"github.com/kardianos/service"
)

// PairRequest aliases opsapi.PairIssueRequest so cmd/ only imports server/host.
type PairRequest = opsapi.PairIssueRequest

// PairResult aliases opsapi.PairIssueResponse so cmd/ only imports server/host.
type PairResult = opsapi.PairIssueResponse

// ResolveHome resolves and absolutizes the hbot home directory.
func ResolveHome(explicit string) (string, error) {
	homeDir, _, err := config.ResolvePaths(explicit, "")
	if err != nil {
		return "", err
	}
	return filepath.Abs(homeDir)
}

// SocketPath returns the control socket path inside home.
func SocketPath(home string) string { return filepath.Join(home, "control.sock") }

// LogPath returns the daemon log file path inside home.
func LogPath(home string) string { return filepath.Join(home, "server.log") }

func ipcClient(home string) *localipc.Client {
	return localipc.NewClient(SocketPath(home), 0)
}

// Pair requests a one-time in-memory pairing code from the running server via control.sock.
func Pair(ctx context.Context, home string, req PairRequest) (PairResult, error) {
	var res PairResult
	err := ipcClient(home).DoJSON(ctx, http.MethodPost, "/pair", req, &res)
	return res, err
}

// Run runs the control socket server alongside app until stopped.
func Run(ctx context.Context, home, configPath string, logWriter io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("host: create home dir: %w", err)
	}
	if logWriter == nil {
		logWriter = os.Stderr
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer bindControlPair(home, nil)

	controlMux := http.NewServeMux()
	controlMux.HandleFunc("POST /pair", func(w http.ResponseWriter, r *http.Request) {
		pm := getControlPair(home)
		if pm == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"pairing is not ready"}`))
			return
		}
		pm.HandleControlIssue(w, r)
	})

	appDone := make(chan struct{})
	var appErr error

	ipc, err := localipc.Listen(localipc.Options{
		SocketPath: SocketPath(home),
		Handler:    controlMux,
		OnShutdown: func(context.Context) error {
			cancel()
			<-appDone
			return appErr
		},
	})
	if err != nil {
		return err
	}

	ipcErr := make(chan error, 1)
	go func() { ipcErr <- ipc.Serve(ctx) }()

	go func() {
		appErr = runDefaultApp(runCtx, home, configPath, logWriter)
		close(appDone)
	}()

	select {
	case err := <-ipcErr:
		cancel()
		<-appDone
		return errors.Join(err, appErr)
	case <-appDone:
		_ = ipc.Close()
		return errors.Join(appErr, <-ipcErr)
	}
}

// RunForeground runs directly in interactive mode, or via kardianos/service when
// launched by launchd/systemd.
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
