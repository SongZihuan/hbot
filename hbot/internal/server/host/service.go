package host

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kardianos/service"
)

var executablePath = os.Executable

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

func findFnmDefaultBin(userHome string) string {
	if userHome == "" {
		return ""
	}
	cand := filepath.Join(userHome, ".local", "share", "fnm", "aliases", "default", "bin")
	info, err := os.Stat(cand)
	if err != nil || !info.IsDir() {
		return ""
	}
	return cand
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

	fnmDefault := findFnmDefaultBin(userHome)
	for _, entry := range filepath.SplitList(currentPath) {
		if strings.Contains(entry, "fnm_multishells") {
			add(fnmDefault)
			continue
		}
		add(entry)
	}
	add(fnmDefault)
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
	args := []string{"server", "start", "--home", home}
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
