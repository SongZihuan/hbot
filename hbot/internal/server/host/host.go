// Package host manages the hbot server home directory, Unix control socket,
// detached background daemon lifecycle, optional Ops HTTP server, log tailing,
// and user-level OS service management.
package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/localipc"
	"github.com/SongZihuan/hbot/hbot/internal/server/app"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
	"github.com/kardianos/service"
)

// Status is the control socket GET /status payload.
type Status struct {
	OK        bool      `json:"ok"`
	State     string    `json:"state"`
	PID       int       `json:"pid,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	Home      string    `json:"home"`
	OpsAddr   string    `json:"ops_addr,omitempty"`
	Bots      []string  `json:"bots,omitempty"`
	LogPath   string    `json:"log_path,omitempty"`
	Version   string    `json:"version,omitempty"`
}

// PairRequest aliases opsapi.PairIssueRequest so cmd/ only imports server/host.
type PairRequest = opsapi.PairIssueRequest

// PairResult aliases opsapi.PairIssueResponse so cmd/ only imports server/host.
type PairResult = opsapi.PairIssueResponse

var (
	executablePath = os.Executable
	runApp         = runDefaultApp
)

func runDefaultApp(ctx context.Context, home, configPath string, logWriter io.Writer, onReady func(botIDs []string, opsAddr string)) error {
	a, err := app.New(app.RunOptions{
		HomeDir:    home,
		ConfigPath: configPath,
		LogWriter:  logWriter,
	})
	if err != nil {
		return err
	}
	defer func() { _ = a.Stop() }()

	tokens, err := opsapi.OpenTokenStore(a.Config().OpsTokensPath())
	if err != nil {
		return err
	}
	pair := opsapi.NewPairManager(tokens)
	bindControlPair(home, pair)

	var opsSrv *http.Server
	opsAddr := strings.TrimSpace(a.Config().Server.OpsAddr)
	if opsAddr != "" {
		opsSrv = &http.Server{
			Addr: opsAddr,
			Handler: opsapi.NewHandler(opsapi.Options{
				Controller: a,
				Tokens:     tokens,
				Pair:       pair,
				Version:    app.Version,
				OpsAddr:    opsAddr,
				StartedAt:  time.Now().UTC(),
				ReadLogs: func(lCtx context.Context, lines int, w io.Writer) error {
					return TailLogs(lCtx, home, lines, false, w)
				},
			}),
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			if err := opsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				_, _ = fmt.Fprintf(logWriter, "opsapi server error (%s): %v\n", opsAddr, err)
			}
		}()
	}

	if err := a.Start(ctx); err != nil {
		if opsSrv != nil {
			sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = opsSrv.Shutdown(sCtx)
			sCancel()
		}
		return err
	}
	if onReady != nil {
		onReady(a.ListIDs(), opsAddr)
	}
	<-ctx.Done()
	if opsSrv != nil {
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = opsSrv.Shutdown(sCtx)
		sCancel()
	}
	return a.Stop()
}

var (
	pairRegistryMu sync.Mutex
	pairRegistry   = make(map[string]*opsapi.PairManager)
)

func bindControlPair(home string, pair *opsapi.PairManager) {
	pairRegistryMu.Lock()
	defer pairRegistryMu.Unlock()
	if pair == nil {
		delete(pairRegistry, home)
		return
	}
	pairRegistry[home] = pair
}

func getControlPair(home string) *opsapi.PairManager {
	pairRegistryMu.Lock()
	defer pairRegistryMu.Unlock()
	return pairRegistry[home]
}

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

// Probe queries the running server over control.sock.
func Probe(ctx context.Context, home string) (Status, error) {
	var st Status
	err := ipcClient(home).DoJSON(ctx, http.MethodGet, "/status", nil, &st)
	if errors.Is(err, localipc.ErrNotRunning) {
		return Status{State: "stopped", Home: home, LogPath: LogPath(home)}, nil
	}
	if st.Home == "" {
		st.Home = home
	}
	if st.LogPath == "" {
		st.LogPath = LogPath(home)
	}
	return st, err
}

// Halt requests graceful shutdown via control.sock and waits until stopped.
func Halt(ctx context.Context, home string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ipcClient(home).Stop(ctx); err != nil {
		return err
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		st, err := Probe(ctx, home)
		if err == nil && st.State == "stopped" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(30 * time.Millisecond):
		}
	}
	return fmt.Errorf("host: server did not stop within timeout")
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
	startedAt := time.Now().UTC()
	var (
		mu      sync.Mutex
		state   = "starting"
		opsAddr string
		bots    []string
	)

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
		StatusFunc: func() any {
			mu.Lock()
			defer mu.Unlock()
			return Status{
				OK:        state == "running",
				State:     state,
				PID:       os.Getpid(),
				StartedAt: startedAt,
				Home:      home,
				OpsAddr:   opsAddr,
				Bots:      append([]string(nil), bots...),
				LogPath:   LogPath(home),
				Version:   app.Version,
			}
		},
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
		appErr = runApp(runCtx, home, configPath, logWriter, func(botIDs []string, addr string) {
			mu.Lock()
			state = "running"
			opsAddr = addr
			bots = append([]string(nil), botIDs...)
			mu.Unlock()
		})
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

// Spawn launches `hbot server start --foreground` as a detached background process
// writing logs to <home>/server.log, and waits until it reports state == "running".
func Spawn(ctx context.Context, home, configPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if st, err := Probe(ctx, home); err == nil && (st.State == "running" || st.State == "starting") {
		return fmt.Errorf("%w: %s", localipc.ErrAlreadyRunning, SocketPath(home))
	}
	exe, err := executablePath()
	if err != nil {
		return err
	}
	args := []string{"server", "start", "--foreground", "--home", home}
	if path := strings.TrimSpace(configPath); path != "" {
		abs, absErr := filepath.Abs(path)
		if absErr != nil {
			return absErr
		}
		args = append(args, "--config", abs)
	}
	logFile, err := os.OpenFile(LogPath(home), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = logFile.Close() }()

	cmd := exec.Command(exe, args...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = detachSysProcAttr()
	if err := cmd.Start(); err != nil {
		return err
	}

	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := Probe(ctx, home); err == nil && st.State == "running" && st.PID == cmd.Process.Pid {
			return nil
		}
		select {
		case err := <-waitErr:
			if err == nil {
				return fmt.Errorf("server exited during startup (check %s)", LogPath(home))
			}
			return fmt.Errorf("server exited during startup (check %s): %w", LogPath(home), err)
		case <-ctx.Done():
			_ = stopChild(home, cmd, waitErr)
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	_ = stopChild(home, cmd, waitErr)
	return fmt.Errorf("server did not become ready within 30s (check %s)", LogPath(home))
}

func stopChild(home string, cmd *exec.Cmd, waitErr <-chan error) error {
	if st, err := Probe(context.Background(), home); err == nil && cmd.Process != nil && st.PID == cmd.Process.Pid {
		_ = Halt(context.Background(), home)
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	select {
	case err := <-waitErr:
		_ = err
	case <-time.After(5 * time.Second):
	}
	return nil
}

type svcProgram struct {
	home, config string
	parent       context.Context
	cancel       context.CancelFunc
	done         chan error
	finished     chan struct{}
	mu           sync.Mutex
	stopping     bool
}

func (p *svcProgram) Start(service.Service) error {
	parent := p.parent
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	p.cancel = cancel
	p.done = make(chan error, 1)
	p.finished = make(chan struct{})
	go func() {
		logFile, lerr := os.OpenFile(LogPath(p.home), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		var out io.Writer = os.Stderr
		if lerr == nil {
			out = logFile
			defer func() { _ = logFile.Close() }()
		}
		err := Run(ctx, p.home, p.config, out)
		p.done <- err
		close(p.finished)
		p.mu.Lock()
		stopping := p.stopping
		p.mu.Unlock()
		if stopping {
			return
		}
		requestServiceExit(err)
	}()
	return nil
}

func (p *svcProgram) Stop(service.Service) error {
	p.mu.Lock()
	p.stopping = true
	p.mu.Unlock()
	if p.cancel != nil {
		p.cancel()
	}
	select {
	case err := <-p.done:
		return err
	case <-time.After(20 * time.Second):
		return fmt.Errorf("host: service stop timeout")
	}
}

// buildServiceEnv constructs a stable environment for launchd/systemd so stdio MCP
// tools (uvx, npx) remain resolvable even after shell sessions exit.
func buildServiceEnv(currentPath, userHome string) map[string]string {
	env := map[string]string{}
	if userHome != "" {
		env["HOME"] = userHome
	}
	stable := make([]string, 0, 12)
	seen := make(map[string]struct{})
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if _, ok := seen[dir]; ok {
			return
		}
		seen[dir] = struct{}{}
		stable = append(stable, dir)
	}

	fnmDefault := ""
	if userHome != "" {
		cand := filepath.Join(userHome, ".local", "share", "fnm", "aliases", "default", "bin")
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			fnmDefault = cand
		}
	}

	for _, entry := range filepath.SplitList(currentPath) {
		if strings.Contains(entry, "fnm_multishells") {
			if fnmDefault != "" {
				add(fnmDefault)
			}
			continue
		}
		add(entry)
	}
	if fnmDefault != "" {
		add(fnmDefault)
	}
	for _, sysDir := range []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		add(sysDir)
	}
	env["PATH"] = strings.Join(stable, string(os.PathListSeparator))
	return env
}

func newService(home, configPath string, parent context.Context) (service.Service, error) {
	exe, err := executablePath()
	if err != nil {
		return nil, err
	}
	args := []string{"server", "start", "--foreground", "--home", home}
	if path := strings.TrimSpace(configPath); path != "" {
		abs, absErr := filepath.Abs(path)
		if absErr != nil {
			return nil, absErr
		}
		args = append(args, "--config", abs)
	}
	userHome, _ := os.UserHomeDir()
	prg := &svcProgram{home: home, config: configPath, parent: parent}
	return service.New(prg, &service.Config{
		Name:             "hbot-server",
		DisplayName:      "HBot Server",
		Description:      "HBot single-mind digital employee runtime",
		Executable:       exe,
		Arguments:        args,
		WorkingDirectory: home,
		EnvVars:          buildServiceEnv(os.Getenv("PATH"), userHome),
		Option: service.KeyValue{
			"UserService": true,
			"Restart":     "on-failure",
			"RunWait": func() {
				if prg.parent != nil {
					select {
					case <-prg.parent.Done():
						if prg.cancel != nil {
							prg.cancel()
						}
					case <-prg.finished:
						return
					}
				}
				if prg.finished != nil {
					<-prg.finished
				}
			},
		},
	})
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

// ControlService manages the user-level OS service (install/uninstall/start/stop/restart/status).
func ControlService(home, configPath, action string) (string, error) {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", err
	}
	svc, err := newService(home, configPath, nil)
	if err != nil {
		return "", err
	}
	if action != "status" {
		return "", service.Control(svc, action)
	}
	st, err := svc.Status()
	if err != nil {
		return "", err
	}
	if st == service.StatusRunning {
		return "running", nil
	}
	return "stopped", nil
}

// TailLogs prints the last lines of <home>/server.log and optionally follows appended output.
func TailLogs(ctx context.Context, home string, lines int, follow bool, out io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if lines <= 0 {
		lines = 50
	}
	if out == nil {
		out = os.Stdout
	}
	path := LogPath(home)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if !follow {
			return fmt.Errorf("host: log file not found: %s", path)
		}
		data = nil
	} else if err != nil {
		return err
	}

	var offset int64
	if len(data) > 0 {
		offset = int64(len(data))
		tail := lastNLines(data, lines)
		if _, err := out.Write(tail); err != nil {
			return err
		}
	}
	if !follow {
		return nil
	}

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			f, err := os.Open(path)
			if err != nil {
				continue
			}
			info, err := f.Stat()
			if err == nil {
				if info.Size() < offset {
					offset = 0 // log truncated or rotated
				}
				if info.Size() > offset {
					if _, serr := f.Seek(offset, io.SeekStart); serr == nil {
						n, _ := io.Copy(out, f)
						offset += n
					}
				}
			}
			_ = f.Close()
		}
	}
}

func lastNLines(data []byte, n int) []byte {
	if n <= 0 || len(data) == 0 {
		return nil
	}
	trimmed := bytes.TrimRight(data, "\n")
	count := 0
	for i := len(trimmed) - 1; i >= 0; i-- {
		if trimmed[i] == '\n' {
			count++
			if count == n {
				return data[i+1:]
			}
		}
	}
	return data
}
