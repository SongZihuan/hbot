package config

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// ValidateBotID 校验 bot_id 是否合法且不含路径分隔符或 `..`。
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

// ValidateBot 校验单个 Bot 定义的结构字段与必填项。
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
	if err := validateIRC(b.ID, &b.IRC); err != nil {
		return err
	}
	return validateEndpoints(b.ID, b.Endpoints)
}

// validateLLM 校验模型提供商与模型名，不对缺失的 api_key 做任何默认密钥回退。
func validateLLM(label string, llm *LLMConfig) error {
	switch strings.ToLower(strings.TrimSpace(llm.Provider)) {
	case "openai", "anthropic":
	default:
		return fmt.Errorf("config: %s.provider must be openai or anthropic, got %q", label, llm.Provider)
	}
	if strings.TrimSpace(llm.Model) == "" {
		return fmt.Errorf("config: %s.model is required", label)
	}
	return nil
}

// validateIRC 在启用 IRC 通道时校验服务器地址与昵称。
func validateIRC(botID string, irc *IRCConfig) error {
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

// validateEndpoints 逐项校验外部 MCP 端点的 ID、类型、传输专属字段与必要地址/命令。
func validateEndpoints(botID string, endpoints []EndpointConfig) error {
	for j := range endpoints {
		ep := &endpoints[j]
		ep.ID = strings.TrimSpace(ep.ID)
		if ep.ID == "" {
			return fmt.Errorf("config: bots[%s].endpoints[%d].id is required", botID, j)
		}
		if err := validateEndpoint(botID, ep); err != nil {
			return err
		}
	}
	return nil
}

// validateEndpoint 校验单个 MCP 端点：http 禁止 env，stdio 禁止 headers 且 env 键名不能为空或含 `=`。
func validateEndpoint(botID string, ep *EndpointConfig) error {
	switch ep.Kind {
	case "http":
		if strings.TrimSpace(ep.URL) == "" {
			return fmt.Errorf("config: bots[%s].endpoints[%s].url is required", botID, ep.ID)
		}
		if len(ep.Env) > 0 {
			return fmt.Errorf("config: bots[%s].endpoints[%s].env is not allowed on http endpoint", botID, ep.ID)
		}
		return nil
	case "stdio":
		if strings.TrimSpace(ep.Command) == "" {
			return fmt.Errorf("config: bots[%s].endpoints[%s].command is required", botID, ep.ID)
		}
		if len(ep.Headers) > 0 {
			return fmt.Errorf("config: bots[%s].endpoints[%s].headers is not allowed on stdio endpoint", botID, ep.ID)
		}
		return validateEnvKeys(botID, ep.ID, ep.Env)
	default:
		return fmt.Errorf("config: bots[%s].endpoints[%s].kind must be http or stdio", botID, ep.ID)
	}
}

// validateEnvKeys 检查 stdio 端点的环境变量键名非空且不含 `=`。
func validateEnvKeys(botID, epID string, env map[string]string) error {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.TrimSpace(k) == "" || strings.Contains(k, "=") {
			return fmt.Errorf("config: bots[%s].endpoints[%s].env key %q is invalid", botID, epID, k)
		}
	}
	return nil
}
