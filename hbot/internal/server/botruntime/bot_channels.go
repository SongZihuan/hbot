package botruntime

import (
	"errors"
	"fmt"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/irc"
	"github.com/SongZihuan/hbot/secret"
	"github.com/SongZihuan/hbot/telegram"
)

// buildEndpoints 将配置中的外部 MCP 端点转换为 [botcore.Option] 切片。
func (r *Runtime) buildEndpoints(bc config.BotConfig) ([]botcore.Option, error) {
	opts := make([]botcore.Option, 0, len(bc.Endpoints))
	for _, ep := range bc.Endpoints {
		epCfg := botcore.EndpointConfig{
			ID:      ep.ID,
			Kind:    botcore.EndpointKind(ep.Kind),
			URL:     ep.URL,
			Command: ep.Command,
			Args:    ep.Args,
		}
		if ep.SecretScope != "" {
			inj, err := r.secrets.HeaderInjector(bc.ID, ep.SecretScope, ep.AuthHeader)
			if err != nil {
				return nil, fmt.Errorf("botruntime: bot %q endpoint %q credential (%s): %w", bc.ID, ep.ID, ep.SecretScope, err)
			}
			epCfg.AuthInjector = inj
		}
		opts = append(opts, botcore.WithEndpoint(epCfg))
	}
	return opts, nil
}

// buildTelegramOption 按 Bot 配置装配内嵌 Telegram MCP 通道。
func (r *Runtime) buildTelegramOption(bc config.BotConfig) (botcore.Option, error) {
	tgToken, err := r.secrets.Get(bc.ID, bc.Telegram.SecretScope)
	if err != nil {
		return nil, fmt.Errorf("botruntime: bot %q telegram credential (%s): %w", bc.ID, bc.Telegram.SecretScope, err)
	}
	tgSvc, err := telegram.NewService(telegram.Config{
		BotToken:       tgToken,
		AllowedChatIDs: bc.Telegram.AllowedChatIDs,
		APIBaseURL:     bc.Telegram.APIBaseURL,
		Logger:         r.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("botruntime: bot %q init telegram: %w", bc.ID, err)
	}
	tgSrv, err := telegram.NewServer(tgSvc)
	if err != nil {
		return nil, fmt.Errorf("botruntime: bot %q init telegram mcp: %w", bc.ID, err)
	}
	return botcore.WithEmbeddedMCP("telegram", tgSrv), nil
}

// buildIRCOption 按 Bot 配置装配内嵌 IRC MCP。密码缺失时按无密码连接本机服务器。
func (r *Runtime) buildIRCOption(bc config.BotConfig) (botcore.Option, error) {
	password, err := r.secrets.Get(bc.ID, bc.IRC.SecretScope)
	if err != nil && !errors.Is(err, secret.ErrNotFound) {
		return nil, fmt.Errorf("botruntime: bot %q irc credential (%s): %w", bc.ID, bc.IRC.SecretScope, err)
	}
	if errors.Is(err, secret.ErrNotFound) {
		password = ""
	}
	svc, err := irc.NewService(irc.Config{
		Addr:     bc.IRC.Addr,
		Nick:     bc.IRC.Nick,
		Password: password,
		UseTLS:   bc.IRC.TLS,
		Logger:   r.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("botruntime: bot %q init irc: %w", bc.ID, err)
	}
	srv, err := irc.NewServer(svc)
	if err != nil {
		return nil, fmt.Errorf("botruntime: bot %q init irc mcp: %w", bc.ID, err)
	}
	return botcore.WithEmbeddedMCP("irc", srv), nil
}
