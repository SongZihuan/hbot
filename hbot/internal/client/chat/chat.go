package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"
)

// Options 汇总一次 chat 命令的连接与输出参数。密码不得写入日志或标准输出。
type Options struct {
	Addr, Password, User, To, Since string
	TLS, JSON, Follow               bool
	Wait                            time.Duration
	Out, Err                        io.Writer
}

// Message 是一条可打印的 IRC 私聊。
type Message struct {
	Time   string `json:"time,omitempty"`
	From   string `json:"from"`
	Target string `json:"target"`
	Text   string `json:"text"`
	MsgID  string `json:"msgid,omitempty"`
}

// Send 以 Options.User 连接 IRC，向 Options.To 发送文本，并按 Wait 等待回复。
func Send(ctx context.Context, opt Options, text string) error {
	if err := opt.validate(); err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("chat: text is required")
	}
	sess, err := dial(ctx, opt)
	if err != nil {
		return err
	}
	defer sess.close()
	for _, line := range splitOutgoing(text) {
		if err := sess.conn.Privmsg(opt.To, line); err != nil {
			return fmt.Errorf("chat: send: %w", err)
		}
	}
	if opt.Wait <= 0 {
		return nil
	}
	return sess.waitReply(ctx, opt)
}

// Tail 读取与 bot 的私聊历史；Follow 为 true 时继续输出后续消息。
func Tail(ctx context.Context, opt Options) error {
	if err := opt.validate(); err != nil {
		return err
	}
	sess, err := dial(ctx, opt)
	if err != nil {
		return err
	}
	defer sess.close()
	seen := map[string]bool{}
	if sess.hasCap("draft/chathistory") {
		seen, err = sess.history(opt)
		if err != nil {
			return err
		}
	} else if err := opt.noteNoHistory(); err != nil {
		return err
	}
	if !opt.Follow {
		return nil
	}
	for {
		msg, ok := sess.nextLive(ctx)
		if !ok {
			return nil
		}
		if !related(msg, opt) {
			continue
		}
		if key := stableKey(msg); key != "" {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		if err := writeMessage(opt, msg); err != nil {
			return err
		}
	}
}

func (opt Options) validate() error {
	switch {
	case strings.TrimSpace(opt.Addr) == "":
		return fmt.Errorf("chat: addr is required")
	case strings.TrimSpace(opt.User) == "":
		return fmt.Errorf("chat: --user is required")
	case strings.TrimSpace(opt.To) == "":
		return fmt.Errorf("chat: bot nick is required")
	case opt.Out == nil:
		return fmt.Errorf("chat: output is required")
	}
	return nil
}

func (opt Options) noteNoHistory() error {
	if opt.Err == nil {
		return nil
	}
	_, err := fmt.Fprintln(opt.Err, "chat: server does not support reading history")
	return err
}

type session struct {
	conn      *ircevent.Connection
	mu        sync.Mutex
	hist      []Message
	live      []Message
	liveWait  chan struct{}
	batchDone chan error
}

func dial(ctx context.Context, opt Options) (*session, error) {
	sess := &session{
		liveWait:  make(chan struct{}, 1),
		batchDone: make(chan error, 1),
	}
	conn := &ircevent.Connection{
		Server: opt.Addr, Nick: opt.User, User: opt.User, RealName: opt.User,
		UseTLS: opt.TLS, RequestCaps: []string{"server-time", "message-tags", "batch", "draft/chathistory"},
		ReconnectFreq: 2 * time.Second,
	}
	if opt.Password != "" {
		conn.Password, conn.UseSASL, conn.SASLLogin, conn.SASLPassword, conn.SASLOptional = opt.Password, true, opt.User, opt.Password, true
	}
	conn.AddCallback("PRIVMSG", func(msg ircmsg.Message) { sess.pushLive(decode(msg)) })
	conn.AddCallback("FAIL", func(msg ircmsg.Message) {
		if len(msg.Params) > 0 && strings.EqualFold(msg.Params[0], "CHATHISTORY") {
			sess.finishBatch(fmt.Errorf("chat: chathistory failed"))
		}
	})
	conn.AddBatchCallback(func(batch *ircevent.Batch) bool {
		if batch == nil {
			return false
		}
		for _, item := range batch.Items {
			if item != nil && strings.EqualFold(item.Command, "PRIVMSG") {
				sess.pushHist(decode(item.Message))
			}
		}
		if isHistoryBatch(batch) {
			sess.finishBatch(nil)
		}
		return true
	})
	if err := conn.Connect(); err != nil {
		return nil, fmt.Errorf("chat: connect: %w", err)
	}
	sess.conn = conn
	go conn.Loop()
	go func() { <-ctx.Done(); conn.Quit() }()
	return sess, nil
}

func (s *session) hasCap(name string) bool {
	_, ok := s.conn.AcknowledgedCaps()[name]
	return ok
}

func (s *session) close() {
	if s.conn != nil {
		s.conn.Quit()
	}
}

func (s *session) pushLive(msg Message) {
	if msg.From == "" {
		return
	}
	s.mu.Lock()
	s.live = append(s.live, msg)
	notify(s.liveWait)
	s.mu.Unlock()
}

func (s *session) pushHist(msg Message) {
	if msg.From == "" {
		return
	}
	s.mu.Lock()
	s.hist = append(s.hist, msg)
	s.mu.Unlock()
}

func (s *session) finishBatch(err error) {
	select {
	case s.batchDone <- err:
	default:
	}
}

const replyQuiet = 2 * time.Second

func (s *session) waitReply(ctx context.Context, opt Options) error {
	deadline := time.NewTimer(opt.Wait)
	defer deadline.Stop()
	idle := time.NewTimer(time.Hour)
	idle.Stop()
	defer idle.Stop()
	got := false
	notify(s.liveWait)
	for {
		printed, err := s.printBotReplies(opt)
		if err != nil {
			return err
		}
		if printed {
			got = true
			resetTimer(idle, replyQuiet)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return s.finishWait(opt, got)
		case <-idle.C:
			return s.finishWait(opt, got)
		case <-s.liveWait:
		}
	}
}

func (s *session) finishWait(opt Options, got bool) error {
	printed, err := s.printBotReplies(opt)
	if err != nil {
		return err
	}
	if got || printed {
		return nil
	}
	return fmt.Errorf("chat: timed out waiting for reply")
}

func (s *session) printBotReplies(opt Options) (bool, error) {
	printed := false
	for _, msg := range s.takeLive() {
		if !strings.EqualFold(msg.From, opt.To) {
			continue
		}
		if err := writeMessage(opt, msg); err != nil {
			return printed, err
		}
		printed = true
	}
	return printed, nil
}

func resetTimer(timer *time.Timer, d time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(d)
}

func (s *session) nextLive(ctx context.Context) (Message, bool) {
	for {
		if msgs := s.takeLive(); len(msgs) > 0 {
			s.mu.Lock()
			if len(msgs) > 1 {
				s.live = append(msgs[1:], s.live...)
			}
			s.mu.Unlock()
			return msgs[0], true
		}
		select {
		case <-ctx.Done():
			return Message{}, false
		case <-s.liveWait:
		}
	}
}

func (s *session) takeLive() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.live
	s.live = nil
	return out
}

