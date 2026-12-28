package core

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// wakeSession 保存单次唤醒周期内的可变状态，避免把超长主循环堆在一个函数里。
//
// 由 [Engine.beginWakeSession] 创建，结束时调用 [wakeSession.end]。
type wakeSession struct {
	e             *Engine
	turnCtx       context.Context
	batch         []InboxEvent
	pendingUnread map[int64]InboxEvent
	messages      []Message
	systemPrompt  string
	userMsg       Message
	userPersisted bool
	budget        *BudgetTracker
	sleepRejects  int
	budgetWarned  bool
	finalNote     string
	sum           *TimelineSummary
}

// runWakeCycle 执行一次完整唤醒：组装上下文、多步推理、工具循环，直到休眠获批或失败。
//
// 失败时会给本轮仍未确认的事件记一次失败，避免毒丸事件无限重试。
func (e *Engine) runWakeCycle(ctx context.Context, batch []InboxEvent) error {
	turnCtx, cancel := context.WithTimeout(ctx, e.cfg.TurnTimeout)
	defer cancel()

	s := e.beginWakeSession(turnCtx, batch)
	defer s.end()

	if err := s.assemble(); err != nil {
		return err
	}
	if err := s.loop(); err != nil {
		return err
	}

	e.logger.Info("core: wake cycle completed",
		"bot_id", e.cfg.BotID,
		"steps", s.budget.Steps(),
		"tokens", s.budget.Tokens(),
	)
	e.maybeCompactTimeline(turnCtx, s.sum, s.budget.Steps())
	return nil
}

// beginWakeSession 标记引擎忙碌并初始化本轮未读集合。
func (e *Engine) beginWakeSession(turnCtx context.Context, batch []InboxEvent) *wakeSession {
	intCh := make(chan struct{})
	e.mu.Lock()
	e.busy = true
	e.interruptCh = intCh
	e.currentActivity = summarizeBatchActivity(batch)
	e.mu.Unlock()

	pendingUnread := make(map[int64]InboxEvent, len(batch))
	for _, ev := range batch {
		if ev.ID > 0 {
			pendingUnread[ev.ID] = ev
		}
	}
	return &wakeSession{
		e:             e,
		turnCtx:       turnCtx,
		batch:         batch,
		pendingUnread: pendingUnread,
		budget: NewBudgetTracker(Budget{
			MaxSteps:  e.cfg.MaxSteps,
			MaxTokens: e.cfg.MaxTokens,
			Timeout:   e.cfg.TurnTimeout,
		}),
	}
}

// end 在唤醒周期结束时清除忙碌标记与打断通道。
func (s *wakeSession) end() {
	s.e.mu.Lock()
	s.e.busy = false
	s.e.interruptCh = nil
	s.e.currentActivity = ""
	s.e.mu.Unlock()
}

// markTurnRead 把本轮已确认的 Inbox ID 从未读集合中移除。
func (s *wakeSession) markTurnRead(ids []int64) {
	for _, id := range ids {
		delete(s.pendingUnread, id)
	}
}

// failRemaining 在本轮失败时给仍未确认的事件记一次失败，避免毒丸事件无限重试。
func (s *wakeSession) failRemaining(err error) {
	if len(s.pendingUnread) == 0 {
		return
	}
	ids := sortedIDs(s.pendingUnread)
	msg := "turn failed"
	if err != nil {
		msg = err.Error()
	}
	if rerr := s.e.recordInboxFailure(context.Background(), ids, msg, s.e.cfg.MaxInboxAttempts); rerr != nil {
		s.e.logger.Warn("core: record inbox failure failed", "err", rerr)
	}
}

// hookCaller 让 Hook 复用与模型相同的工具路由，并同步本轮已读集合。
func (s *wakeSession) hookCaller(hCtx context.Context, name string, args []byte) (ToolResult, error) {
	return s.e.callAnyTool(hCtx, name, args, s.markTurnRead)
}

