package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// EndpointKind 标识 MCP 端点的连接方式。
type EndpointKind string

const (
	EndpointHTTP     EndpointKind = "http"
	EndpointStdio    EndpointKind = "stdio"
	EndpointEmbedded EndpointKind = "embedded"
)

// EndpointConfig 描述一个外部或嵌入式 MCP 端点。
type EndpointConfig struct {
	ID           string
	Kind         EndpointKind
	URL          string
	Command      string
	Args         []string
	HTTPClient   *http.Client
	AuthInjector core.HTTPAuthInjector
	Embedded     core.EmbeddedMCPServer
}

// HubOptions 配置 Hub。
type HubOptions struct {
	Registry     *core.CapabilityRegistry
	Memory       core.MemoryStore
	PollInterval time.Duration
	PollWaitSec  int
	Logger       *slog.Logger
}

type endpointHandle struct {
	cfg     EndpointConfig
	client  *mcp.Client
	session *mcp.ClientSession
}

// Hub 管理全部 MCP 端点会话、工具发现、ToolListChanged 热更新，
// 以及 SEP-3415 事件轮询与拦截。
type Hub struct {
	opts     HubOptions
	configs  []EndpointConfig
	registry *core.CapabilityRegistry
	events   chan core.IncomingEvent

	mu      sync.RWMutex
	handles map[string]*endpointHandle

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewHub 构造 Hub，此时尚未建立连接。
func NewHub(configs []EndpointConfig, opts HubOptions) *Hub {
	reg := opts.Registry
	if reg == nil {
		reg = core.NewCapabilityRegistry()
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 2 * time.Second
	}
	if opts.PollWaitSec <= 0 {
		opts.PollWaitSec = 10
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	opts.Registry = reg
	return &Hub{
		opts:     opts,
		configs:  slices.Clone(configs),
		registry: reg,
		events:   make(chan core.IncomingEvent, 128),
		handles:  make(map[string]*endpointHandle),
	}
}

// Start 连接全部已配置端点，刷新工具并启动事件监视。
func (h *Hub) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	h.cancel = cancel

	for _, cfg := range h.configs {
		if err := h.connectEndpoint(runCtx, cfg); err != nil {
			_ = h.Close()
			return fmt.Errorf("mcp: connect endpoint %q: %w", cfg.ID, err)
		}
	}
	return nil
}

func (h *Hub) enqueueEvent(ctx context.Context, endpointID string, env contract.EventEnvelope) {
	text := string(env.Data)
	var payload struct {
		Text string `json:"text"`
	}
	if len(env.Data) > 0 && json.Unmarshal(env.Data, &payload) == nil {
		if payload.Text != "" {
			text = payload.Text
		}
	}
	ts := env.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	ev := core.IncomingEvent{
		EndpointID: endpointID,
		EventID:    env.EventID,
		EventName:  env.EventName,
		Cursor:     env.Cursor,
		Text:       text,
		RawData:    env.Data,
		Timestamp:  ts,
	}
	select {
	case h.events <- ev:
	case <-ctx.Done():
	}
}

// Events 返回汇聚全部端点的 SEP-3415 入站事件通道。
func (h *Hub) Events() <-chan core.IncomingEvent {
	return h.events
}

// Close 断开全部端点，并等待后台协程退出。
func (h *Hub) Close() error {
	if h.cancel != nil {
		h.cancel()
	}
	h.mu.Lock()
	handles := make([]*endpointHandle, 0, len(h.handles))
	for _, hd := range h.handles {
		handles = append(handles, hd)
	}
	h.handles = make(map[string]*endpointHandle)
	h.mu.Unlock()

	var firstErr error
	for _, hd := range handles {
		if err := hd.session.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	h.wg.Wait()
	return firstErr
}
