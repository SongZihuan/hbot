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

	"github.com/SongZihuan/hbot/botcore/internal/core"
	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (h *Hub) connectEndpoint(ctx context.Context, cfg EndpointConfig) error {
	if strings.TrimSpace(cfg.ID) == "" {
		return fmt.Errorf("%w: endpoint ID is required", core.ErrInvalidConfig)
	}
	epID := cfg.ID

	var sessionRef *mcp.ClientSession
	var refMu sync.RWMutex

	clientOpts := &mcp.ClientOptions{
		Logger: h.opts.Logger,
		ToolListChangedHandler: func(cbCtx context.Context, _ *mcp.ToolListChangedRequest) {
			refMu.RLock()
			cs := sessionRef
			refMu.RUnlock()
			if cs == nil {
				return
			}
			if err := h.refreshTools(cbCtx, epID, cs); err != nil {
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

	baseTransport, err := h.buildTransport(ctx, cfg)
	if err != nil {
		return err
	}

	wrapped := &eventInterceptTransport{
		inner: baseTransport,
		onEvent: func(env contract.EventEnvelope) {
			h.enqueueEvent(ctx, epID, env)
		},
	}

	cs, err := client.Connect(ctx, wrapped, nil)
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

	if err := h.refreshTools(ctx, epID, cs); err != nil {
		return fmt.Errorf("initial list tools: %w", err)
	}
	prefix := strings.TrimSuffix(core.QualifyToolName(epID, "x"), "x")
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
		h.watchEvents(ctx, epID, cs)
	}()
	return nil
}

func (h *Hub) buildTransport(ctx context.Context, cfg EndpointConfig) (mcp.Transport, error) {
	switch cfg.Kind {
	case EndpointEmbedded:
		if cfg.Embedded == nil {
			return nil, fmt.Errorf("%w: embedded server is nil", core.ErrInvalidConfig)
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
			return nil, fmt.Errorf("%w: stdio command is required", core.ErrInvalidConfig)
		}
		cmd := exec.CommandContext(ctx, cfg.Command, cfg.Args...)
		return &mcp.CommandTransport{Command: cmd}, nil
	case EndpointHTTP:
		if strings.TrimSpace(cfg.URL) == "" {
			return nil, fmt.Errorf("%w: http url is required", core.ErrInvalidConfig)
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
		return nil, fmt.Errorf("%w: unknown endpoint kind %q", core.ErrInvalidConfig, cfg.Kind)
	}
}

func cloneHTTPClient(src *http.Client) *http.Client {
	if src == nil {
		return &http.Client{}
	}
	cp := *src
	return &cp
}

func (h *Hub) watchEvents(ctx context.Context, endpointID string, cs *mcp.ClientSession) {
	listRes, err := CallEventsList(ctx, cs, contract.EventListParams{})
	if err != nil {
		// Gracefully degrade for standard MCP servers without SEP-3415 support.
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

func (h *Hub) pollEventLoop(ctx context.Context, endpointID string, cs *mcp.ClientSession, eventName string) {
	cursor := ""
	if h.opts.Memory != nil {
		if saved, err := h.opts.Memory.GetEventCursor(ctx, endpointID, eventName); err == nil {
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
		cursor = h.consumePollResult(ctx, endpointID, eventName, cursor, res)
		if len(res.Events) == 0 && !res.HasMore && !sleepCtx(ctx, h.opts.PollInterval) {
			return
		}
	}
}

func (h *Hub) consumePollResult(ctx context.Context, endpointID, eventName, cursor string, res contract.EventPollResult) string {
	for _, env := range res.Events {
		if env.EventName == "" {
			env.EventName = eventName
		}
		if env.Cursor != "" {
			cursor = env.Cursor
		}
		h.enqueueEvent(ctx, endpointID, env)
	}
	if res.NextCursor != "" {
		return res.NextCursor
	}
	return cursor
}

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
