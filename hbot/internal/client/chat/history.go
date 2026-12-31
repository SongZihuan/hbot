package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"
)

const (
	historyPageSize = 100
	historyMaxPages = 1000
	// chatHistoryTimeLayout 是 IRCv3 CHATHISTORY 时间选择器要求的 UTC 毫秒格式。
	chatHistoryTimeLayout = "2006-01-02T15:04:05.000Z"
)

// history 拉取与 bot 的私聊历史。实时 PRIVMSG 只进 live 队列，避免分页时被清掉。
//
// seen 是调用方已输出的消息键，重连补读时传入以免重复打印。
//
// 返回值是已经打印过的消息键，供 --follow 去重。
func (s *session) history(ctx context.Context, opt Options, seen map[string]bool) (map[string]bool, error) {
	if seen == nil {
		seen = map[string]bool{}
	}
	since := strings.TrimSpace(opt.Since)
	prev := ""
	for pageNo := 0; pageNo < historyMaxPages; pageNo++ {
		s.mu.Lock()
		s.hist = nil
		s.mu.Unlock()
		select {
		case err := <-s.batchDone:
			_ = err
		default:
		}
		if err := s.requestHistory(opt.To, since); err != nil {
			return seen, err
		}
		if err := s.waitBatch(ctx); err != nil {
			return seen, err
		}
		page := s.takeHist()
		for _, msg := range page {
			if !related(msg, opt) {
				continue
			}
			if key := stableKey(msg); key != "" {
				if seen[key] {
					continue
				}
				seen[key] = true
			}
			s.noteCursor(msg)
			if err := writeMessage(opt, msg); err != nil {
				return seen, err
			}
		}
		if since == "" || len(page) == 0 {
			return seen, nil
		}
		next := pageCursor(page[len(page)-1])
		if next == "" || next == prev {
			return seen, nil
		}
		prev, since = next, next
	}
	return seen, fmt.Errorf("chat: chathistory pagination exceeded %d pages", historyMaxPages)
}

// pageCursor 用最后一条历史消息生成下一页 CHATHISTORY AFTER 游标。
func pageCursor(msg Message) string {
	if msg.MsgID != "" {
		return "msgid=" + msg.MsgID
	}
	if stamp := canonicalChatHistoryTime(msg.Time); stamp != "" {
		return "timestamp=" + stamp
	}
	if msg.Time != "" {
		return "timestamp=" + msg.Time
	}
	return ""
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

func (s *session) waitBatch(ctx context.Context) error {
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-s.batchDone:
		return err
	case <-s.down:
		if s.haltOnDown.Load() {
			return fmt.Errorf("chat: disconnected")
		}
		return s.waitBatchAfterDown(ctx, timer)
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return fmt.Errorf("chat: timed out waiting for chathistory")
	}
}

// waitBatchAfterDown 在非 follow 会话上忽略断开信号，继续等到 batch 或超时。
func (s *session) waitBatchAfterDown(ctx context.Context, timer *time.Timer) error {
	select {
	case err := <-s.batchDone:
		return err
	case <-ctx.Done():
		return ctx.Err()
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

// historyRef 把 --since 转成 CHATHISTORY 选择器。
//
// RFC3339 时间以及 timestamp= 前缀会规范成 UTC 毫秒；msgid 与 msgid= 保持原样。
func historyRef(since string) string {
	since = strings.TrimSpace(since)
	if stamp := canonicalChatHistoryTime(since); stamp != "" {
		return "timestamp=" + stamp
	}
	if raw, ok := strings.CutPrefix(since, "timestamp="); ok {
		if stamp := canonicalChatHistoryTime(raw); stamp != "" {
			return "timestamp=" + stamp
		}
		return since
	}
	if strings.HasPrefix(since, "msgid=") {
		return since
	}
	return "msgid=" + since
}

// canonicalChatHistoryTime 把可解析时间收成 CHATHISTORY 要求的 UTC 毫秒串。
//
// 无法解析时返回空串，调用方再决定是原样发送还是改走 msgid。
func canonicalChatHistoryTime(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339, raw)
	}
	if err != nil {
		return ""
	}
	return parsed.UTC().Format(chatHistoryTimeLayout)
}

// chatHistoryFail 把 CHATHISTORY 的 FAIL 回复收成错误，带上服务器 code 与 description。
func chatHistoryFail(msg ircmsg.Message) error {
	code, desc := "", ""
	if len(msg.Params) > 1 {
		code = strings.TrimSpace(msg.Params[1])
	}
	if len(msg.Params) > 2 {
		desc = strings.TrimSpace(msg.Params[len(msg.Params)-1])
	}
	switch {
	case code != "" && desc != "":
		return fmt.Errorf("chat: chathistory failed: %s: %s", code, desc)
	case code != "":
		return fmt.Errorf("chat: chathistory failed: %s", code)
	case desc != "":
		return fmt.Errorf("chat: chathistory failed: %s", desc)
	default:
		return fmt.Errorf("chat: chathistory failed")
	}
}
