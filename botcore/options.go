package botcore

import "log/slog"

// options 收集 New 的可选装配项，避免把可变依赖塞进 Config。
type options struct {
	endpoints []EndpointConfig
	triage    EventTriage
	logger    *slog.Logger
}

// Option 在构造时配置 botcore.Instance。
type Option func(*options)

// WithEndpoint 注册外部或自定义 MCP 端点。
func WithEndpoint(cfg EndpointConfig) Option {
	return func(o *options) {
		o.endpoints = append(o.endpoints, cfg)
	}
}

// WithEmbeddedMCP 通过 net.Pipe 挂载进程内 MCP Server（如 telegram/）。
func WithEmbeddedMCP(id string, srv EmbeddedMCPServer) Option {
	return func(o *options) {
		o.endpoints = append(o.endpoints, EndpointConfig{
			ID:       id,
			Kind:     EndpointEmbedded,
			Embedded: srv,
		})
	}
}

// WithTriage 覆盖默认事件分流器。
func WithTriage(t EventTriage) Option {
	return func(o *options) {
		o.triage = t
	}
}

// WithLogger 设置实例使用的结构化日志器。
func WithLogger(l *slog.Logger) Option {
	return func(o *options) {
		o.logger = l
	}
}
