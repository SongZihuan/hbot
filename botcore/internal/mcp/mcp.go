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
	// EndpointHTTP 表示通过 HTTP/SSE 连接的 MCP 端点。
	EndpointHTTP EndpointKind = "http"
	// EndpointStdio 表示通过标准输入输出拉起的 MCP 端点。
	EndpointStdio EndpointKind = "stdio"
	// EndpointEmbedded 表示通过进程内字节流挂载的 MCP 端点。
	EndpointEmbedded EndpointKind = "embedded"
)

// EndpointConfig 描述一个外部或嵌入式 MCP 端点。
type EndpointConfig struct {
	// ID 是端点标识，也是工具限定名前缀。
	ID string
	// Kind 指定连接方式。
	Kind EndpointKind
	// URL 是 HTTP 端点地址。
	URL string
	// Command 是 stdio 命令。
	Command string
	// Args 是 stdio 命令参数。
	Args []string
	// HTTPClient 可选，用于 HTTP 端点。
	HTTPClient *http.Client
	// AuthInjector 可选，在 HTTP 传输边界注入凭据。
	AuthInjector core.HTTPAuthInjector
	// Embedded 是进程内 MCP Server。
	Embedded core.EmbeddedMCPServer
}

// HubOptions 配置 Hub。
type HubOptions struct {
	// Registry 可选；为空时 Hub 自建工具注册表。
	Registry *core.CapabilityRegistry
	// State 可选，用于恢复与推进事件 cursor。
	State core.StateStore
	// PollInterval 是 poll 空结果后的等待间隔。
	PollInterval time.Duration
	// PollWaitSec 是单次 events/poll 的长轮询等待秒数。
	PollWaitSec int
	// Logger 可选；为空时使用 slog.Default。
	Logger *slog.Logger
}

// endpointHandle 保存单个已连接端点的客户端与会话。
type endpointHandle struct {
	cfg     EndpointConfig
	client  *mcp.Client
	session *mcp.ClientSession
}

// Hub 管理全部 MCP 端点会话、工具发现、ToolListChanged 热更新，以及 SEP-3415 事件轮询与拦截。
//
// 由 [NewHub] 构造，[Hub.Start] 后才建立连接。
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

// NewHub 构造 [Hub]，此时尚未建立连接。
//
// 未设置的 PollInterval、PollWaitSec 与 Logger 会写入默认值。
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
//
// 任一端点连接失败时会关闭已连上的端点并返回错误。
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

// enqueueEvent 把 SEP-3415 信封规范化后送入 Hub 事件通道。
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
//
// 多个端点关闭失败时返回第一个错误。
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
