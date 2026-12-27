package botcore

import (
	"log/slog"

	"github.com/SongZihuan/hbot/contract"
)

type options struct {
	endpoints []EndpointConfig
	model     contract.Model
	memory    contract.MemoryStore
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
func WithEmbeddedMCP(id string, srv contract.EmbeddedMCPServer) Option {
	return func(o *options) {
		o.endpoints = append(o.endpoints, EndpointConfig{
			ID:       id,
			Kind:     EndpointEmbedded,
			Embedded: srv,
		})
	}
}

// WithModel overrides the built-in LLM communication adapter.
func WithModel(m contract.Model) Option {
	return func(o *options) {
		o.model = m
	}
}

// WithMemory overrides the built-in SQLite MemoryStore.
func WithMemory(s contract.MemoryStore) Option {
	return func(o *options) {
		o.memory = s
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
