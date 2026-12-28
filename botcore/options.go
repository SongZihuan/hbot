package botcore

import "log/slog"

type options struct {
	endpoints []EndpointConfig
	triage    EventTriage
	logger    *slog.Logger
}

// Option configures a botcore.Instance at construction time.
type Option func(*options)

// WithEndpoint registers an external or custom MCP endpoint.
func WithEndpoint(cfg EndpointConfig) Option {
	return func(o *options) {
		o.endpoints = append(o.endpoints, cfg)
	}
}

// WithEmbeddedMCP mounts an in-process MCP server (such as telegram/) over net.Pipe.
func WithEmbeddedMCP(id string, srv EmbeddedMCPServer) Option {
	return func(o *options) {
		o.endpoints = append(o.endpoints, EndpointConfig{
			ID:       id,
			Kind:     EndpointEmbedded,
			Embedded: srv,
		})
	}
}

// WithTriage overrides the default event triage dispatcher.
func WithTriage(t EventTriage) Option {
	return func(o *options) {
		o.triage = t
	}
}

// WithLogger sets the structured logger used by the instance.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) {
		o.logger = l
	}
}
