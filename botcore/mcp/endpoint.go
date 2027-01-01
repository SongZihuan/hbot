package mcpclient

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// connectEndpoint 使用 startCtx 建立单个 MCP 端点连接并完成首次工具拉取，
// 再以 runCtx 承载工具变更刷新、底层传输、事件拦截与事件监视。
func (h *Hub) connectEndpoint(startCtx, runCtx context.Context, cfg EndpointConfig) error {
	if strings.TrimSpace(cfg.ID) == "" {
		return fmt.Errorf("%w: endpoint ID is required", mcpcontract.ErrInvalidConfig)
	}
	epID := cfg.ID

	var sessionRef *mcp.ClientSession
	var refMu sync.RWMutex

	clientOpts := &mcp.ClientOptions{
		Logger: h.opts.Logger,
		ToolListChangedHandler: func(_ context.Context, _ *mcp.ToolListChangedRequest) {
			refMu.RLock()
			cs := sessionRef
			refMu.RUnlock()
			if cs == nil {
				return
			}
			if err := h.refreshTools(runCtx, epID, cs); err != nil {
				h.opts.Logger.Warn("mcp: refresh tools after notification failed", "endpoint", epID, "err", err)
			}
		},
	}

	client := mcp.NewClient(&mcp.Implementation{
		Name:    "hbot",
		Version: "0.1.0",
	}, clientOpts)

	if err := RegisterEventsClient(client); err != nil {
		return fmt.Errorf("register events methods: %w", err)
	}

	baseTransport, err := h.buildTransport(runCtx, cfg)
	if err != nil {
		return err
	}

	wrapped := &eventInterceptTransport{
		inner: baseTransport,
		onEvent: func(env contract.EventEnvelope) {
			h.enqueueEvent(runCtx, epID, env)
		},
	}

	cs, err := client.Connect(startCtx, wrapped, nil)
	if err != nil {
		return err
	}
	refMu.Lock()
	sessionRef = cs
	refMu.Unlock()

	h.mu.Lock()
	h.handles[epID] = &endpointHandle{
		cfg:     cfg,
		client:  client,
		session: cs,
	}
	h.mu.Unlock()

	if err := h.refreshTools(startCtx, epID, cs); err != nil {
		return fmt.Errorf("initial list tools: %w", err)
	}
	prefix := strings.TrimSuffix(QualifyToolName(epID, "x"), "x")
	toolNames := make([]string, 0)
	for _, spec := range h.registry.ToolSpecs() {
		if strings.HasPrefix(spec.Name, prefix) {
			toolNames = append(toolNames, spec.Name)
		}
	}
	h.opts.Logger.Info("mcp: endpoint connected", "endpoint", epID, "kind", cfg.Kind, "tools", toolNames)

	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		h.watchEvents(runCtx, epID, cs)
	}()
	return nil
}

// buildTransport 按 [EndpointConfig.Kind] 构造 embedded、stdio 或 HTTP 传输。
//
// HTTP 端点若配置了 [AuthInjector]，会在 RoundTripper 边界注入凭据。
func (h *Hub) buildTransport(ctx context.Context, cfg EndpointConfig) (mcp.Transport, error) {
	switch cfg.Kind {
	case EndpointEmbedded:
		if cfg.Embedded == nil {
			return nil, fmt.Errorf("%w: embedded server is nil", mcpcontract.ErrInvalidConfig)
		}
		c1, c2 := net.Pipe()
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			defer func() { _ = c1.Close() }()
			if err := cfg.Embedded.ServeStream(ctx, c1); err != nil && ctx.Err() == nil {
				h.opts.Logger.Warn("mcp: embedded server stopped with error", "endpoint", cfg.ID, "err", err)
			}
		}()
		return &mcp.IOTransport{Reader: c2, Writer: c2}, nil
	case EndpointStdio:
		if strings.TrimSpace(cfg.Command) == "" {
			return nil, fmt.Errorf("%w: stdio command is required", mcpcontract.ErrInvalidConfig)
		}
		cmd := exec.CommandContext(ctx, cfg.Command, cfg.Args...)
		if cfg.EnvFunc != nil {
			extra, err := cfg.EnvFunc()
			if err != nil {
				return nil, fmt.Errorf("resolve stdio env: %w", err)
			}
			if len(extra) > 0 {
				cmd.Env = mergeEnv(cmd.Environ(), extra)
			}
		}
		return &mcp.CommandTransport{Command: cmd}, nil
	case EndpointHTTP:
		if strings.TrimSpace(cfg.URL) == "" {
			return nil, fmt.Errorf("%w: http url is required", mcpcontract.ErrInvalidConfig)
		}
		hc := cloneHTTPClient(cfg.HTTPClient)
		if cfg.AuthInjector != nil {
			base := hc.Transport
			if base == nil {
				base = http.DefaultTransport
			}
			hc.Transport = cfg.AuthInjector.RoundTripper(base)
		}
		return &mcp.StreamableClientTransport{
			Endpoint:   cfg.URL,
			HTTPClient: hc,
		}, nil
	default:
		return nil, fmt.Errorf("%w: unknown endpoint kind %q", mcpcontract.ErrInvalidConfig, cfg.Kind)
	}
}

