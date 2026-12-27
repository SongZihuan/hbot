package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// EndpointKind identifies how an MCP endpoint is connected.
type EndpointKind string

const (
	EndpointHTTP     EndpointKind = "http"
	EndpointStdio    EndpointKind = "stdio"
	EndpointEmbedded EndpointKind = "embedded"
)

// EndpointConfig describes one external or embedded MCP endpoint.
type EndpointConfig struct {
	ID           string
	Kind         EndpointKind
	URL          string
	Command      string
	Args         []string
	HTTPClient   *http.Client
	AuthInjector contract.HTTPAuthInjector
	Embedded     contract.EmbeddedMCPServer
}

// HubOptions configures a Hub.
type HubOptions struct {
	Registry     *core.CapabilityRegistry
	Memory       contract.MemoryStore
	PollInterval time.Duration
	PollWaitSec  int
	Logger       *slog.Logger
}

type endpointHandle struct {
	cfg     EndpointConfig
	client  *mcp.Client
	session *mcp.ClientSession
}

// Hub manages all MCP endpoint sessions, tool discovery, live ToolListChanged
// updates, and SEP-3415 event polling/interception.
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

// NewHub constructs a Hub without opening connections yet.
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

// Start connects to all configured endpoints, refreshes tools, and begins event watchers.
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

func (h *Hub) connectEndpoint(ctx context.Context, cfg EndpointConfig) error {
	if strings.TrimSpace(cfg.ID) == "" {
		return fmt.Errorf("%w: endpoint ID is required", contract.ErrInvalidConfig)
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
			return nil, fmt.Errorf("%w: embedded server is nil", contract.ErrInvalidConfig)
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
			return nil, fmt.Errorf("%w: stdio command is required", contract.ErrInvalidConfig)
		}
		cmd := exec.CommandContext(ctx, cfg.Command, cfg.Args...)
		return &mcp.CommandTransport{Command: cmd}, nil
	case EndpointHTTP:
		if strings.TrimSpace(cfg.URL) == "" {
			return nil, fmt.Errorf("%w: http url is required", contract.ErrInvalidConfig)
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
		return nil, fmt.Errorf("%w: unknown endpoint kind %q", contract.ErrInvalidConfig, cfg.Kind)
	}
}

func cloneHTTPClient(src *http.Client) *http.Client {
	if src == nil {
		return &http.Client{}
	}
	cp := *src
	return &cp
}

func (h *Hub) refreshTools(ctx context.Context, endpointID string, cs *mcp.ClientSession) error {
	var specs []contract.ToolSpec
	cursor := ""
	for {
		res, err := cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return err
		}
		for _, t := range res.Tools {
			var schema json.RawMessage
			if t.InputSchema != nil {
				if raw, err := json.Marshal(t.InputSchema); err == nil {
					schema = raw
				}
			}
			specs = append(specs, contract.ToolSpec{
				Name:        t.Name,
				Description: t.Description,
				InputSchema: schema,
			})
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	h.registry.ReplaceEndpointTools(endpointID, specs)
	return nil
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
			cursor = res.NextCursor
		}
		if len(res.Events) == 0 && !res.HasMore {
			if !sleepCtx(ctx, h.opts.PollInterval) {
				return
			}
		}
	}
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

func (h *Hub) enqueueEvent(ctx context.Context, endpointID string, env contract.EventEnvelope) {
	sessionID := endpointID
	text := string(env.Data)
	var payload struct {
		SessionID string `json:"session_id"`
		ChatID    any    `json:"chat_id"`
		Text      string `json:"text"`
	}
	if len(env.Data) > 0 && json.Unmarshal(env.Data, &payload) == nil {
		if payload.SessionID != "" {
			sessionID = endpointID + ":" + payload.SessionID
		} else if payload.ChatID != nil {
			sessionID = fmt.Sprintf("%s:%v", endpointID, payload.ChatID)
		}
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
		SessionID:  sessionID,
		Text:       text,
		RawData:    env.Data,
		Timestamp:  ts,
	}
	select {
	case h.events <- ev:
	case <-ctx.Done():
	}
}

// ListTools returns all discovered qualified tool specs across endpoints.
func (h *Hub) ListTools() []contract.ToolSpec {
	return h.registry.ToolSpecs()
}

// CallTool invokes a qualified tool name on its owning MCP endpoint.
func (h *Hub) CallTool(ctx context.Context, qualifiedName string, args []byte) (contract.ToolResult, error) {
	binding, err := h.registry.Resolve(qualifiedName)
	if err != nil {
		return contract.ToolResult{}, err
	}
	h.mu.RLock()
	handle, ok := h.handles[binding.EndpointID]
	h.mu.RUnlock()
	if !ok {
		return contract.ToolResult{}, fmt.Errorf("%w: endpoint %s not connected", contract.ErrNotFound, binding.EndpointID)
	}

	var parsedArgs any = map[string]any{}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &parsedArgs); err != nil {
			return contract.ToolResult{
				Name:    qualifiedName,
				Content: fmt.Sprintf("invalid tool arguments JSON: %v", err),
				IsError: true,
			}, nil
		}
	}

	res, err := handle.session.CallTool(ctx, &mcp.CallToolParams{
		Name:      binding.OriginalName,
		Arguments: parsedArgs,
	})
	if err != nil {
		return contract.ToolResult{}, err
	}
	return contract.ToolResult{
		Name:    qualifiedName,
		Content: extractToolText(res),
		IsError: res.IsError,
	}, nil
}

func extractToolText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
			continue
		}
		if raw, err := json.Marshal(c); err == nil {
			parts = append(parts, string(raw))
		}
	}
	if len(parts) == 0 && res.StructuredContent != nil {
		if raw, err := json.Marshal(res.StructuredContent); err == nil {
			return string(raw)
		}
	}
	return strings.Join(parts, "\n")
}

// Events returns the channel of incoming SEP-3415 events across all endpoints.
func (h *Hub) Events() <-chan core.IncomingEvent {
	return h.events
}

// Close disconnects all endpoints and waits for background goroutines to exit.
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
