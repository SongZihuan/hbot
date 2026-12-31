package chat

import (
	"context"
	"fmt"
	"time"
)

// followRetryMin、followRetryMax、followRetryLimit 分别是首次等待、上限和放弃次数。测试可改短。
var followRetryMin, followRetryMax, followRetryLimit = 250 * time.Millisecond, 4 * time.Second, 10

// follow 在历史输出之后持续打印新消息；断线时退避重连，失败达到上限则返回错误。
func (s *session) follow(ctx context.Context, opt Options, seen map[string]bool) error {
	cur := s
	cur.haltOnDown.Store(true)
	defer cur.close()
	for {
		msg, state := cur.nextFollow(ctx)
		switch state {
		case followCanceled:
			return nil
		case followDown:
			next, err := cur.recover(ctx, opt, seen)
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
			cur = next
			defer cur.close()
		case followMessage:
			if err := printFollow(opt, seen, cur, msg); err != nil {
				return err
			}
		}
	}
}

// followState 区分 follow 循环里的消息、断线和取消。
type followState int

const (
	followMessage followState = iota
	followDown
	followCanceled
)

// popLive 取出一条已入队的实时消息。
func (s *session) popLive() (Message, bool) {
	msgs := s.takeLive()
	if len(msgs) == 0 {
		return Message{}, false
	}
	if len(msgs) > 1 {
		s.mu.Lock()
		s.live = append(msgs[1:], s.live...)
		s.mu.Unlock()
	}
	return msgs[0], true
}

// nextFollow 取出下一条实时消息；连接断开或上下文取消时返回对应状态。
func (s *session) nextFollow(ctx context.Context) (Message, followState) {
	for {
		if msg, ok := s.popLive(); ok {
			return msg, followMessage
		}
		select {
		case <-ctx.Done():
			return Message{}, followCanceled
		case <-s.down:
			if msg, ok := s.popLive(); ok {
				return msg, followMessage
			}
			return Message{}, followDown
		case <-s.liveWait:
		}
	}
}

// printFollow 按 msgid 去重后输出一条 follow 消息；历史完整后才推进补读游标。
func printFollow(opt Options, seen map[string]bool, sess *session, msg Message) error {
	if !related(msg, opt) {
		return nil
	}
	if key := stableKey(msg); key != "" {
		if seen[key] {
			return nil
		}
		seen[key] = true
	}
	if sess.histReady {
		sess.noteCursor(msg)
	}
	return writeMessage(opt, msg)
}

// recover 关闭旧连接并按上限退避重连；成功后尽量用 chathistory 补上断线窗口。
func (s *session) recover(ctx context.Context, opt Options, seen map[string]bool) (*session, error) {
	s.mu.Lock()
	cursor, cursorTime := s.cursor, s.cursorTime
	s.mu.Unlock()
	s.close()
	s.waitLoop(ctx)
	noteFollow(opt, "chat: disconnected, reconnecting")

	delay := followRetryMin
	var lastErr error
	for attempt := 1; attempt <= followRetryLimit; attempt++ {
		if err := sleepFollow(ctx, delay); err != nil {
			return nil, err
		}
		next, err := dial(ctx, opt)
		if err != nil {
			lastErr = err
			noteFollow(opt, fmt.Sprintf("chat: reconnect failed: %v", err))
			delay = nextFollowDelay(delay)
			continue
		}
		next.haltOnDown.Store(true)
		next.mu.Lock()
		next.cursor, next.cursorTime = cursor, cursorTime
		next.mu.Unlock()
		if err := next.catchUp(ctx, opt, seen, cursor); err != nil {
			next.mu.Lock()
			if next.cursor != "" {
				cursor, cursorTime = next.cursor, next.cursorTime
			}
			next.mu.Unlock()
			next.close()
			next.waitLoop(ctx)
			lastErr = err
			noteFollow(opt, fmt.Sprintf("chat: reconnect catch-up failed: %v", err))
			delay = nextFollowDelay(delay)
			continue
		}
		next.histReady = true
		noteFollow(opt, "chat: reconnected")
		return next, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("chat: reconnect failed")
	}
	return nil, fmt.Errorf("chat: reconnect failed after %d attempts: %w", followRetryLimit, lastErr)
}

// catchUp 在重连后按游标补读断线期间的历史；服务器不支持时直接返回。
func (s *session) catchUp(ctx context.Context, opt Options, seen map[string]bool, cursor string) error {
	if !s.hasCap("draft/chathistory") {
		return nil
	}
	catch := opt
	if cursor != "" {
		catch.Since = cursor
	}
	_, err := s.history(ctx, catch, seen)
	return err
}

// waitLoop 等待旧连接的 Loop 退出，避免新旧会话抢同一个昵称。
func (s *session) waitLoop(ctx context.Context) {
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-s.loopDone:
	case <-timer.C:
	case <-ctx.Done():
	}
}

// sleepFollow 等待重连间隔，期间响应上下文取消。
func sleepFollow(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// nextFollowDelay 把重连等待加倍，但不超过 [followRetryMax]。
func nextFollowDelay(delay time.Duration) time.Duration {
	if next := delay * 2; next > 0 && next < followRetryMax {
		return next
	}
	return followRetryMax
}

// noteFollow 把重连过程写到 stderr；未提供 Err 时忽略。
func noteFollow(opt Options, text string) {
	if opt.Err == nil {
		return
	}
	_, _ = fmt.Fprintln(opt.Err, text)
}
