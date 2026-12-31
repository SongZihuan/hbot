package chat

import (
	"fmt"
	"strings"
	"time"

	"github.com/ergochat/irc-go/ircevent"
)

const (
	historyPageSize = 100
	historyMaxPages = 1000
)

// history 拉取与 bot 的私聊历史。实时 PRIVMSG 只进 live 队列，避免分页时被清掉。
//
// seen 是调用方已输出的消息键，重连补读时传入以免重复打印。
//
// 返回值是已经打印过的消息键，供 --follow 去重。
func (s *session) history(opt Options, seen map[string]bool) (map[string]bool, error) {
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
		if err := s.waitBatch(); err != nil {
			return seen, err
		}
		page := s.takeHist()
		added := 0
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
			added++
			s.noteCursor(msg)
			if err := writeMessage(opt, msg); err != nil {
				return seen, err
			}
		}
		if since == "" || added == 0 || len(page) == 0 {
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
