// Package service polls Telegram and keeps an in-memory event buffer.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

// ErrInvalidConfig indicates a telegram Config failed validation.
var ErrInvalidConfig = errors.New("telegram: invalid config")

// EventMessageReceived is the name of an incoming text message.
const EventMessageReceived = "telegram.message.received"

// Config holds pure Go configuration for the Telegram service.
type Config struct {
	BotToken        string
	AllowedChatIDs  []int64
	APIBaseURL      string
	HTTPClient      *http.Client
	EventBufferSize int
	PollTimeout     time.Duration
	Logger          *slog.Logger
}

// Validate checks required fields and applies safe defaults.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.BotToken) == "" {
		return fmt.Errorf("%w: telegram bot token is required", ErrInvalidConfig)
	}
	if c.EventBufferSize <= 0 {
		c.EventBufferSize = 512
	}
	if c.PollTimeout <= 0 {
		c.PollTimeout = 30 * time.Second
	}
	return nil
}

// SentMessage is a successfully delivered Telegram message.
type SentMessage struct {
	MessageID int
	ChatID    int64
}

// Recorded is one accepted incoming text message.
type Recorded struct {
	EventID   string
	EventName string
	Cursor    string
	Timestamp time.Time
	Data      json.RawMessage
}

// Service sends messages and buffers incoming text updates.
type Service struct {
	cfg     Config
	bot     *tgbot.Bot
	allowed map[int64]struct{}

	mu     sync.Mutex
	nextID uint64
	events []Recorded
	notify chan struct{}
}

// New constructs a Telegram service. It does not start polling.
func New(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	allowed := make(map[int64]struct{}, len(cfg.AllowedChatIDs))
	for _, id := range cfg.AllowedChatIDs {
		allowed[id] = struct{}{}
	}
	s := &Service{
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
	bot, err := tgbot.New(cfg.BotToken, opts...)
	if err != nil {
		return nil, fmt.Errorf("telegram: init bot client: %w", err)
	}
	s.bot = bot
	return s, nil
}

// Run polls Telegram until ctx is cancelled.
func (s *Service) Run(ctx context.Context) { s.bot.Start(ctx) }

// Send delivers a text message.
func (s *Service) Send(ctx context.Context, chatID int64, text string, replyTo int) (SentMessage, error) {
	if chatID == 0 || text == "" {
		return SentMessage{}, errors.New("chat_id and text are required")
	}
	params := &tgbot.SendMessageParams{ChatID: chatID, Text: text}
	if replyTo > 0 {
		params.ReplyParameters = &models.ReplyParameters{MessageID: replyTo}
	}
	msg, err := s.bot.SendMessage(ctx, params)
	if err != nil {
		return SentMessage{}, fmt.Errorf("telegram sendMessage error: %w", err)
	}
	return SentMessage{MessageID: msg.ID, ChatID: msg.Chat.ID}, nil
}

// HandleUpdate records a text update when its chat is allowed.
func (s *Service) HandleUpdate(update *models.Update) {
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
	s.events = append(s.events, Recorded{
		EventID:   fmt.Sprintf("tg-%d-%d", chatID, update.ID),
		EventName: EventMessageReceived,
		Cursor:    cur,
		Timestamp: time.Now().UTC(),
		Data:      raw,
	})
	if len(s.events) > s.cfg.EventBufferSize {
		excess := len(s.events) - s.cfg.EventBufferSize
		s.events = append([]Recorded(nil), s.events[excess:]...)
	}
	close(s.notify)
	s.notify = make(chan struct{})
	s.mu.Unlock()
}

// Events returns buffered messages with a cursor greater than cursor, up to limit.
func (s *Service) Events(cursor string, limit int) (out []Recorded, next string, hasMore bool, wait <-chan struct{}) {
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
