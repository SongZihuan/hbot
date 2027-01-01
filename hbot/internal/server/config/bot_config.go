package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	yamlv3 "gopkg.in/yaml.v3"
)

// BotConfig 定义单个受管单一主体 Bot 实例的配置。
//
// 定义以 YAML 原文（保留 `${secret.名称}` 引用）持久化在对应 Bot 的 `state.db` 中。
type BotConfig struct {
	// ID 是 Bot 的唯一标识符。
	ID string `yaml:"id"`
	// SystemPrompt 是注入模型上下文的系统提示词；禁止包含 `${secret.` 引用。
	SystemPrompt string `yaml:"system_prompt,omitempty"`
	// MaxTokens 是兼容顶层配置项的 token 上限预留字段。
	MaxTokens int `yaml:"max_tokens,omitempty"`
	// TimelineLimit 是传给 botcore 的时间线最近消息窗口上限。
	TimelineLimit int `yaml:"timeline_limit,omitempty"`
	// CompactThreshold 是触发时间线滚动摘要压缩的阈值。
	CompactThreshold int `yaml:"compact_threshold,omitempty"`
	// PollInterval 是 MCP 事件轮询间隔（Go duration 字符串，如 `2s`）。
	PollInterval string `yaml:"poll_interval,omitempty"`
	// LLM 描述模型服务端点与 API 密钥引用。
	LLM LLMConfig `yaml:"llm"`
	// Telegram 配置可选的内嵌 Telegram MCP 通道。
	Telegram TelegramConfig `yaml:"telegram,omitempty"`
	// IRC 配置可选的内嵌 IRC 开发私聊 MCP 通道。
	IRC IRCConfig `yaml:"irc,omitempty"`
	// Endpoints 列出挂载到该 Bot 的全部外部标准 MCP 端点。
	Endpoints []EndpointConfig `yaml:"endpoints,omitempty"`
	// EventLogDisabled 为 true 时关闭结构化运行事件日志；默认 false 保持开启。
	EventLogDisabled bool `yaml:"event_log_disabled,omitempty"`
	// EventLogRetainDays 指定事件日志 JSONL 文件保留天数；0 表示采用 botcore 默认值 30，负数表示永久保留。
	EventLogRetainDays int `yaml:"event_log_retain_days,omitempty"`
}

// LLMConfig 描述 Bot 使用的大模型端点配置。
type LLMConfig struct {
	// Provider 是模型提供商标识（openai 或 anthropic）。
	Provider string `yaml:"provider"`
	// Model 是目标模型名称。
	Model string `yaml:"model"`
	// BaseURL 是可选的自定义 API 基础地址。
	BaseURL string `yaml:"base_url,omitempty"`
	// WireMode 指定 OpenAI 兼容协议模式（如 chat_completions）。
	WireMode string `yaml:"wire_mode,omitempty"`
	// MaxTokens 指定单次模型响应的最大输出 token 数。
	MaxTokens int `yaml:"max_tokens,omitempty"`
	// APIKey 是 API 密钥模板字段，支持 `${secret.名称}` 引用并在发请求时替换。
	APIKey string `yaml:"api_key,omitempty"`
}

// TelegramConfig 启用官方起步模块 `telegram` 的内嵌 MCP 服务。
type TelegramConfig struct {
	// Enabled 为 true 时启用 Telegram 通道。
	Enabled bool `yaml:"enabled"`
	// AllowedChatIDs 限制允许与 Bot 交互的 Telegram 会话 ID 列表。
	AllowedChatIDs []int64 `yaml:"allowed_chat_ids,omitempty"`
	// APIBaseURL 是可选的 Telegram Bot API 覆盖地址（常用于代理或测试桩）。
	APIBaseURL string `yaml:"api_base_url,omitempty"`
	// Token 是 Telegram Bot Token 模板字段，支持 `${secret.名称}` 引用并在启动通道时替换。
	Token string `yaml:"token,omitempty"`
}

// IRCConfig 启用内嵌 `irc` MCP 开发通道。hbot 只作为客户端连接外部 IRC 服务器。
type IRCConfig struct {
	// Enabled 为 true 时连接 IRC 并把私聊注入同一个 Bot。
	Enabled bool `yaml:"enabled"`
	// Addr 是 IRC 服务器地址，例如 `127.0.0.1:6667`。
	Addr string `yaml:"addr,omitempty"`
	// Nick 是 Bot 在 IRC 上使用的昵称。
	Nick string `yaml:"nick,omitempty"`
	// TLS 为 true 时使用 TLS 连接。
	TLS bool `yaml:"tls,omitempty"`
	// Token 是 IRC 服务器密码或 SASL 密码模板字段，支持 `${secret.名称}` 引用。
	Token string `yaml:"token,omitempty"`
}

