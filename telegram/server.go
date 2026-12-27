package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/contract"
	tgbot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// EventMessageReceived is the SEP-3415 event name emitted for incoming Telegram text messages.
	EventMessageReceived = "telegram.message.received"
)

type listParams struct {
	mcp.ParamsBase
	contract.EventListParams
}
type listResult struct {
	mcp.ResultBase
	contract.EventListResult
}
type pollParams struct {
	mcp.ParamsBase
	contract.EventPollParams
}
type pollResult struct {
	mcp.ResultBase
	contract.EventPollResult
}

type sendMessageArgs struct {
	ChatID           int64  `json:"chat_id" jsonschema:"Target Telegram chat_id from the incoming event payload"`
	Text             string `json:"text" jsonschema:"Text message content to send"`
	ReplyToMessageID int    `json:"reply_to_message_id,omitempty" jsonschema:"Optional message_id to reply to"`
}

// Server wraps a go-telegram/bot client as a standard MCP + SEP-3415 Events server.
// It implements contract.EmbeddedMCPServer for in-process mounting into hbot and
// also supports standalone stdio execution via ServeStdio.
type Server struct {
	cfg     Config
	bot     *tgbot.Bot
	mcpSrv  *mcp.Server
	allowed map[int64]struct{}

	mu     sync.Mutex
	nextID uint64
	events []contract.EventEnvelope
	notify chan struct{}
}

// New constructs a Telegram MCP Server using pure Go Config.
func New(cfg Config) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	allowed := make(map[int64]struct{}, len(cfg.AllowedChatIDs))
	for _, id := range cfg.AllowedChatIDs {
		allowed[id] = struct{}{}
	}
	s := &Server{
		cfg:     cfg,
		allowed: allowed,
		notify:  make(chan struct{}),
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	opts := []tgbot.Option{
		tgbot.WithDefaultHandler(func(_ context.Context, _ *tgbot.Bot, update *models.Update) {
			s.HandleUpdate(update)
		}),
		tgbot.WithErrorsHandler(func(err error) {
			logger.Warn("telegram: client error", "err", err)
		}),
	}
	if cfg.APIBaseURL != "" {
		opts = append(opts, tgbot.WithServerURL(cfg.APIBaseURL))
	}
	if cfg.HTTPClient != nil {
		opts = append(opts, tgbot.WithHTTPClient(cfg.PollTimeout, cfg.HTTPClient))
	}
	b, err := tgbot.New(cfg.BotToken, opts...)
	if err != nil {
		return nil, fmt.Errorf("telegram: init bot client: %w", err)
	}
	s.bot = b

	mcpSrv := mcp.NewServer(&mcp.Implementation{
		Name:    "hbot-telegram",
		Version: "0.1.0",
	}, nil)
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "send_message",
		Description: "Send a text message to a Telegram chat.",
	}, s.handleSendMessage)

	if err := mcp.AddReceivingCustomMethod(mcpSrv, contract.MethodEventsList, s.handleEventsList); err != nil {
		return nil, fmt.Errorf("telegram: register %s: %w", contract.MethodEventsList, err)
	}
	if err := mcp.AddReceivingCustomMethod(mcpSrv, contract.MethodEventsPoll, s.handleEventsPoll); err != nil {
		return nil, fmt.Errorf("telegram: register %s: %w", contract.MethodEventsPoll, err)
	}
	s.mcpSrv = mcpSrv
	return s, nil
}

// Name implements contract.EmbeddedMCPServer.
func (s *Server) Name() string { return "telegram" }

// ServeStream implements contract.EmbeddedMCPServer, starting Telegram polling
// alongside the MCP session over rw until ctx is cancelled.
func (s *Server) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	return s.serve(ctx, &mcp.IOTransport{Reader: rw, Writer: rw})
}

// ServeStdio runs the Telegram server as a standalone stdio MCP server.
func (s *Server) ServeStdio(ctx context.Context) error {
	return s.serve(ctx, &mcp.StdioTransport{})
}

func (s *Server) serve(ctx context.Context, transport mcp.Transport) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.bot.Start(runCtx)
	}()

	ss, err := s.mcpSrv.Connect(runCtx, transport, nil)
	if err != nil {
		cancel()
		wg.Wait()
		return err
	}
	defer func() {
		_ = ss.Close()
		cancel()
		wg.Wait()
	}()
	<-runCtx.Done()
	return nil
}

