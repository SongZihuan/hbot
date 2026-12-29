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

	obs := []Observation{{ID: 1, EndpointID: "im", EventID: "e1", EventName: "msg", Text: "hello"}}
	res, err := mgr.build(ctx, obs, []ToolSpec{{Name: "t"}})
	if err != nil || !strings.Contains(res.System, "role") || len(res.Messages) != 1 || !strings.Contains(res.Messages[0].Content, "hello") {
		t.Fatalf("unexpected build result: %+v err=%v", res, err)
	}
	if len(st.msgs) != 0 {
		t.Fatal("build must not persist pending observations")
	}
	if err := mgr.commitThink(ctx, obs, "thought", nil); err != nil {
		t.Fatalf("commitThink: %v", err)
	}
	if err := mgr.appendToolResult(ctx, ToolResult{ToolCallID: "c1", Name: "t", Content: "0123456789abcdef"}); err != nil {
		t.Fatalf("appendToolResult: %v", err)
	}
	if !strings.Contains(st.msgs[2].ToolResult.Content, "[truncated]") {
		t.Fatalf("expected truncated tool result, got %q", st.msgs[2].ToolResult.Content)
	}
	mgr.compact(ctx, funcModel{fn: func(_ context.Context, _ ThinkRequest) (*ThinkResponse, error) {
		return &ThinkResponse{Content: "compact-ok"}, nil
	}})
	if st.sum == nil || st.sum.Summary != "compact-ok" {
		t.Fatalf("expected compacted summary, got %+v", st.sum)
	}
}