// EndpointConfig 配置单个外部标准 MCP 端点。
type EndpointConfig struct {
	// ID 是端点在当前 Bot 内的唯一标识。
	ID string `yaml:"id"`
	// Kind 指定传输类型，必须为 `http` 或 `stdio`。
	Kind string `yaml:"kind"`
	// URL 是 `http` 类型端点的服务地址。
	URL string `yaml:"url,omitempty"`
	// Command 是 `stdio` 类型端点启动子进程的可执行命令。
	Command string `yaml:"command,omitempty"`
	// Args 是传给 `stdio` 子进程的命令行参数。
	Args []string `yaml:"args,omitempty"`
	// Headers 是 `http` 类型端点的附加请求头，值支持 `${secret.名称}` 引用并在发请求时替换。
	Headers map[string]string `yaml:"headers,omitempty"`
	// Env 是 `stdio` 类型端点的附加环境变量，值支持 `${secret.名称}` 引用并在启动子进程时替换。
	Env map[string]string `yaml:"env,omitempty"`
}

// ParseBotYAML 严格解析一份 Bot 定义 YAML 并校验基础字段、标量类型与 `${secret.名称}` 位置。
//
// 解析要求：
//   - 使用 `yaml.v3` 严格模式（KnownFields）：未知字段及已删除的旧字段（如 `secret_scope`、`auth_header`）会被拒绝。
//   - 检查 YAML 节点 tag：整数字段拒绝小数或字符串，字符串字段（含 headers/env 值）拒绝数字、布尔等非字符串标量。
//   - 可选结构体字段的 YAML 空值（如 `system_prompt:`、`null`、`~`）按“未设置”处理；必填字段与集合元素空值仍报错。
//   - 只接受单个 YAML 文档。
//   - expectID 非空时必须与定义中的 `id` 一致（定义省略 `id` 时回填 expectID）。
func ParseBotYAML(raw []byte, expectID string) (BotConfig, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return BotConfig{}, errors.New("config: empty bot definition")
	}
	nodeDec := yamlv3.NewDecoder(bytes.NewReader(raw))
	var doc yamlv3.Node
	if err := nodeDec.Decode(&doc); err != nil {
		return BotConfig{}, fmt.Errorf("config: parse bot definition: %w", err)
	}
	var extra any
	if err := nodeDec.Decode(&extra); err != io.EOF {
		return BotConfig{}, errors.New("config: bot definition must contain a single YAML document")
	}
	if err := validateYAMLNode("bot", &doc, reflect.TypeOf(BotConfig{})); err != nil {
		return BotConfig{}, fmt.Errorf("config: parse bot definition: %w", err)
	}

	dec := yamlv3.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var bc BotConfig
	if err := dec.Decode(&bc); err != nil {
		return BotConfig{}, fmt.Errorf("config: parse bot definition: %w", err)
	}
	expectID = strings.TrimSpace(expectID)
	if strings.TrimSpace(bc.ID) == "" && expectID != "" {
		bc.ID = expectID
	}
	if expectID != "" && strings.TrimSpace(bc.ID) != expectID {
		return BotConfig{}, fmt.Errorf("config: bot definition id %q does not match %q", bc.ID, expectID)
	}
	if err := ValidateBot(&bc); err != nil {
		return BotConfig{}, err
	}
	if _, err := ExtractSecretRefs(bc); err != nil {
		return BotConfig{}, err
	}
	return bc, nil
}

// validateYAMLNode 递归校验 YAML 节点 tag 是否与目标 Go 类型严格匹配。
func validateYAMLNode(path string, node *yamlv3.Node, target reflect.Type) error {
	if node == nil {
		return nil
	}
	if node.Kind == yamlv3.DocumentNode {
		if len(node.Content) == 0 {
			return nil
		}
		return validateYAMLNode(path, node.Content[0], target)
	}
	if node.Kind == yamlv3.AliasNode {
		return validateYAMLNode(path, node.Alias, target)
	}
	switch target.Kind() {
	case reflect.String:
		return expectScalarTag(path, node, "!!str")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return expectScalarTag(path, node, "!!int")
	case reflect.Bool:
		return expectScalarTag(path, node, "!!bool")
	case reflect.Slice:
		return validateYAMLSeq(path, node, target.Elem())
	case reflect.Map:
		return validateYAMLMap(path, node, target)
	case reflect.Struct:
		return validateYAMLStruct(path, node, target)
	default:
		return nil
	}
}

