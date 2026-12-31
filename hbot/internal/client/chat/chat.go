package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"sync/atomic"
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
	if opt.Follow {
		sess.haltOnDown.Store(true)
	}
	seen := map[string]bool{}
	if sess.hasCap("draft/chathistory") {
		seen, err = sess.history(ctx, opt, seen)
		if err != nil && (!opt.Follow || !sess.disconnected() || ctx.Err() != nil) {
			return err
		}
	} else if err := opt.noteNoHistory(); err != nil {
		return err
	}
	if !opt.Follow {
		return nil
	}
	return sess.follow(ctx, opt, seen)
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
	conn       *ircevent.Connection
	mu         sync.Mutex
	hist       []Message
	live       []Message
	liveWait   chan struct{}
	batchDone  chan error
	down       chan struct{} // 连接断开时关闭，供 follow 感知
	downOnce   sync.Once
	loopDone   chan struct{} // irc-go Loop 退出后关闭
	cursor     string        // 最近一条已输出消息的 msgid/time 游标；默认空
	haltOnDown atomic.Bool   // follow 为 true 时断开后停止库内自动重连，改由本包退避重连
}

func dial(ctx context.Context, opt Options) (*session, error) {
	sess := &session{
		liveWait:  make(chan struct{}, 1),
		batchDone: make(chan error, 1),
		down:      make(chan struct{}),
		loopDone:  make(chan struct{}),
	}
	conn := &ircevent.Connection{
		Server: opt.Addr, Nick: opt.User, User: opt.User, RealName: opt.User,
		UseTLS: opt.TLS, RequestCaps: []string{"server-time", "message-tags", "batch", "draft/chathistory"},
		ReconnectFreq: 2 * time.Second,
		Log:           connLog(opt),
	}
	if opt.Password != "" {
		conn.Password, conn.UseSASL, conn.SASLLogin, conn.SASLPassword, conn.SASLOptional = opt.Password, true, opt.User, opt.Password, true
	}
	conn.AddCallback("PRIVMSG", func(msg ircmsg.Message) { sess.pushLive(decode(msg)) })
	conn.AddCallback("FAIL", func(msg ircmsg.Message) {
		if len(msg.Params) > 0 && strings.EqualFold(msg.Params[0], "CHATHISTORY") {
			sess.finishBatch(chatHistoryFail(msg))
		}
	})
	conn.AddDisconnectCallback(func(ircmsg.Message) {
		sess.markDown()
		if sess.haltOnDown.Load() {
			conn.Quit()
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
	go func() {
		defer close(sess.loopDone)
		conn.Loop()
	}()
	go func() { <-ctx.Done(); conn.Quit() }()
	return sess, nil
}

// connLog 把 irc-go 日志导向 stderr；未提供 Err 时丢弃，避免污染 --json 标准输出。
func connLog(opt Options) *log.Logger {
	w := opt.Err
	if w == nil {
		w = io.Discard
	}
	return log.New(w, "", 0)
}

// markDown 通知 follow：当前连接已经断开。
func (s *session) markDown() {
	s.downOnce.Do(func() { close(s.down) })
	notify(s.liveWait)
}

// noteCursor 记录可用于 CHATHISTORY AFTER 的游标。
func (s *session) noteCursor(msg Message) {
	if cursor := pageCursor(msg); cursor != "" {
		s.mu.Lock()
		s.cursor = cursor
		s.mu.Unlock()
	}
}

// lastCursor 返回最近记下的历史游标；尚未输出消息时为空。
func (s *session) lastCursor() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursor
}

// setCursor 在新会话上恢复断线前的补读游标。
func (s *session) setCursor(cursor string) {
	if cursor == "" {
		return
	}
	s.mu.Lock()
	s.cursor = cursor
	s.mu.Unlock()
}

// disconnected 报告当前会话是否已经收到断开信号。
func (s *session) disconnected() bool {
	select {
	case <-s.down:
		return true
	default:
		return false
	}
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

// stableKey 只在消息带有 msgid 时用于去重。
// server-time 精度不够区分同一时刻的空行或重复正文。
func stableKey(msg Message) string {
	return msg.MsgID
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
