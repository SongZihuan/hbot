package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolBinding 把模型可见的限定工具名映射回端点与原始工具名。
type ToolBinding struct {
	// QualifiedName 是限定工具名。
	QualifiedName string
	// EndpointID 是所属 MCP 端点 ID。
	EndpointID string
	// OriginalName 是端点原始工具名。
	OriginalName string
	// Spec 是对外暴露的工具说明。
	Spec mcpcontract.ToolSpec
}

// EmbeddedServer 是可选进程内 MCP 端点的最小消费端接口。
type EmbeddedServer interface {
	Name() string
	ServeStream(ctx context.Context, rw io.ReadWriteCloser) error
}

// AuthInjector 在 HTTP 传输边界注入凭据。
type AuthInjector interface {
	RoundTripper(base http.RoundTripper) http.RoundTripper
}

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
	// EnvFunc 可选，在启动 stdio 子进程时返回额外环境变量（每项形如 `KEY=VALUE`），同名键覆盖继承值。
	EnvFunc func() ([]string, error)
	// HTTPClient 可选，用于 HTTP 端点。
	HTTPClient *http.Client
	// AuthInjector 可选，在 HTTP 传输边界注入凭据。
	AuthInjector AuthInjector
	// Embedded 是进程内 MCP Server。
	Embedded EmbeddedServer
}

// HubOptions 配置 [Hub]。
type HubOptions struct {
	// Registry 可选；为空时 Hub 自建工具注册表。
	Registry *CapabilityRegistry
	// Cursors 可选，用于在启动 poll 前恢复事件游标。
	Cursors mcpcontract.CursorReader
	// PollInterval 是 poll 空结果后的等待间隔；<=0 时默认 2 秒。
	PollInterval time.Duration
	// PollWaitSec 是单次 events/poll 的长轮询等待秒数；<=0 时默认 10。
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
// 同时实现 common/mcp 的 EventSource 与 Toolset。由 [NewHub] 构造，[Hub.Start] 后才建立连接。
type Hub struct {
	opts     HubOptions
	configs  []EndpointConfig
	registry *CapabilityRegistry
	events   chan mcpcontract.Observation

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
		reg = NewCapabilityRegistry()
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
		events:   make(chan mcpcontract.Observation, 128),
		handles:  make(map[string]*endpointHandle),
	}
}

// Start 使用 ctx 完成全部已配置端点的连接握手与首次工具拉取，并以独立运行期上下文启动事件监视。
//
// 传入的 ctx 仅用于启动阶段；连接建立后的事件监视、嵌入式服务与 stdio 进程生命周期由 [Hub.Close] 控制。
// 任一端点连接失败时会关闭已连上的端点并返回错误。
func (h *Hub) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(context.Background())
	h.mu.Lock()
	h.cancel = cancel
	h.mu.Unlock()

	for _, cfg := range h.configs {
		if err := h.connectEndpoint(ctx, runCtx, cfg); err != nil {
			_ = h.Close()
			return fmt.Errorf("mcp: connect endpoint %q: %w", cfg.ID, err)
		}
	}
	return nil
}

// Run 持续从事件通道读取规范化观察并投递到 emit，实现 common/mcp 的 EventSource。
func (h *Hub) Run(ctx context.Context, emit mcpcontract.ObservationSink) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case obs, ok := <-h.events:
			if !ok {
				return nil
			}
			if !emit(ctx, obs) {
				return nil
			}
		}
	}
}

// enqueueEvent 把 SEP-3415 信封规范化后送入 Hub 事件通道。
func (h *Hub) enqueueEvent(ctx context.Context, endpointID string, env contract.EventEnvelope) {
	text := string(env.Data)
	var payload struct {
		Text string `json:"text"`
	}
	if len(env.Data) > 0 && json.Unmarshal(env.Data, &payload) == nil && payload.Text != "" {
		text = payload.Text
	}
	ts := env.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	obs := mcpcontract.Observation{
		EndpointID: endpointID,
		EventID:    env.EventID,
		EventName:  env.EventName,
		Cursor:     env.Cursor,
		Text:       text,
		RawData:    env.Data,
		Timestamp:  ts,
	}
	select {
	case h.events <- obs:
	case <-ctx.Done():
	}
}

// Events 返回汇聚全部端点的 SEP-3415 入站观察通道。
func (h *Hub) Events() <-chan mcpcontract.Observation {
	return h.events
}

// Close 断开全部端点，并等待后台协程退出。
//
// 重复调用是安全的；多个端点关闭失败时返回第一个错误。
func (h *Hub) Close() error {
	h.mu.Lock()
	cancel := h.cancel
	h.cancel = nil
	handles := make([]*endpointHandle, 0, len(h.handles))
	for _, hd := range h.handles {
		handles = append(handles, hd)
	}
	h.handles = make(map[string]*endpointHandle)
	h.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	var firstErr error
	for _, hd := range handles {
		if err := hd.session.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	h.wg.Wait()
	return firstErr
}
