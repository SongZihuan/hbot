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

const historyPageSize = 100

// Options 汇总一次 chat 命令的连接与输出参数。密码不得写入日志或标准输出。
type Options struct {
	Addr, Password, User, To, Since string
	TLS, JSON, Follow               bool
	Wait                            time.Duration
	Out                             io.Writer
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
	sess, err := connect(ctx, opt)
	if err != nil {
		return err
	}
	defer sess.close()
	if err := sess.conn.Privmsg(opt.To, text); err != nil {
		return fmt.Errorf("chat: send: %w", err)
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
	sess, err := connectHist(ctx, opt)
	if err != nil {
		return err
	}
	defer sess.close()
	seen, err := sess.history(opt)
	if err != nil {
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
		if !related(msg, opt) || seen[msgKey(msg)] {
			continue
		}
		seen[msgKey(msg)] = true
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

type session struct {
	conn      *ircevent.Connection
	mu        sync.Mutex
	inHist    bool
	hist      []Message
	live      []Message
	histWait  chan struct{}
	liveWait  chan struct{}
	batchDone chan error
}

func connect(ctx context.Context, opt Options) (*session, error) {
	return dial(ctx, opt, false)
}

func connectHist(ctx context.Context, opt Options) (*session, error) {
	return dial(ctx, opt, true)
}

func dial(ctx context.Context, opt Options, hist bool) (*session, error) {
	sess := &session{
		inHist:    hist,
		histWait:  make(chan struct{}, 1),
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
	conn.AddCallback("PRIVMSG", func(msg ircmsg.Message) { sess.push(decode(msg)) })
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
				sess.push(decode(item.Message))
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

func (s *session) close() {
	if s.conn != nil {
		s.conn.Quit()
	}
}

func (s *session) push(msg Message) {
	if msg.Text == "" {
		return
	}
	s.mu.Lock()
	if s.inHist {
		s.hist = append(s.hist, msg)
		notify(s.histWait)
	} else {
		s.live = append(s.live, msg)
		notify(s.liveWait)
	}
	s.mu.Unlock()
}

func (s *session) finishBatch(err error) {
	select {
	case s.batchDone <- err:
	default:
	}
}

func (s *session) history(opt Options) (map[string]bool, error) {
	seen := map[string]bool{}
	since := strings.TrimSpace(opt.Since)
	for {
		s.mu.Lock()
		s.hist = nil
		s.inHist = true
		s.mu.Unlock()
		select {
		case err := <-s.batchDone:
			_ = err
		default:
		}
		if err := s.requestHistory(opt.To, since); err != nil {
			return seen, err
		}
		if err := s.waitBatch(); err != nil {
			return seen, err
		}
		page := s.takeHist()
		for _, msg := range page {
			if !related(msg, opt) {
				continue
			}
			seen[msgKey(msg)] = true
			if err := writeMessage(opt, msg); err != nil {
				return seen, err
			}
		}
		if since == "" || len(page) < historyPageSize {
			break
		}
		last := page[len(page)-1]
		if last.MsgID != "" {
			since = "msgid=" + last.MsgID
		} else if last.Time != "" {
			since = "timestamp=" + last.Time
		} else {
			break
		}
	}
	s.mu.Lock()
	s.inHist = false
	s.mu.Unlock()
	return seen, nil
}

func (s *session) requestHistory(to, since string) error {
	limit := fmt.Sprintf("%d", historyPageSize)
	var err error
	if strings.TrimSpace(since) == "" {
		err = s.conn.Send("CHATHISTORY", "LATEST", to, "*", limit)
	} else {
		err = s.conn.Send("CHATHISTORY", "AFTER", to, historyRef(since), limit)
	}
	if err != nil {
		return fmt.Errorf("chat: chathistory: %w", err)
	}
	return nil
}

func (s *session) waitReply(ctx context.Context, opt Options) error {
	deadline := time.NewTimer(opt.Wait)
	defer deadline.Stop()
	idle := time.NewTimer(time.Hour)
	idle.Stop()
	got := false
	notify(s.liveWait)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			if got {
				return nil
			}
			return fmt.Errorf("chat: timed out waiting for reply")
		case <-idle.C:
			return nil
		case <-s.liveWait:
			for _, msg := range s.takeLive() {
				if !strings.EqualFold(msg.From, opt.To) {
					continue
				}
				if err := writeMessage(opt, msg); err != nil {
					return err
				}
				got = true
				if !idle.Stop() {
					select {
					case <-idle.C:
					default:
					}
				}
				idle.Reset(400 * time.Millisecond)
			}
		}
	}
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

func (s *session) waitBatch() error {
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-s.batchDone:
		return err
	case <-timer.C:
		return fmt.Errorf("chat: timed out waiting for chathistory")
	}
}

func (s *session) takeHist() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.hist
	s.hist = nil
	return out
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

func isHistoryBatch(batch *ircevent.Batch) bool {
	if strings.Contains(strings.ToLower(batch.Command), "batch") && len(batch.Params) > 1 {
		return strings.Contains(strings.ToLower(batch.Params[1]), "chathistory")
	}
	for _, p := range batch.Params {
		if strings.Contains(strings.ToLower(p), "chathistory") {
			return true
		}
	}
	return strings.Contains(strings.ToLower(batch.Command), "chathistory")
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

func historyRef(since string) string {
	since = strings.TrimSpace(since)
	if _, err := time.Parse(time.RFC3339, since); err == nil {
		return "timestamp=" + since
	}
	if strings.HasPrefix(since, "timestamp=") || strings.HasPrefix(since, "msgid=") {
		return since
	}
	return "msgid=" + since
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
