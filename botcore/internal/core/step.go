package core

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// generate 调用模型，并在 interrupt 到达时取消本步生成。
//
// 返回值：
//   - interrupted == true：本步因紧急事件被取消，调用方应继续循环而不是当作模型失败。
//   - interrupted == false：本步正常结束或按普通错误返回。
func (s *wakeSession) generate() (resp *ModelResponse, interrupted bool, err error) {
	tools := s.e.listAllTools(s.turnCtx)

	// 生成过程中若收到 interrupt 事件，立即取消本步上下文。
	stepCtx, cancelStep := context.WithCancel(s.turnCtx)
	intWatch := s.e.currentInterruptChan()
	stopWatch := make(chan struct{})
	interruptCh := make(chan struct{}, 1)
	go func() {
		select {
		case <-intWatch:
			select {
			case interruptCh <- struct{}{}:
			default:
			}
			cancelStep()
		case <-stopWatch:
		case <-stepCtx.Done():
		}
	}()

	stepStart := time.Now()
	resp, err = s.e.model.Generate(stepCtx, ModelRequest{
		System:   s.systemPrompt,
		Messages: s.messages,
		Tools:    tools,
	})
	close(stopWatch)
	cancelStep()

	if err != nil {
		if s.wasInterrupted(interruptCh) && s.turnCtx.Err() == nil {
			s.e.logger.Info("core: model generation interrupted by urgent event")
			s.e.resetInterruptChan()
			if derr := s.drainMidTurn(); derr != nil {
				s.failRemaining(derr)
				return nil, false, derr
			}
			return nil, true, nil
		}
		s.failRemaining(err)
		return nil, false, fmt.Errorf("core: model generate: %w", err)
	}

	totalTokens := resp.Usage.TotalTokens
	if totalTokens == 0 {
		totalTokens = resp.Usage.InputTokens + resp.Usage.OutputTokens
	}
	s.e.logger.Info("core: model step completed",
		"step", s.budget.Steps(),
		"tool_calls", len(resp.ToolCalls),
		"tokens", totalTokens,
		"duration", time.Since(stepStart).Round(time.Millisecond),
	)
	if err := s.budget.AddTokens(totalTokens); err != nil {
		s.failRemaining(err)
		return nil, false, err
	}
	return resp, false, nil
}

// wasInterrupted 非阻塞地判断打断通道是否已触发。
func (s *wakeSession) wasInterrupted(interrupted <-chan struct{}) bool {
	select {
	case <-interrupted:
		return true
	default:
		return false
	}
}

// recordModelStep 在首次模型成功后落盘唤醒消息，并追加助手回复。
func (s *wakeSession) recordModelStep(resp *ModelResponse) error {
	if !s.userPersisted {
		if _, err := s.e.appendTimeline(s.turnCtx, s.userMsg); err != nil {
			s.failRemaining(err)
			return fmt.Errorf("core: append wakeup message: %w", err)
		}
		s.userPersisted = true
	}

	assistantMsg := Message{
		Role:      RoleAssistant,
		Content:   resp.Content,
		ToolCalls: resp.ToolCalls,
		CreatedAt: time.Now().UTC(),
	}
	if _, err := s.e.appendTimeline(s.turnCtx, assistantMsg); err != nil {
		s.failRemaining(err)
		return fmt.Errorf("core: append assistant message: %w", err)
	}
	s.messages = append(s.messages, assistantMsg)
	return nil
}

// executeToolCalls 顺序执行本步工具，并保证每个 tool_call 都有对应回复。
func (s *wakeSession) executeToolCalls(calls []ToolCall) error {
	// 同一助手步内必须先写完所有 tool_call_id 对应的 RoleTool 回复，再折叠 mid-turn 事件。
	interruptState := toolContinue
	for _, tc := range calls {
		tr, nextState := s.runOneTool(tc, interruptState)
		interruptState = nextState
		toolMsg := Message{
			Role:       RoleTool,
			ToolResult: &tr,
			CreatedAt:  time.Now().UTC(),
		}
		if _, err := s.e.appendTimeline(s.turnCtx, toolMsg); err != nil {
			s.failRemaining(err)
			return fmt.Errorf("core: append tool message: %w", err)
		}
		s.messages = append(s.messages, toolMsg)
	}
	if interruptState == toolSkipRemaining {
		s.e.resetInterruptChan()
	}
	return nil
}

// toolInterruptState 表示本步后续工具是否因 interrupt 被跳过。
type toolInterruptState string

