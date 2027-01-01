package botcore

import (
	"context"
	"fmt"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/job"
)

// runStep 同步执行一次思考，持久化助手消息后按序串行执行工具并落盘结果。
//
// 参数：
//   - pending：本轮从存储读取的活跃待办列表。
//   - reminded：上一轮已唤醒但仍未处理、本轮需附带明确提醒的待办 ID 集合。
//
// 时间线持久化失败时立即返回，不执行对应工具，也不追加无法配对的工具结果。
func (r *runner) runStep(ctx context.Context, pending []storecontract.TodoItem, reminded map[string]struct{}) error {
	req, err := r.buildThinkRequest(ctx, pending, reminded)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.RoundID = r.beginRound()
	r.emitSystemPrompt(req.System)
	r.emitRoundMessages(req.Messages)
	started := time.Now()
	resp, err := r.model.Generate(ctx, req)
	if err != nil {
		return fmt.Errorf("model generate: %w", err)
	}
	if resp == nil {
		return nil
	}
	r.emitThink(resp, started)
	assistantMsg := llmMessageToStore(llmcontract.Message{
		Role:      llmcontract.RoleAssistant,
		Content:   resp.Content,
		ToolCalls: resp.ToolCalls,
		CreatedAt: time.Now().UTC(),
	})
	if err := r.timeline.CommitThink(ctx, pending, assistantMsg); err != nil {
		return fmt.Errorf("commit think: %w", err)
	}
	r.commitRoundMessages(req.Messages)
	if len(resp.ToolCalls) == 0 {
		return nil
	}
	return r.runToolCalls(ctx, resp.ToolCalls)
}

// runToolCalls 在同一助手步内串行执行工具调用；一旦收到新事件触发突发思考，
// 剩余未执行调用全部写入配对的未执行结果后立即返回思考。
func (r *runner) runToolCalls(ctx context.Context, calls []llmcontract.ToolCall) error {
	urgentCh, stopUrgent := r.beginForegroundTools()
	defer stopUrgent()

	urgentTriggered := false
	var skippedIDs []string
	for _, tc := range calls {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var res llmcontract.ToolResult
		r.emitToolCall(tc)
		toolStarted := time.Now()
		skipped := urgentTriggered || job.HasUrgentSignal(urgentCh)
		if skipped {
			urgentTriggered = true
			skippedIDs = append(skippedIDs, tc.ID)
			res = job.SkippedToolResult(tc)
		} else {
			r.emitToolStart(tc)
			out := r.executeTool(ctx, tc, urgentCh)
			res = out.Result
			if out.Urgent {
				urgentTriggered = true
			}
			r.emitToolDone(tc, res, toolStarted)
		}
		if skipped {
			r.emitToolResult(tc, res)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		toolMsg := llmMessageToStore(llmcontract.Message{
			Role:       llmcontract.RoleTool,
			ToolResult: &res,
			CreatedAt:  time.Now().UTC(),
		})
		if err := r.timeline.AppendToolResult(ctx, toolMsg); err != nil {
			return fmt.Errorf("append tool result (%s): %w", tc.Name, err)
		}
	}
	if urgentTriggered {
		r.emitUrgent(skippedIDs)
	}
	return nil
}

// beginForegroundTools 登记前台工具执行阶段，返回突发思考广播通道与收尾注销函数。
func (r *runner) beginForegroundTools() (<-chan struct{}, func()) {
	ch := make(chan struct{})
	r.urgentMu.Lock()
	r.urgentCh = ch
	r.urgentMu.Unlock()
	return ch, func() {
		r.urgentMu.Lock()
		if r.urgentCh == ch {
			r.urgentCh = nil
		}
		r.urgentMu.Unlock()
	}
}