// assemble 拼接摘要、活跃时间线与本轮唤醒消息，但先不落盘唤醒消息。
//
// 唤醒消息要等首次模型成功后再写入时间线，避免失败重试时重复落盘。
func (s *wakeSession) assemble() error {
	nowStr := time.Now().Format(time.RFC3339)
	sysVars := map[string]any{
		"now": nowStr,
		"bot": map[string]any{"id": s.e.cfg.BotID},
	}
	beforeSystem := s.e.hooks.RunSlot(s.turnCtx, hookSlotInput{
		Slot:          HookBeforeSystem,
		Vars:          sysVars,
		Call:          s.hookCaller,
		MaxTotalBytes: defaultHookTotalMaxBytes,
	})
	s.systemPrompt = buildSystemPrompt(s.e.cfg.SystemPrompt, beforeSystem)

	sum, err := s.e.loadSummary(s.turnCtx)
	if err != nil {
		s.failRemaining(err)
		return fmt.Errorf("core: load summary: %w", err)
	}
	s.sum = sum
	if sum != nil && strings.TrimSpace(sum.Summary) != "" {
		s.messages = append(s.messages, Message{
			Role:    RoleAssistant,
			Content: "[Recent timeline summary]\n" + sum.Summary,
		})
	}
	active, err := s.e.listActiveTimeline(s.turnCtx, s.e.cfg.TimelineLimit)
	if err != nil {
		s.failRemaining(err)
		return fmt.Errorf("core: list active timeline: %w", err)
	}
	s.messages = append(s.messages, sanitizeTimelineMessages(active)...)

	wakeVars := buildWakeVars(nowStr, s.e.cfg.BotID, s.batch)
	beforeWakeText := s.e.hooks.RunSlot(s.turnCtx, hookSlotInput{
		Slot:          HookBeforeWake,
		Vars:          wakeVars,
		Call:          s.hookCaller,
		MaxTotalBytes: defaultHookTotalMaxBytes,
	})
	s.userMsg = Message{
		Role:      RoleUser,
		Content:   formatWakeMessage(nowStr, beforeWakeText, s.batch),
		CreatedAt: time.Now().UTC(),
	}
	// 首次模型步骤成功前不落盘唤醒消息，避免失败重试把重复唤醒写入时间线。
	s.messages = append(s.messages, s.userMsg)
	s.e.logger.Info("core: wake cycle started", "bot_id", s.e.cfg.BotID, "events", len(s.batch))
	return nil
}

// drainMidTurn 把中途到达的事件折叠进时间线与本轮消息列表。
func (s *wakeSession) drainMidTurn() error {
	mid := s.e.popMidTurnEvents()
	if len(mid) == 0 {
		return nil
	}
	for _, ev := range mid {
		if ev.ID > 0 {
			s.pendingUnread[ev.ID] = ev
		}
	}
	msg := Message{
		Role:      RoleUser,
		Content:   formatWakeMessage(time.Now().Format(time.RFC3339), "", mid),
		CreatedAt: time.Now().UTC(),
	}
	if _, err := s.e.appendTimeline(s.turnCtx, msg); err != nil {
		return err
	}
	s.messages = append(s.messages, msg)
	s.e.logger.Info("core: mid-turn events folded", "count", len(mid))
	return nil
}

// loop 反复执行推理步骤，直到休眠获批或出错。
func (s *wakeSession) loop() error {
	for {
		done, err := s.step()
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

// step 执行单步预算检查、模型生成，以及休眠或工具分支。
//
// 返回值：
//   - done == true：本轮唤醒周期可以结束。
//   - done == false：还应继续下一步。
func (s *wakeSession) step() (done bool, err error) {
	if err := s.budget.CheckStep(s.turnCtx); err != nil {
		s.failRemaining(err)
		return false, err
	}
	if err := s.drainMidTurn(); err != nil {
		s.failRemaining(err)
		return false, err
	}

	resp, interrupted, err := s.generate()
	if err != nil {
		return false, err
	}
	if interrupted {
		return false, nil
	}
	if err := s.recordModelStep(resp); err != nil {
		return false, err
	}
	if len(resp.ToolCalls) == 0 {
		return s.handleSleepIntent(resp)
	}
	if err := s.executeToolCalls(resp.ToolCalls); err != nil {
		return false, err
	}
	if err := s.foldMidTurnAfterTools(); err != nil {
		return false, err
	}
	s.maybeWarnBudget()
	return false, nil
}
