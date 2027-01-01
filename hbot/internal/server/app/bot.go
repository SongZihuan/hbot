package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/irc"
	"github.com/SongZihuan/hbot/secret"
	"github.com/SongZihuan/hbot/telegram"
)

// botStateFailed 是单个 Bot 初始化或启动失败后对外暴露的状态。
const botStateFailed = "failed"

// buildBotInstance 按当前密钥装配单个 botcore 实例。
//
// 缺 LLM / Telegram / 端点密钥，或 Telegram 客户端初始化（含 getMe）失败时返回错误。
func (a *App) buildBotInstance(bc config.BotConfig) (*botcore.Instance, error) {
	llmCfg, err := buildLLMConfig(a.secrets, bc.ID, bc.LLM)
	if err != nil {
		return nil, fmt.Errorf("app: bot %q llm credential (%s): %w", bc.ID, bc.LLM.SecretScope, err)
	}
	pollInterval := 2 * time.Second
	if bc.PollInterval != "" {
		if d, err := time.ParseDuration(bc.PollInterval); err == nil {
			pollInterval = d
		}
	}

	opts := []botcore.Option{
		botcore.WithLogger(a.logger),
	}
	botDir := a.cfg.BotDir(bc.ID)

	for _, ep := range bc.Endpoints {
		epCfg := botcore.EndpointConfig{
			ID:      ep.ID,
			Kind:    botcore.EndpointKind(ep.Kind),
			URL:     ep.URL,
			Command: ep.Command,
			Args:    ep.Args,
		}
		if ep.SecretScope != "" {
			inj, err := a.secrets.HeaderInjector(bc.ID, ep.SecretScope, ep.AuthHeader)
			if err != nil {
				return nil, fmt.Errorf("app: bot %q endpoint %q credential (%s): %w", bc.ID, ep.ID, ep.SecretScope, err)
			}
			epCfg.AuthInjector = inj
		}
		opts = append(opts, botcore.WithEndpoint(epCfg))
	}

	if bc.Telegram.Enabled {
		tgToken, err := a.secrets.Get(bc.ID, bc.Telegram.SecretScope)
		if err != nil {
			return nil, fmt.Errorf("app: bot %q telegram credential (%s): %w", bc.ID, bc.Telegram.SecretScope, err)
		}
		tgSvc, err := telegram.NewService(telegram.Config{
			BotToken:       tgToken,
			AllowedChatIDs: bc.Telegram.AllowedChatIDs,
			APIBaseURL:     bc.Telegram.APIBaseURL,
			Logger:         a.logger,
		})
		if err != nil {
			return nil, fmt.Errorf("app: bot %q init telegram: %w", bc.ID, err)
		}
		tgSrv, err := telegram.NewServer(tgSvc)
		if err != nil {
			return nil, fmt.Errorf("app: bot %q init telegram mcp: %w", bc.ID, err)
		}
		opts = append(opts, botcore.WithEmbeddedMCP("telegram", tgSrv))
	}

	if bc.IRC.Enabled {
		ircOpt, err := a.ircOption(bc)
		if err != nil {
			return nil, err
		}
		opts = append(opts, ircOpt)
	}

	inst, err := botcore.New(botcore.Config{
		BotID:              bc.ID,
		DataDir:            botDir,
		SystemPrompt:       bc.SystemPrompt,
		MaxSteps:           bc.MaxSteps,
		MaxTokens:          bc.MaxTokens,
		TimelineLimit:      bc.TimelineLimit,
		CompactThreshold:   bc.CompactThreshold,
		PollInterval:       pollInterval,
		LLM:                llmCfg,
		EventLogDisabled:   bc.EventLogDisabled,
		EventLogRetainDays: bc.EventLogRetainDays,
		EventLogSecrets:    secretValues(a.secrets, bc.ID),
	}, opts...)
	if err != nil {
		return nil, fmt.Errorf("app: create bot %q: %w", bc.ID, err)
	}
	a.logger.Info("app: bot configured",
		"bot_id", bc.ID,
		"provider", llmCfg.Provider,
		"model", llmCfg.Model,
		"telegram", bc.Telegram.Enabled,
		"irc", bc.IRC.Enabled,
		"endpoints", len(bc.Endpoints),
	)
	return inst, nil
}