const (
	// toolContinue 表示尚未发生 interrupt，当前工具可以正常执行。
	toolContinue toolInterruptState = "continue"
	// toolSkipRemaining 表示已发生 interrupt，后续工具应跳过并补错误回复。
	toolSkipRemaining toolInterruptState = "skip_remaining"
)

// runOneTool 执行单个工具，并在 interrupt 时跳过或宽限取消。
//
// 返回值：
//   - next == [toolSkipRemaining]：本步剩余工具都应跳过。
//   - next == [toolContinue]：后续工具仍可正常执行。
func (s *wakeSession) runOneTool(tc ToolCall, state toolInterruptState) (result ToolResult, next toolInterruptState) {
	tr := ToolResult{
		ToolCallID: tc.ID,
		Name:       tc.Name,
	}
	if state != toolSkipRemaining {
		select {
		case <-s.e.currentInterruptChan():
			state = toolSkipRemaining
		default:
		}
	}
	if state == toolSkipRemaining {
		tr.IsError = true
		tr.Content = fmt.Sprintf("tool %s skipped due to urgent interrupt", tc.Name)
		return tr, toolSkipRemaining
	}

	toolCtx, cancelTool := context.WithCancel(s.turnCtx)
	intWatch := s.e.currentInterruptChan()
	stopToolWatch := make(chan struct{})
	toolInterrupted := make(chan struct{}, 1)
	go func() {
		select {
		case <-intWatch:
			// 给短工具一个短暂宽限期，再硬取消。
			timer := time.NewTimer(s.e.cfg.InterruptGrace)
			defer timer.Stop()
			select {
			case <-timer.C:
				select {
				case toolInterrupted <- struct{}{}:
				default:
				}
				cancelTool()
			case <-stopToolWatch:
			case <-toolCtx.Done():
			}
		case <-stopToolWatch:
		case <-toolCtx.Done():
		}
	}()

	toolStart := time.Now()
	res, err := s.e.callAnyTool(toolCtx, tc.Name, tc.Arguments, s.markTurnRead)
	close(stopToolWatch)
	cancelTool()

	if s.toolWasInterrupted(toolInterrupted, err) {
		tr.IsError = true
		tr.Content = fmt.Sprintf("tool %s was interrupted by an urgent event before finishing; external side effect may or may not have completed", tc.Name)
		s.e.resetInterruptChan()
		state = toolSkipRemaining
	} else if err != nil {
		tr.IsError = true
		tr.Content = err.Error()
	} else {
		tr.Content = res.Content
		tr.IsError = res.IsError
	}
	tr.Content = TruncateUTF8(tr.Content, s.e.cfg.MaxToolOutputBytes)
	s.e.logger.Info("core: tool call completed",
		"tool", tc.Name,
		"is_error", tr.IsError,
		"duration", time.Since(toolStart).Round(time.Millisecond),
	)
	return tr, state
}

// toolWasInterrupted 判断工具是否因紧急事件被取消。
func (s *wakeSession) toolWasInterrupted(toolInterrupted <-chan struct{}, err error) bool {
	wasToolInterrupted := s.wasInterrupted(toolInterrupted)
	return wasToolInterrupted || (err != nil && errors.Is(err, context.Canceled) && s.turnCtx.Err() == nil)
}

// foldMidTurnAfterTools 在本步全部工具回复写完后再折叠中途事件。
func (s *wakeSession) foldMidTurnAfterTools() error {
	if len(s.e.peekMidTurnEvents()) == 0 {
		return nil
	}
	if derr := s.drainMidTurn(); derr != nil {
		s.failRemaining(derr)
		return derr
	}
	return nil
}

// maybeWarnBudget 在剩余步数很少时提醒模型收尾，且每轮只提醒一次。
func (s *wakeSession) maybeWarnBudget() {
	if s.e.cfg.MaxSteps < 4 || s.budgetWarned {
		return
	}
	remaining := s.e.cfg.MaxSteps - s.budget.Steps()
	if remaining <= 0 || remaining > 2 {
		return
	}
	s.budgetWarned = true
	s.messages = append(s.messages, Message{
		Role: RoleUser,
		Content: fmt.Sprintf(
			"[budget warning] You have only %d step(s) remaining in this wake cycle (%d/%d used). Wrap up now: record any unfinished work on your workboard, send a status update if needed, call inbox__mark_read for delivered events, and stop calling tools to sleep.",
			remaining, s.budget.Steps(), s.e.cfg.MaxSteps,
		),
		CreatedAt: time.Now().UTC(),
	})
	s.e.logger.Info("core: injected step budget warning", "remaining", remaining, "max_steps", s.e.cfg.MaxSteps)
}