// expectScalarTag 要求 node 为标量节点且 ShortTag 精确等于 wantTag。
func expectScalarTag(path string, node *yamlv3.Node, wantTag string) error {
	if node.Kind != yamlv3.ScalarNode || node.ShortTag() != wantTag {
		return fmt.Errorf("%s must be %s, got %s", path, wantTag, node.ShortTag())
	}
	return nil
}

// validateYAMLSeq 校验 YAML 序列元素类型；显式 `null` 视为空切片。
func validateYAMLSeq(path string, node *yamlv3.Node, elemType reflect.Type) error {
	if node.Kind == yamlv3.ScalarNode && node.ShortTag() == "!!null" {
		return nil
	}
	if node.Kind != yamlv3.SequenceNode {
		return fmt.Errorf("%s must be a sequence, got %s", path, node.ShortTag())
	}
	for i, item := range node.Content {
		if err := validateYAMLNode(fmt.Sprintf("%s[%d]", path, i), item, elemType); err != nil {
			return err
		}
	}
	return nil
}

// validateYAMLMap 校验 YAML 映射键值类型；显式 `null` 视为空映射。
func validateYAMLMap(path string, node *yamlv3.Node, target reflect.Type) error {
	if node.Kind == yamlv3.ScalarNode && node.ShortTag() == "!!null" {
		return nil
	}
	if node.Kind != yamlv3.MappingNode {
		return fmt.Errorf("%s must be a mapping, got %s", path, node.ShortTag())
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		kNode, vNode := node.Content[i], node.Content[i+1]
		if err := validateYAMLNode(path+" key", kNode, target.Key()); err != nil {
			return err
		}
		if err := validateYAMLNode(fmt.Sprintf("%s[%s]", path, kNode.Value), vNode, target.Elem()); err != nil {
			return err
		}
	}
	return nil
}

// isYAMLNull 报告节点（解引用别名后）是否为 YAML 空值标量（`null`、`~` 或空值）。
func isYAMLNull(node *yamlv3.Node) bool {
	for node != nil && node.Kind == yamlv3.AliasNode {
		node = node.Alias
	}
	return node != nil && node.Kind == yamlv3.ScalarNode && node.ShortTag() == "!!null"
}

// validateYAMLStruct 校验 YAML 映射字段类型；未知字段留给 KnownFields 解码器统一报错。
//
// 除顶层 `bot.id` 外，结构体字段的 YAML 空值按“未设置”跳过类型检查，必填性由 [ValidateBot] 统一拦截。
func validateYAMLStruct(path string, node *yamlv3.Node, target reflect.Type) error {
	if isYAMLNull(node) {
		return nil
	}
	if node.Kind != yamlv3.MappingNode {
		return fmt.Errorf("%s must be a mapping, got %s", path, node.ShortTag())
	}
	fields := yamlStructFields(target)
	for i := 0; i+1 < len(node.Content); i += 2 {
		kNode, vNode := node.Content[i], node.Content[i+1]
		ft, ok := fields[kNode.Value]
		if !ok {
			continue
		}
		if isYAMLNull(vNode) && (path != "bot" || kNode.Value != "id") {
			continue
		}
		if err := validateYAMLNode(path+"."+kNode.Value, vNode, ft); err != nil {
			return err
		}
	}
	return nil
}

// yamlStructFields 按 `yaml` 标签收集结构体导出字段名与类型映射。
func yamlStructFields(target reflect.Type) map[string]reflect.Type {
	out := make(map[string]reflect.Type, target.NumField())
	for i := 0; i < target.NumField(); i++ {
		f := target.Field(i)
		tag := strings.Split(f.Tag.Get("yaml"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}
		out[tag] = f.Type
	}
	return out
}

// MarshalBotYAML 把 Bot 定义编码为 YAML，保留 `${secret.名称}` 引用原文。
func MarshalBotYAML(bc BotConfig) ([]byte, error) {
	raw, err := yamlv3.Marshal(&bc)
	if err != nil {
		return nil, fmt.Errorf("config: marshal bot %q: %w", bc.ID, err)
	}
	return raw, nil
}
