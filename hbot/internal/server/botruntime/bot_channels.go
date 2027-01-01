package botruntime

import (
	"fmt"
	"strings"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/irc"
	"github.com/SongZihuan/hbot/telegram"
)

// buildEndpoints 将配置中的外部 MCP 端点转换为 [botcore.Option] 切片。
//
// HTTP 端点的 headers 与 stdio 端点的 env 均仅在发请求或启动子进程瞬间替换 `${secret.名称}`。
func (r *Runtime) buildEndpoints(bc config.BotConfig) ([]botcore.Option, error) {
	resolve := newSecretResolver(r.secrets, bc.ID)
	opts := make([]botcore.Option, 0, len(bc.Endpoints))
	for _, ep := range bc.Endpoints {
		if ep.Kind == "stdio" && len(ep.Env) > 0 {
			bridge := &stdioEnvBridge{
				id:      ep.ID,
				command: ep.Command,
				args:    append([]string(nil), ep.Args...),
				env:     cloneStringMap(ep.Env),
				resolve: resolve,
			}
			opts = append(opts, botcore.WithEmbeddedMCP(ep.ID, bridge))
			continue
		}
		epCfg := botcore.EndpointConfig{
			ID:      ep.ID,
			Kind:    botcore.EndpointKind(ep.Kind),
			URL:     ep.URL,
			Command: ep.Command,
			Args:    append([]string(nil), ep.Args...),
		}
		if ep.Kind == "http" && len(ep.Headers) > 0 {
			epCfg.AuthInjector = &headerMapInjector{
				headers: cloneStringMap(ep.Headers),
				resolve: resolve,
			}
		}
		opts = append(opts, botcore.WithEndpoint(epCfg))
	}
	return opts, nil
}

// buildTelegramOption 按 Bot 配置装配内嵌 Telegram MCP 通道，不回退到默认密钥名。
func (r *Runtime) buildTelegramOption(bc config.BotConfig) (botcore.Option, error) {
	resolve := newSecretResolver(r.secrets, bc.ID)
	tgToken, err := resolve(bc.Telegram.Token)
	if err != nil {
		return nil, fmt.Errorf("botruntime: bot %q telegram token: %w", bc.ID, err)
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

// buildIRCOption 按 Bot 配置装配内嵌 IRC MCP。`irc.token` 为空时按无密码连接，不回退到默认密钥名。
func (r *Runtime) buildIRCOption(bc config.BotConfig) (botcore.Option, error) {
	password := ""
	if strings.TrimSpace(bc.IRC.Token) != "" {
		resolve := newSecretResolver(r.secrets, bc.ID)
		var err error
		password, err = resolve(bc.IRC.Token)
		if err != nil {
			return nil, fmt.Errorf("botruntime: bot %q irc token: %w", bc.ID, err)
		}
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
