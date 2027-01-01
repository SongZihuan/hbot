package botcore

import (
	"context"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/timeline"
)

// buildThinkRequest 先从 memory 读取快照，再交给 timeline 组装存储消息，并转换为模型请求。
func (r *runner) buildThinkRequest(ctx context.Context, pending []storecontract.TodoItem, reminded map[string]struct{}) (llmcontract.ThinkRequest, error) {
	var memSnap string
	if r.memory != nil {
		memSnap = r.memory.ContextSnapshot(ctx)
	}
	built, err := r.timeline.Build(ctx, timeline.BuildInput{
		Pending:        pending,
		Reminded:       reminded,
		MemorySnapshot: memSnap,
	})
	if err != nil {
		return llmcontract.ThinkRequest{}, err
	}
	return llmcontract.ThinkRequest{
		System:   built.System,
		Messages: storeMessagesToLLM(built.Messages),
		Tools:    r.listTools(),
	}, nil
}

// wokenTodoIDs 收集本轮实际展示给模型的待办 ID 集合（最多 [timeline.MaxPromptTodos] 条）。
//
// 供主循环在下一轮结束检查时识别哪些被唤醒的待办仍既未完成也未挂 cron 延后。
func wokenTodoIDs(pending []storecontract.TodoItem) map[string]struct{} {
	limit := min(len(pending), timeline.MaxPromptTodos)
	if limit == 0 {
		return nil
	}
	ids := make(map[string]struct{}, limit)
	for _, item := range pending[:limit] {
		ids[item.ID] = struct{}{}
	}
	return ids
}

// unhandledTodoIDs 筛选上一轮已唤醒且当前仍处于 pending 状态的待办 ID 集合。
//
// 这类待办不会被扣留、丢弃或转死信，而是在下一轮上下文中附带明确提醒。
func unhandledTodoIDs(pending []storecontract.TodoItem, prevWoken map[string]struct{}) map[string]struct{} {
	if len(prevWoken) == 0 || len(pending) == 0 {
		return nil
	}
	var out map[string]struct{}
	for _, item := range pending {
		if _, ok := prevWoken[item.ID]; !ok {
			continue
		}
		if out == nil {
			out = make(map[string]struct{})
		}
		out[item.ID] = struct{}{}
	}
	return out
}
