package core

import (
	"fmt"
	"strings"
	"time"
)

// handleSleepIntent 在模型不再调用工具时检查休眠门禁。
//
// 返回值：
//   - slept == true：休眠获批，本轮唤醒周期可以结束。
//   - slept == false：门禁未通过或仍有中途事件，应继续循环。
func (s *wakeSession) handleSleepIntent(resp *ModelResponse) (slept bool, err error) {
	// 模型生成期间若有新事件到达，立即继续循环。
	if err := s.drainMidTurn(); err != nil {
		s.failRemaining(err)
		return false, err
	}
	if len(s.e.peekMidTurnEvents()) > 0 {
		return false, nil
	}

	remaining := sortedIDs(s.pendingUnread)
	gateReasons := s.sleepGateReasons(resp, remaining)
	if len(gateReasons) == 0 {
		s.finalNote = resp.Content
		return true, nil
	}
	return false, s.rejectSleep(gateReasons, remaining)
}

// sleepGateReasons 收集未读事件与 before_sleep Hook 给出的驳回理由。
func (s *wakeSession) sleepGateReasons(resp *ModelResponse, remaining []int64) []string {
	sleepVars := map[string]any{
		"now":        time.Now().Format(time.RFC3339),
		"bot":        map[string]any{"id": s.e.cfg.BotID},
		"turn":       map[string]any{"steps": s.budget.Steps(), "summary": TruncateUTF8(resp.Content, 1024)},
		"unread_ids": remaining,
	}
	var gateReasons []string
	if len(remaining) > 0 {
		gateReasons = append(gateReasons, fmt.Sprintf(
			"Unread inbox events remain unacknowledged: %v. Handle them (or record them on your workboard/clock) and call inbox__mark_read with their inbox_id before sleeping.",
			remaining,
		))
	}
	if hookNote := s.e.hooks.RunSlot(s.turnCtx, hookSlotInput{
		Slot:          HookBeforeSleep,
		Vars:          sleepVars,
		Call:          s.hookCaller,
		MaxTotalBytes: defaultHookTotalMaxBytes,
	}); hookNote != "" {
		gateReasons = append(gateReasons, hookNote)
	}
	return gateReasons
}

// rejectSleep 记录一次休眠驳回，并把理由写回时间线让模型继续处理。
func (s *wakeSession) rejectSleep(gateReasons []string, remaining []int64) error {
	s.sleepRejects++
	if s.sleepRejects > s.e.cfg.MaxSleepRejects {
		err := fmt.Errorf("%w: sleep gate rejected %d times (unread=%v)", ErrBudgetExceeded, s.sleepRejects, remaining)
		s.failRemaining(err)
		return err
	}
	remindMsg := Message{
		Role:      RoleUser,
		Content:   "[sleep gate]\n" + strings.Join(gateReasons, "\n\n"),
		CreatedAt: time.Now().UTC(),
	}
	if _, err := s.e.appendTimeline(s.turnCtx, remindMsg); err != nil {
		s.failRemaining(err)
		return err
	}
	s.messages = append(s.messages, remindMsg)
	s.e.logger.Info("core: sleep rejected by gate", "rejects", s.sleepRejects, "unread", remaining)
	return nil
}
