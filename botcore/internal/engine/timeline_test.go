package engine

import (
	"context"
	"strings"
	"testing"
)

func TestTimelineBuildCommitAndCompact(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	mgr := newTimelineManager(timelineConfig{
		systemPrompt:       "role",
		compactThreshold:   2,
		maxToolOutputBytes: 10,
	}, st, nil)

	pending := []TodoItem{{
		ID:        "T1",
		Title:     "hello",
		Detail:    "full body",
		Source:    "im",
		EventName: "msg",
		EventID:   "e1",
		Status:    TodoPending,
	}}
	res, err := mgr.build(ctx, thinkBuildInput{pending: pending, tools: []ToolSpec{{Name: "t"}}})
	if err != nil || !strings.Contains(res.System, "role") || len(res.Messages) != 1 ||
		!strings.Contains(res.Messages[0].Content, "id=T1") ||
		!strings.Contains(res.Messages[0].Content, "full body") {
		t.Fatalf("unexpected build result: %+v err=%v", res, err)
	}
	if len(st.msgs) != 0 {
		t.Fatal("build must not persist temporary pending todo message")
	}

	// 空内容且无工具调用时不写入空助手消息。
	if err := mgr.commitThink(ctx, nil, "   ", nil); err != nil {
		t.Fatalf("commitThink empty: %v", err)
	}
	if len(st.msgs) != 0 {
		t.Fatalf("expected no message persisted for empty think, got %+v", st.msgs)
	}

	if err := mgr.commitThink(ctx, nil, "thought", []ToolCall{{ID: "c1", Name: "t"}}); err != nil {
		t.Fatalf("commitThink: %v", err)
	}
	if len(st.msgs) != 1 || st.msgs[0].Role != RoleAssistant {
		t.Fatalf("expected 1 assistant message persisted, got %+v", st.msgs)
	}
	if err := mgr.appendToolResult(ctx, ToolResult{ToolCallID: "c1", Name: "t", Content: "0123456789abcdef"}); err != nil {
		t.Fatalf("appendToolResult: %v", err)
	}
	if !strings.Contains(st.msgs[1].ToolResult.Content, "[truncated]") {
		t.Fatalf("expected truncated tool result, got %q", st.msgs[1].ToolResult.Content)
	}
	// 再追加一条以超过 compactThreshold=2。
	if err := mgr.commitThink(ctx, nil, "more", nil); err != nil {
		t.Fatalf("commitThink 2: %v", err)
	}
	mgr.compact(ctx, funcModel{fn: func(_ context.Context, _ ThinkRequest) (*ThinkResponse, error) {
		return &ThinkResponse{Content: "compact-ok"}, nil
	}})
	if st.sum == nil || st.sum.Summary != "compact-ok" {
		t.Fatalf("expected compacted summary, got %+v", st.sum)
	}
}

func TestFormatPendingTodosReminder(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	mgr := newTimelineManager(timelineConfig{systemPrompt: "role"}, st, nil)

	pending := []TodoItem{
		{ID: "T1", Title: "still pending", Status: TodoPending},
		{ID: "T2", Title: "fresh item", Status: TodoPending},
	}
	reminded := map[string]struct{}{"T1": {}}
	req, err := mgr.build(ctx, thinkBuildInput{pending: pending, reminded: reminded})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(req.Messages) != 1 {
		t.Fatalf("expected 1 message, got %+v", req.Messages)
	}
	content := req.Messages[0].Content
	t1Pos := strings.Index(content, "[todo id=T1]")
	t2Pos := strings.Index(content, "[todo id=T2]")
	if t1Pos < 0 || t2Pos <= t1Pos {
		t.Fatalf("unexpected todo ordering: %q", content)
	}
	if !strings.Contains(content[t1Pos:t2Pos], unhandledTodoReminder) {
		t.Fatalf("expected reminder for T1, got %q", content)
	}
	if strings.Contains(content[t2Pos:], unhandledTodoReminder) {
		t.Fatalf("expected no reminder for T2, got %q", content)
	}

	// commitThink 落盘的待办快照不包含临时提醒文案，避免污染持久时间线。
	if err := mgr.commitThink(ctx, pending, "note", nil); err != nil {
		t.Fatalf("commitThink: %v", err)
	}
	if len(st.msgs) == 0 || strings.Contains(st.msgs[0].Content, unhandledTodoReminder) {
		t.Fatalf("expected persisted snapshot without transient reminder, got %+v", st.msgs)
	}
}
