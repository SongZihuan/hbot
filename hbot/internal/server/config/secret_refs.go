package config

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// secretRefPrefix 是 Bot 定义中密钥模板引用的固定前缀。
const secretRefPrefix = "${secret."

// ExtractSecretRefs 校验 [BotConfig] 中 `${secret.名称}` 的合法位置与语法，并返回去重排序后的密钥名列表。
//
// 允许出现 `${secret.名称}` 的字段仅限：
//   - llm.api_key
//   - telegram.token
//   - irc.token
//   - endpoints[i].headers 每一项的值（键不允许）
//   - endpoints[i].env 每一项的值（键不允许）
//
// 其他任何字符串字段出现 `${secret.` 子串都会直接返回错误。
func ExtractSecretRefs(bc BotConfig) ([]string, error) {
	if err := rejectDisallowedSecretRefs(bc); err != nil {
		return nil, err
	}
	seen := make(map[string]struct{})
	for _, req := range []struct {
		field string
		value string
	}{
		{"llm.api_key", bc.LLM.APIKey},
		{"telegram.token", bc.Telegram.Token},
		{"irc.token", bc.IRC.Token},
	} {
		name, err := requireSecretRef(req.field, req.value)
		if err != nil {
			return nil, err
		}
		if name != "" {
			seen[name] = struct{}{}
		}
	}
	for _, ep := range bc.Endpoints {
		if err := collectMapRefs(fmt.Sprintf("endpoints[%s].headers", ep.ID), ep.Headers, seen); err != nil {
			return nil, err
		}
		if err := collectMapRefs(fmt.Sprintf("endpoints[%s].env", ep.ID), ep.Env, seen); err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// requireSecretRef 要求非空的敏感凭据字段必须是单个 `${secret.名称}` 引用，拒绝明文或混合文本。
func requireSecretRef(field, value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", nil
	}
	if !strings.HasPrefix(trimmed, secretRefPrefix) {
		return "", fmt.Errorf("config: %s must be a ${secret.name} reference", field)
	}
	name, after, err := parseSecretRefAt(trimmed)
	if err != nil {
		return "", fmt.Errorf("config: %s: %w", field, err)
	}
	if after != "" {
		return "", fmt.Errorf("config: %s must be a single ${secret.name} reference", field)
	}
	return name, nil
}

// ResolveSecretTemplate 在单次从左到右扫描中把 tmpl 内的 `${secret.名称}` 替换为 lookup 返回的真实值。
//
// 不会对 lookup 返回的密钥值做二次模板展开，避免递归替换或注入风险。
func ResolveSecretTemplate(tmpl string, lookup func(name string) (string, error)) (string, error) {
	if !strings.Contains(tmpl, secretRefPrefix) {
		return tmpl, nil
	}
	var out strings.Builder
	rest := tmpl
	for {
		idx := strings.Index(rest, secretRefPrefix)
		if idx < 0 {
			out.WriteString(rest)
			return out.String(), nil
		}
		out.WriteString(rest[:idx])
		name, after, err := parseSecretRefAt(rest[idx:])
		if err != nil {
			return "", err
		}
		val, err := lookup(name)
		if err != nil {
			return "", fmt.Errorf("config: resolve secret %q: %w", name, err)
		}
		out.WriteString(val)
		rest = after
	}
}

// rejectDisallowedSecretRefs 检查所有非允许字段及 headers/env 的键名是否误用 `${secret.`。
func rejectDisallowedSecretRefs(bc BotConfig) error {
	checks := []struct {
		field string
		value string
	}{
		{"id", bc.ID},
		{"system_prompt", bc.SystemPrompt},
		{"poll_interval", bc.PollInterval},
		{"llm.provider", bc.LLM.Provider},
		{"llm.model", bc.LLM.Model},
		{"llm.base_url", bc.LLM.BaseURL},
		{"llm.wire_mode", bc.LLM.WireMode},
		{"telegram.api_base_url", bc.Telegram.APIBaseURL},
		{"irc.addr", bc.IRC.Addr},
		{"irc.nick", bc.IRC.Nick},
	}
	for _, c := range checks {
		if err := rejectSecretRef(c.field, c.value); err != nil {
			return err
		}
	}
	for _, ep := range bc.Endpoints {
		if err := rejectEndpointDisallowedRefs(ep); err != nil {
			return err
		}
	}
	return nil
}

// rejectEndpointDisallowedRefs 检查单个 MCP 端点的非允许字段及映射键名是否包含 `${secret.`。
func rejectEndpointDisallowedRefs(ep EndpointConfig) error {
	prefix := fmt.Sprintf("endpoints[%s]", ep.ID)
	checks := []struct {
		field string
		value string
	}{
		{prefix + ".id", ep.ID},
		{prefix + ".kind", ep.Kind},
		{prefix + ".url", ep.URL},
		{prefix + ".command", ep.Command},
	}
	for _, c := range checks {
		if err := rejectSecretRef(c.field, c.value); err != nil {
			return err
		}
	}
	for i, arg := range ep.Args {
		if err := rejectSecretRef(fmt.Sprintf("%s.args[%d]", prefix, i), arg); err != nil {
			return err
		}
	}
	for k := range ep.Headers {
		if err := rejectSecretRef(prefix+".headers key", k); err != nil {
			return err
		}
	}
	for k := range ep.Env {
		if err := rejectSecretRef(prefix+".env key", k); err != nil {
			return err
		}
	}
	return nil
}

// rejectSecretRef 在 value 包含 `${secret.` 前缀时返回指明字段名的错误。
func rejectSecretRef(field, value string) error {
	if strings.Contains(value, secretRefPrefix) {
		return fmt.Errorf("config: secret reference is not allowed in %s", field)
	}
	return nil
}

// collectMapRefs 按排序后的键顺序扫描映射值中的密钥引用，保证错误输出稳定。
func collectMapRefs(prefix string, m map[string]string, seen map[string]struct{}) error {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := collectFieldRefs(fmt.Sprintf("%s[%s]", prefix, k), m[k], seen); err != nil {
			return err
		}
	}
	return nil
}

// collectFieldRefs 扫描单个允许字段中的全部 `${secret.名称}` 引用并写入 seen。
func collectFieldRefs(field, value string, seen map[string]struct{}) error {
	rest := value
	for {
		idx := strings.Index(rest, secretRefPrefix)
		if idx < 0 {
			return nil
		}
		name, after, err := parseSecretRefAt(rest[idx:])
		if err != nil {
			return fmt.Errorf("config: %s: %w", field, err)
		}
		seen[name] = struct{}{}
		rest = after
	}
}

// parseSecretRefAt 解析以 `${secret.` 开头的单个引用片段，返回密钥名及剩余字符串。
func parseSecretRefAt(s string) (name, after string, err error) {
	body := s[len(secretRefPrefix):]
	end := strings.IndexByte(body, '}')
	if end < 0 {
		return "", "", fmt.Errorf("unclosed secret reference %q", s)
	}
	name = body[:end]
	if name == "" {
		return "", "", fmt.Errorf("empty secret reference name in %q", s[:len(secretRefPrefix)+end+1])
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '{' || r == '}' || r == '$' {
			return "", "", fmt.Errorf("invalid secret reference name %q", name)
		}
	}
	return name, body[end+1:], nil
}
