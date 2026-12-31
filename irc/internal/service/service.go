package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"
)

// SentMessage 是一次成功发出的 IRC 私聊。
type SentMessage struct {
	// Nick 是接收方昵称。
	Nick string
	// Lines 是实际发出的 PRIVMSG 条数。
	Lines int
}

// Recorded 是一条已接受的入站私聊。
type Recorded struct {
	EventID   string
	EventName string
	Cursor    string
	Timestamp time.Time
	Data      json.RawMessage
}

// EventPage 是一次事件缓冲读取结果。
type EventPage struct {
	// Events 是本页消息。
	Events []Recorded
	// Next 是下次读取应使用的游标。
	Next string
	// HasMore 表示缓冲里还有未返回的消息。
	HasMore bool
	// Wait 在有新消息写入时关闭，供 poll 等待。
	Wait <-chan struct{}
}

// Service 连接 IRC、缓冲私聊并发送回复。
type Service struct {
	cfg    Config
	logger *slog.Logger

	mu         sync.Mutex
	conn       *ircevent.Connection
	lastCursor uint64
	events     []Recorded
	notify     chan struct{}
}

// New 构造 IRC 服务。它不会立刻连接服务器。
func New(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		cfg:    cfg,
		logger: logger,
		notify: make(chan struct{}),
	}, nil
}

// Run 连接 IRC 并维持到 ctx 取消。断线由 irc-go 按 [Config.ReconnectFreq] 自动重连。
func (s *Service) Run(ctx context.Context) {
	conn := s.newConn()
	s.mu.Lock()
	s.conn = conn
	s.mu.Unlock()

	for {
		if err := conn.Connect(); err != nil {
			s.logger.Warn("irc: connect failed", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.cfg.ReconnectFreq):
				continue
			}
		}
		break
	}

	go func() {
		<-ctx.Done()
		conn.Quit()
	}()
	conn.Loop()
}

// newConn 按当前配置构造 irc-go 连接，并注册私聊回调。
func (s *Service) newConn() *ircevent.Connection {
	conn := &ircevent.Connection{
		Server:        s.cfg.Addr,
		Nick:          s.cfg.Nick,
		User:          s.cfg.Nick,
		RealName:      s.cfg.Nick,
		UseTLS:        s.cfg.UseTLS,
		RequestCaps:   []string{"server-time", "message-tags", "batch"},
		ReconnectFreq: s.cfg.ReconnectFreq,
	}
	if s.cfg.Password != "" {
		conn.Password = s.cfg.Password
		conn.UseSASL = true
		conn.SASLLogin = s.cfg.Nick
		conn.SASLPassword = s.cfg.Password
		conn.SASLOptional = true
	}
	conn.AddCallback("PRIVMSG", s.handlePrivmsg)
	return conn
}

// Send 向 nick 发送文本；多行或超长文本会拆成多条 PRIVMSG。
func (s *Service) Send(ctx context.Context, nick, text string) (SentMessage, error) {
	nick = strings.TrimSpace(nick)
	if nick == "" || strings.TrimSpace(text) == "" {
		return SentMessage{}, errors.New("nick and text are required")
	}
	conn, err := s.waitConn(ctx)
	if err != nil {
		return SentMessage{}, err
	}
	lines := splitMessage(text)
	for _, line := range lines {
		if err := conn.Privmsg(nick, line); err != nil {
			return SentMessage{}, fmt.Errorf("irc privmsg: %w", err)
		}
	}
	return SentMessage{Nick: nick, Lines: len(lines)}, nil
}

// waitConn 等到 IRC 连接处于 Connected 状态，避免在重连窗口里发送。
func (s *Service) waitConn(ctx context.Context) (*ircevent.Connection, error) {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		s.mu.Lock()
		conn := s.conn
		s.mu.Unlock()
		if conn != nil && conn.Connected() {
			return conn, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("irc: not connected: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

// handlePrivmsg 只接受发给本 nick 的私聊，忽略频道消息和自己发出的回显。
func (s *Service) handlePrivmsg(msg ircmsg.Message) {
	if len(msg.Params) < 2 {
		return
	}
	from := msg.Nick()
	target := msg.Params[0]
	text := msg.Params[1]
	if from == "" || text == "" {
		return
	}
	if strings.HasPrefix(target, "#") || strings.HasPrefix(target, "&") {
		return
	}
	self := s.cfg.Nick
	s.mu.Lock()
	if s.conn != nil {
		if nick := s.conn.CurrentNick(); nick != "" {
			self = nick
		}
	}
	s.mu.Unlock()
	if strings.EqualFold(from, self) || !strings.EqualFold(target, self) {
		return
	}

	ts := time.Now().UTC()
	if present, raw := msg.GetTag("time"); present && raw != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			ts = parsed.UTC()
		} else if parsed, err := time.Parse("2006-01-02T15:04:05.000Z", raw); err == nil {
			ts = parsed.UTC()
		}
	}
	_, msgid := msg.GetTag("msgid")
	payload := map[string]any{
		"from_nick": from,
		"target":    target,
		"text":      text,
		"time":      ts.Format(time.RFC3339Nano),
	}
	if msgid != "" {
		payload["msgid"] = msgid
	}
	raw, _ := json.Marshal(payload)

	s.mu.Lock()
	curNum := uint64(ts.UnixNano())
	if curNum <= s.lastCursor {
		curNum = s.lastCursor + 1
	}
	s.lastCursor = curNum
	cur := strconv.FormatUint(curNum, 10)
	s.events = append(s.events, Recorded{
		EventID:   eventID(from, msgid, ts, text),
		EventName: EventMessage,
		Cursor:    cur,
		Timestamp: ts,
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

// Events 返回游标大于 cursor 的缓冲消息，最多 limit 条。
func (s *Service) Events(cursor string, limit int) EventPage {
	s.mu.Lock()
	defer s.mu.Unlock()

	var after uint64
	if cursor != "" {
		if parsed, err := strconv.ParseUint(cursor, 10, 64); err == nil {
			after = parsed
		}
	}
	page := EventPage{Next: cursor, Wait: s.notify}
	for _, ev := range s.events {
		evNum, err := strconv.ParseUint(ev.Cursor, 10, 64)
		if err != nil {
			continue
		}
		if evNum <= after {
			continue
		}
		if len(page.Events) >= limit {
			page.HasMore = true
			break
		}
		page.Events = append(page.Events, ev)
		page.Next = ev.Cursor
	}
	return page
}

// eventID 用 msgid 或发送人、时间与正文构造幂等事件编号。
func eventID(from, msgid string, ts time.Time, text string) string {
	if msgid != "" {
		return "irc-" + msgid
	}
	sum := sha256.Sum256([]byte(from + "\x00" + ts.Format(time.RFC3339Nano) + "\x00" + text))
	return "irc-" + hex.EncodeToString(sum[:8])
}