func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func related(msg Message, opt Options) bool {
	return strings.EqualFold(msg.From, opt.To) || strings.EqualFold(msg.Target, opt.To)
}

func msgKey(msg Message) string {
	if msg.MsgID != "" {
		return msg.MsgID
	}
	return msg.Time + "\x00" + msg.From + "\x00" + msg.Text
}

// stableKey 只在消息带有 msgid 或 server-time 时用于 follow 去重。
// 标准 IRC 没有这两项时，相同正文的后续回复必须照常输出。
func stableKey(msg Message) string {
	if msg.MsgID == "" && msg.Time == "" {
		return ""
	}
	return msgKey(msg)
}

func decode(msg ircmsg.Message) Message {
	if len(msg.Params) < 2 {
		return Message{}
	}
	out := Message{From: msg.Nick(), Target: msg.Params[0], Text: msg.Params[1]}
	if present, v := msg.GetTag("time"); present {
		out.Time = v
	}
	if present, v := msg.GetTag("msgid"); present {
		out.MsgID = v
	}
	return out
}

func writeMessage(opt Options, msg Message) error {
	if opt.JSON {
		raw, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(opt.Out, "%s\n", raw)
		return err
	}
	_, err := fmt.Fprintf(opt.Out, "%s <%s> %s\n", msg.Time, msg.From, msg.Text)
	return err
}
