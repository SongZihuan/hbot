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
	timer := time.NewTimer(opt.Wait)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return fmt.Errorf("chat: timed out waiting for reply")
		case msg := <-sess.live:
			if strings.EqualFold(msg.From, opt.To) {
				return writeMessage(opt, msg)
			}
		}
	}
}

// Tail 读取与 bot 的私聊历史；Follow 为 true 时继续输出后续消息。
func Tail(ctx context.Context, opt Options) error {
	if err := opt.validate(); err != nil {
		return err
	}
	sess, err := connect(ctx, opt)
	if err != nil {
		return err
	}
	defer sess.close()
	if err := sess.history(opt); err != nil {
		return err
	}
	if !opt.Follow {
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case msg := <-sess.live:
			if err := writeMessage(opt, msg); err != nil {
				return err
			}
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
	conn   *ircevent.Connection
	live   chan Message
	histCh chan Message
	mu     sync.Mutex
	inHist bool
}

func connect(ctx context.Context, opt Options) (*session, error) {
	sess := &session{live: make(chan Message, 32), histCh: make(chan Message, 128)}
	conn := &ircevent.Connection{
		Server: opt.Addr, Nick: opt.User, User: opt.User, RealName: opt.User,
		UseTLS: opt.TLS, RequestCaps: []string{"server-time", "message-tags", "batch", "draft/chathistory"},
		ReconnectFreq: 2 * time.Second,
	}
	if opt.Password != "" {
		conn.Password, conn.UseSASL, conn.SASLLogin, conn.SASLPassword, conn.SASLOptional = opt.Password, true, opt.User, opt.Password, true
	}
	conn.AddCallback("PRIVMSG", func(msg ircmsg.Message) { sess.push(decode(msg)) })
	conn.AddBatchCallback(func(batch *ircevent.Batch) bool {
		if batch == nil {
			return false
		}
		for _, item := range batch.Items {
			if item != nil && strings.EqualFold(item.Command, "PRIVMSG") {
				sess.push(decode(item.Message))
			}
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
	inHist := s.inHist
	s.mu.Unlock()
	ch := s.live
	if inHist {
		ch = s.histCh
	}
	select {
	case ch <- msg:
	default:
	}
}

func (s *session) history(opt Options) error {
	s.mu.Lock()
	s.inHist = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.inHist = false; s.mu.Unlock() }()

	var err error
	if strings.TrimSpace(opt.Since) == "" {
		err = s.conn.Send("CHATHISTORY", "LATEST", opt.To, "*", "100")
	} else {
		err = s.conn.Send("CHATHISTORY", "AFTER", opt.To, historyRef(opt.Since), "100")
	}
	if err != nil {
		return fmt.Errorf("chat: chathistory: %w", err)
	}
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	idle := time.NewTimer(300 * time.Millisecond)
	defer idle.Stop()
	for {
		select {
		case msg := <-s.histCh:
			if err := writeMessage(opt, msg); err != nil {
				return err
			}
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(300 * time.Millisecond)
		case <-idle.C:
			return nil
		case <-deadline.C:
			return nil
		}
	}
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