// mergeEnv 在基础环境变量上叠加 extra（每项形如 `KEY=VALUE`），同名键以 extra 为准。
func mergeEnv(base, extra []string) []string {
	overrideKeys := make(map[string]struct{}, len(extra))
	for _, entry := range extra {
		if k, _, ok := strings.Cut(entry, "="); ok {
			overrideKeys[k] = struct{}{}
		}
	}
	out := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		if k, _, ok := strings.Cut(entry, "="); ok {
			if _, replaced := overrideKeys[k]; replaced {
				continue
			}
		}
		out = append(out, entry)
	}
	return append(out, extra...)
}

// cloneHTTPClient 复制 HTTP 客户端，避免修改调用方传入的共享实例。
func cloneHTTPClient(src *http.Client) *http.Client {
	if src == nil {
		return &http.Client{}
	}
	cp := *src
	return &cp
}

// watchEvents 探测 SEP-3415 能力，并为支持 poll 的事件启动轮询。
//
// 端点不支持 events/list 时降级跳过，不影响工具调用。
func (h *Hub) watchEvents(ctx context.Context, endpointID string, cs *mcp.ClientSession) {
	listRes, err := CallEventsList(ctx, cs, contract.EventListParams{})
	if err != nil {
		h.opts.Logger.Debug("mcp: endpoint does not advertise SEP-3415 events/list", "endpoint", endpointID, "err", err)
		return
	}
	eventNames := make([]string, 0, len(listRes.Events))
	for _, def := range listRes.Events {
		eventNames = append(eventNames, def.Name)
		if !supportsPoll(def.DeliveryModes) {
			continue
		}
		evDef := def
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			h.pollEventLoop(ctx, endpointID, cs, evDef.Name)
		}()
	}
	if len(eventNames) > 0 {
		h.opts.Logger.Info("mcp: subscribed to events", "endpoint", endpointID, "events", eventNames)
	}
}

// supportsPoll 判断事件定义是否支持 poll 投递。
//
// 返回值：
//   - true：声明了 poll，或未声明任何投递模式。
//   - false：声明了投递模式但不包含 poll。
func supportsPoll(modes []contract.EventDeliveryMode) bool {
	if len(modes) == 0 {
		return true
	}
	for _, m := range modes {
		if m == contract.EventDeliveryPoll {
			return true
		}
	}
	return false
}

// pollEventLoop 按 cursor 长轮询单个事件流，失败后按间隔重试。
func (h *Hub) pollEventLoop(ctx context.Context, endpointID string, cs *mcp.ClientSession, eventName string) {
	cursor := ""
	if h.opts.Cursors != nil {
		if saved, err := h.opts.Cursors.GetEventCursor(ctx, endpointID, eventName); err == nil {
			cursor = saved
		}
	}

	for {
		if ctx.Err() != nil {
			return
		}
		res, err := CallEventsPoll(ctx, cs, contract.EventPollParams{
			EventName:   eventName,
			Cursor:      cursor,
			Limit:       20,
			WaitSeconds: h.opts.PollWaitSec,
		})
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			h.opts.Logger.Warn("mcp: events/poll failed", "endpoint", endpointID, "event", eventName, "err", err)
			if !sleepCtx(ctx, h.opts.PollInterval) {
				return
			}
			continue
		}
		cursor = h.consumePollResult(ctx, pollConsumeInput{
			EndpointID: endpointID,
			EventName:  eventName,
			Cursor:     cursor,
			Result:     res,
		})
		if len(res.Events) == 0 && !res.HasMore && !sleepCtx(ctx, h.opts.PollInterval) {
			return
		}
	}
}

// pollConsumeInput 汇总消费一轮 events/poll 结果所需的上下文。
type pollConsumeInput struct {
	// EndpointID 是产生该事件流的 MCP 端点。
	EndpointID string
	// EventName 是当前轮询的事件名；信封未带名称时回填该值。
	EventName string
	// Cursor 是本轮 poll 开始时的本地 cursor。
	Cursor string
	// Result 是本轮 events/poll 的响应。
	Result contract.EventPollResult
}

// consumePollResult 把一轮 poll 结果写入事件通道并推进本地 cursor。
//
// 返回值：
//   - 优先采用 [pollConsumeInput.Result] 的 NextCursor。
//   - 否则沿用事件信封中的最新 cursor。
func (h *Hub) consumePollResult(ctx context.Context, in pollConsumeInput) (nextCursor string) {
	cursor := in.Cursor
	for _, env := range in.Result.Events {
		if env.EventName == "" {
			env.EventName = in.EventName
		}
		if env.Cursor != "" {
			cursor = env.Cursor
		}
		h.enqueueEvent(ctx, in.EndpointID, env)
	}
	if in.Result.NextCursor != "" {
		return in.Result.NextCursor
	}
	return cursor
}

// sleepCtx 等待一段时间。
//
// 返回值：
//   - true：等待结束，可以继续轮询。
//   - false：ctx 已取消。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