// ircOption 按 bot 配置装配内嵌 IRC MCP。密码缺失时按无密码连接本机服务器。
func (a *App) ircOption(bc config.BotConfig) (botcore.Option, error) {
	password, err := a.secrets.Get(bc.ID, bc.IRC.SecretScope)
	if err != nil && !errors.Is(err, secret.ErrNotFound) {
		return nil, fmt.Errorf("app: bot %q irc credential (%s): %w", bc.ID, bc.IRC.SecretScope, err)
	}
	if errors.Is(err, secret.ErrNotFound) {
		password = ""
	}
	svc, err := irc.NewService(irc.Config{
		Addr:     bc.IRC.Addr,
		Nick:     bc.IRC.Nick,
		Password: password,
		UseTLS:   bc.IRC.TLS,
		Logger:   a.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("app: bot %q init irc: %w", bc.ID, err)
	}
	srv, err := irc.NewServer(svc)
	if err != nil {
		return nil, fmt.Errorf("app: bot %q init irc mcp: %w", bc.ID, err)
	}
	return botcore.WithEmbeddedMCP("irc", srv), nil
}

// Start 逐个初始化并启动配置中的 Bot。
//
// 单个 Bot 失败时只标记该 Bot 为 failed 并记录原因，Start 仍返回 nil，
// 以便 Server 与 Ops 继续运行。bots 为空时直接成功。
func (a *App) Start(ctx context.Context) error {
	a.mu.Lock()
	if a.started || a.stopped {
		a.mu.Unlock()
		return fmt.Errorf("app: already started or stopped")
	}
	a.started = true
	a.runCtx = ctx
	bots := append([]config.BotConfig(nil), a.cfg.Bots...)
	a.mu.Unlock()

	for _, bc := range bots {
		unlock := a.lockBotOp(bc.ID)
		current, err := a.lookupBotConfig(bc.ID)
		if err != nil {
			unlock()
			continue
		}
		err = a.launchBot(ctx, current)
		if err != nil && a.mgr.IsRunning(current.ID) {
			// 并发的 StartBot 可能已经把该 Bot 拉起；不要覆盖成 failed。
			a.clearBotFailure(current.ID)
		} else if err != nil {
			a.recordBotFailure(current.ID, err)
		}
		unlock()
	}
	return nil
}

// launchBot 装配、注册并启动单个已配置 Bot。成功时清除该 Bot 的失败记录。
func (a *App) launchBot(ctx context.Context, bc config.BotConfig) error {
	inst, err := a.buildBotInstance(bc)
	if err != nil {
		return err
	}
	if err := a.mgr.Register(bc.ID, a.cfg.BotDir(bc.ID), inst); err != nil {
		_ = inst.Close()
		return err
	}
	if err := a.mgr.Start(ctx, bc.ID); err != nil {
		_ = a.mgr.Stop(bc.ID)
		return err
	}
	a.clearBotFailure(bc.ID)
	return nil
}

// recordBotFailure 把单个 Bot 标为 failed，写入日志，并保留原因供 [App.ListBots] 查询。
func (a *App) recordBotFailure(id string, err error) {
	reason := err.Error()
	a.mu.Lock()
	if a.failed == nil {
		a.failed = make(map[string]string)
	}
	a.failed[id] = reason
	a.mu.Unlock()
	a.logger.Error("app: bot failed", "bot_id", id, "err", reason)
}

// clearBotFailure 在 Bot 成功启动后去掉失败记录。
func (a *App) clearBotFailure(id string) {
	a.mu.Lock()
	delete(a.failed, id)
	a.mu.Unlock()
}

// botFailure 返回启动阶段记录的失败原因；没有记录时 ok 为 false。
func (a *App) botFailure(id string) (reason string, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	reason, ok = a.failed[id]
	return reason, ok
}

// lookupBotConfig 按 id 查找已加载的 Bot 配置。
func (a *App) lookupBotConfig(id string) (config.BotConfig, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	bc, ok := a.botCfgs[id]
	if !ok {
		return config.BotConfig{}, fmt.Errorf("app: unknown bot %q", id)
	}
	return bc, nil
}

// StartBot 用最新密钥装配并启动单个已配置 Bot。
//
// 初始化或启动失败时把该 Bot 标为 failed 并返回错误，不影响其他 Bot。
func (a *App) StartBot(id string) error {
	unlock := a.lockBotOp(id)
	defer unlock()
	bc, err := a.lookupBotConfig(id)
	if err != nil {
		return err
	}
	return a.startBotLocked(bc)
}

// startBotLocked 在已持有该 Bot 操作锁时启动单个 Bot。
func (a *App) startBotLocked(bc config.BotConfig) error {
	if a.mgr.IsRunning(bc.ID) {
		return nil
	}
	a.mu.Lock()
	runCtx := a.runCtx
	stopped := a.stopped
	a.mu.Unlock()
	if stopped {
		return fmt.Errorf("app: server is stopping")
	}
	if runCtx == nil {
		runCtx = context.Background()
	}
	_ = a.mgr.Stop(bc.ID)

	if err := a.launchBot(runCtx, bc); err != nil {
		if a.mgr.IsRunning(bc.ID) {
			a.clearBotFailure(bc.ID)
			return nil
		}
		a.recordBotFailure(bc.ID, err)
		return err
	}
	return nil
}

// StopBot stops a single bot instance without affecting sibling bots.
func (a *App) StopBot(id string) error {
	unlock := a.lockBotOp(id)
	defer unlock()
	if _, err := a.lookupBotConfig(id); err != nil {
		return err
	}
	return a.mgr.Stop(id)
}

// RestartBot 停止指定 Bot，按当前配置和最新密钥重建并启动。
//
// 不影响 Server、Ops 或其他 Bot。停止阶段的错误会记日志；重建失败时
// 由 [App.startBotLocked] 把该 Bot 标为 failed 并返回原因。
func (a *App) RestartBot(id string) error {
	unlock := a.lockBotOp(id)
	defer unlock()
	bc, err := a.lookupBotConfig(id)
	if err != nil {
		return err
	}
	if stopErr := a.mgr.Stop(id); stopErr != nil {
		a.logger.Warn("app: bot stop before rebuild returned error", "bot_id", id, "err", stopErr)
	}
	return a.startBotLocked(bc)
}
