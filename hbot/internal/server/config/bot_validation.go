package config

import (
	"fmt"
	"strings"
	"time"
)

// ValidateBotID 校验 bot_id 能否安全用作 `bot.d/` 文件名。
func ValidateBotID(id string) error {
	return validBotID(id)
}

// validBotID 拒绝空 ID 及包含路径分隔符或 `..` 的非法值。
func validBotID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("config: bot id is required")
	}
	if strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return fmt.Errorf("config: invalid bot id %q", id)
	}
	return nil
}

// ValidateBot 校验单个 Bot 定义并填入安全默认值。
func ValidateBot(b *BotConfig) error {
	b.ID = strings.TrimSpace(b.ID)
	if err := validBotID(b.ID); err != nil {
		return err
	}
	if b.PollInterval != "" {
		if _, err := time.ParseDuration(b.PollInterval); err != nil {
			return fmt.Errorf("config: bots[%s].poll_interval: %w", b.ID, err)
		}
	}
	if err := validateLLM(fmt.Sprintf("bots[%s].llm", b.ID), &b.LLM); err != nil {
		return err
	}
	if strings.TrimSpace(b.Telegram.SecretScope) == "" {
		b.Telegram.SecretScope = "telegram"
	}
	if err := validateIRC(b.ID, &b.IRC); err != nil {
		return err
	}
	return validateEndpoints(b.ID, b.Endpoints)
}

// validateLLM 校验模型提供商、模型名并填充默认 SecretScope。
func validateLLM(label string, llm *LLMConfig) error {
	switch strings.ToLower(strings.TrimSpace(llm.Provider)) {
	case "openai", "anthropic":
	default:
		return fmt.Errorf("config: %s.provider must be openai or anthropic, got %q", label, llm.Provider)
	}
	if strings.TrimSpace(llm.Model) == "" {
		return fmt.Errorf("config: %s.model is required", label)
	}
	if strings.TrimSpace(llm.SecretScope) == "" {
		llm.SecretScope = "llm"
	}
	return nil
}

// validateIRC 填充默认 SecretScope，并在启用时校验地址与昵称。
func validateIRC(botID string, irc *IRCConfig) error {
	if strings.TrimSpace(irc.SecretScope) == "" {
		irc.SecretScope = "irc"
	}
	if !irc.Enabled {
		return nil
	}
	if strings.TrimSpace(irc.Addr) == "" {
		return fmt.Errorf("config: bots[%s].irc.addr is required", botID)
	}
	if strings.TrimSpace(irc.Nick) == "" {
		return fmt.Errorf("config: bots[%s].irc.nick is required", botID)
	}
	return nil
}

// validateEndpoints 逐项校验外部 MCP 端点的 ID、类型与必要地址/命令。
func validateEndpoints(botID string, endpoints []EndpointConfig) error {
	for j := range endpoints {
		ep := &endpoints[j]
		ep.ID = strings.TrimSpace(ep.ID)
		if ep.ID == "" {
			return fmt.Errorf("config: bots[%s].endpoints[%d].id is required", botID, j)
		}
		switch ep.Kind {
		case "http":
			if strings.TrimSpace(ep.URL) == "" {
				return fmt.Errorf("config: bots[%s].endpoints[%s].url is required", botID, ep.ID)
			}
		case "stdio":
			if strings.TrimSpace(ep.Command) == "" {
				return fmt.Errorf("config: bots[%s].endpoints[%s].command is required", botID, ep.ID)
			}
		default:
			return fmt.Errorf("config: bots[%s].endpoints[%s].kind must be http or stdio", botID, ep.ID)
		}
	}
	return nil
}