// HandleUpdate converts a Telegram update into a SEP-3415 event envelope if allowed.
func (s *Server) HandleUpdate(update *models.Update) {
	if update == nil || update.Message == nil || update.Message.Text == "" {
		return
	}
	chatID := update.Message.Chat.ID
	if len(s.allowed) > 0 {
		if _, ok := s.allowed[chatID]; !ok {
			return
		}
	}
	payload := map[string]any{
		"chat_id":    chatID,
		"message_id": update.Message.ID,
		"text":       update.Message.Text,
	}
	if update.Message.From != nil {
		payload["from_user_id"] = update.Message.From.ID
		payload["from_username"] = update.Message.From.Username
	}
	raw, _ := json.Marshal(payload)

	s.mu.Lock()
	var cur string
	if update.ID > 0 {
		cur = strconv.FormatInt(update.ID, 10)
	} else {
		s.nextID++
		cur = strconv.FormatUint(s.nextID, 10)
	}
	env := contract.EventEnvelope{
		EventID:   fmt.Sprintf("tg-%d-%d", chatID, update.ID),
		EventName: EventMessageReceived,
		Cursor:    cur,
		Timestamp: time.Now().UTC(),
		Data:      raw,
	}
	s.events = append(s.events, env)
	if len(s.events) > s.cfg.EventBufferSize {
		excess := len(s.events) - s.cfg.EventBufferSize
		s.events = append([]contract.EventEnvelope(nil), s.events[excess:]...)
	}
	close(s.notify)
	s.notify = make(chan struct{})
	s.mu.Unlock()
}

func (s *Server) handleSendMessage(ctx context.Context, _ *mcp.CallToolRequest, args sendMessageArgs) (*mcp.CallToolResult, any, error) {
	if args.ChatID == 0 || args.Text == "" {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "chat_id and text are required"}},
			IsError: true,
		}, nil, nil
	}
	params := &tgbot.SendMessageParams{
		ChatID: args.ChatID,
		Text:   args.Text,
	}
	if args.ReplyToMessageID > 0 {
		params.ReplyParameters = &models.ReplyParameters{MessageID: args.ReplyToMessageID}
	}
	msg, err := s.bot.SendMessage(ctx, params)
	if err != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("telegram sendMessage error: %v", err)}},
			IsError: true,
		}, nil, nil
	}
	out, _ := json.Marshal(map[string]any{
		"message_id": msg.ID,
		"chat_id":    msg.Chat.ID,
	})
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(out)}},
	}, nil, nil
}

func (s *Server) handleEventsList(_ context.Context, _ *mcp.ServerSession, _ *listParams) (*listResult, error) {
	return &listResult{
		EventListResult: contract.EventListResult{
			Events: []contract.EventDef{
				{
					Name:          EventMessageReceived,
					Description:   "Incoming text message from Telegram",
					InputSchema:   json.RawMessage(`{"type":"object"}`),
					PayloadSchema: json.RawMessage(`{"type":"object","properties":{"chat_id":{"type":"integer"},"message_id":{"type":"integer"},"text":{"type":"string"}}}`),
					DeliveryModes: []contract.EventDeliveryMode{contract.EventDeliveryPoll},
				},
			},
		},
	}, nil
}

func (s *Server) handleEventsPoll(ctx context.Context, _ *mcp.ServerSession, p *pollParams) (*pollResult, error) {
	waitDur := time.Duration(p.WaitSeconds) * time.Second
	if waitDur < 0 {
		waitDur = 0
	}
	if waitDur > 30*time.Second {
		waitDur = 30 * time.Second
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 20
	}

	deadline := time.Now().Add(waitDur)
	for {
		events, nextCursor, hasMore, waitCh := s.sliceEvents(p.Cursor, limit)
		if len(events) > 0 || waitDur == 0 || time.Now().After(deadline) {
			return &pollResult{
				EventPollResult: contract.EventPollResult{
					Events:     events,
					NextCursor: nextCursor,
					HasMore:    hasMore,
				},
			}, nil
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return &pollResult{
				EventPollResult: contract.EventPollResult{NextCursor: nextCursor},
			}, nil
		}
		timer := time.NewTimer(rem)
		select {
		case <-waitCh:
			timer.Stop()
		case <-timer.C:
			return &pollResult{
				EventPollResult: contract.EventPollResult{NextCursor: nextCursor},
			}, nil
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
}

func (s *Server) sliceEvents(cursor string, limit int) (out []contract.EventEnvelope, next string, hasMore bool, waitCh <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var after uint64
	if cursor != "" {
		if parsed, err := strconv.ParseUint(cursor, 10, 64); err == nil {
			after = parsed
		}
	}
	next = cursor
	for _, ev := range s.events {
		evNum, err := strconv.ParseUint(ev.Cursor, 10, 64)
		if err != nil {
			continue
		}
		if evNum <= after {
			continue
		}
		if len(out) >= limit {
			hasMore = true
			break
		}
		out = append(out, ev)
		next = ev.Cursor
	}
	return out, next, hasMore, s.notify
}
