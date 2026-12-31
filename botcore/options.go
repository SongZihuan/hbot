package botcore

import "log/slog"

// options 收集 [New] 的可选装配项。
type options struct {
	// endpoints 是待连接的外部或嵌入式 MCP 端点配置。
	endpoints []EndpointConfig
	// memoryStore 可选；覆盖默认轻状态包 Markdown 记忆存储。
	memoryStore MemoryStore
	// todoStore 可选；覆盖默认轻状态包 todo.json 任务存储。
	todoStore TodoStore
	// logger 是可选结构化日志器。
	logger *slog.Logger
}

// Option 在构造时配置 [Instance]。
type Option func(*options)

// WithEndpoint 注册外部或自定义 MCP 端点。
func WithEndpoint(cfg EndpointConfig) Option {
	return func(o *options) { o.endpoints = append(o.endpoints, cfg) }
}

// WithEmbeddedMCP 通过 net.Pipe 挂载进程内 [EmbeddedMCPServer]。
func WithEmbeddedMCP(id string, srv EmbeddedMCPServer) Option {
	return func(o *options) {
		o.endpoints = append(o.endpoints, EndpointConfig{ID: id, Kind: EndpointEmbedded, Embedded: srv})
	}
}

// WithMemoryStore 替换默认的长期记忆持久化存储实现。
func WithMemoryStore(s MemoryStore) Option {
	return func(o *options) { o.memoryStore = s }
}

// WithTodoStore 替换默认的待办任务持久化存储实现。
func WithTodoStore(s TodoStore) Option {
	return func(o *options) { o.todoStore = s }
}

// WithLogger 设置实例使用的结构化日志器。
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}
