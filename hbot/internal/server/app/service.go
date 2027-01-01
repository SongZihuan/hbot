package app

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

// svcProgram 实现 `kardianos/service.Interface`，在系统服务生命周期内托管 [Run]。
type svcProgram struct {
	// home 是宿主根目录路径。
	home string
	// config 是可选的 `config.yaml` 路径覆写。
	config string
	// parent 是外部传入的父上下文，用于联动取消。
	parent context.Context
	// cancel 取消正在运行的 [Run] 上下文。
	cancel context.CancelFunc
	// done 接收 [Run] 的退出错误。
	done chan error
	// finished 在后台运行协程退出后关闭，供 RunWait 等待。
	finished chan struct{}
	// mu 保护 stopping 标记。
	mu sync.Mutex
	// stopping 标记当前是否由 [svcProgram.Stop] 主动触发停止。
	stopping bool
}

// Start 启动后台服务协程并将标准输出重定向到宿主 `server.log`。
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

// Stop 取消服务上下文并在 20 秒内等待 [Run] 完成优雅退出。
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
		return fmt.Errorf("app: service stop timeout")
	}
}

// findFnmDefaultBin 返回用户目录下 fnm 默认 Node 版本的 bin 路径；不存在时返回空串。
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

// buildServiceEnv 为 launchd/systemd 构造稳定的环境变量，确保 shell 退出后 stdio MCP 工具仍可解析。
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

// newService 构造用于管理用户级 `hbot-server` 系统服务的 [service.Service] 实例。
//
// 启用 RunAtLoad（macOS launchd plist 生成 `<true/>`），使安装后的服务在开机或登录后自动启动。
// Linux systemd 在 Install 时会执行 `systemctl --user enable`；Windows 的 StartType 默认为 `automatic`。
func newService(home, configPath string, parent context.Context) (service.Service, error) {
	exe, err := os.Executable()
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
			"RunAtLoad":   true,
			"RunWait":     func() { waitServiceProgram(prg) },
		},
	})
}

// waitServiceProgram 等待外部父上下文取消或服务主协程自然结束。
func waitServiceProgram(prg *svcProgram) {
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
}

// ControlService 执行用户级系统服务控制动作（install/uninstall/start/stop/restart/status）。
//
// 其中 install 仅安装服务并配置开机或登录后自动启动，不会立即启动；需要立即运行时应再执行 start。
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
