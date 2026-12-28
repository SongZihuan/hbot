package core

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// wakeSession 保存单次唤醒周期内的可变状态，避免把超长主循环堆在一个函数里。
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
	e.maybeCompactTimeline(turnCtx, s.sum, s.budget.Steps(), s.finalNote)
	return nil
}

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

func (s *wakeSession) end() {
	s.e.mu.Lock()
	s.e.busy = false
	s.e.interruptCh = nil
	s.e.currentActivity = ""
	s.e.mu.Unlock()
}

func (s *wakeSession) markTurnRead(ids []int64) {
	for _, id := range ids {
		delete(s.pendingUnread, id)
	}
}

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

func (s *wakeSession) hookCaller(hCtx context.Context, name string, args []byte) (ToolResult, error) {
	return s.e.callAnyTool(hCtx, name, args, s.markTurnRead)
}

func (s *wakeSession) assemble() error {
	nowStr := time.Now().Format(time.RFC3339)
	sysVars := map[string]any{
		"now": nowStr,
		"bot": map[string]any{"id": s.e.cfg.BotID},
	}
	beforeSystem := s.e.hooks.RunSlot(s.turnCtx, HookBeforeSystem, sysVars, s.hookCaller, defaultHookTotalMaxBytes)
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
	beforeWakeText := s.e.hooks.RunSlot(s.turnCtx, HookBeforeWake, wakeVars, s.hookCaller, defaultHookTotalMaxBytes)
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

func (s *wakeSession) step() (bool, error) {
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
