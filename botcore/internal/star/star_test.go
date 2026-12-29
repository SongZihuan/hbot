package star

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

func TestDefaultPolicyExternalAndBarrier(t *testing.T) {
	rt, err := New(DefaultSource, 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 空闲收到外部事件 → 触发 think。
	dirs, err := rt.Decide(engine.StateView{BotID: "b1"}, engine.Event{Kind: engine.EventExternal, InboxID: 1, Text: "hi"})
	if err != nil || len(dirs) != 1 || dirs[0].Kind != engine.DirectiveThink {
		t.Fatalf("expected [think], got %+v err=%v", dirs, err)
	}

	// 有活跃动作时收到外部事件 → 等待屏障，不抢跑 think。
	dirs, err = rt.Decide(engine.StateView{BotID: "b1", ActiveActions: 1}, engine.Event{Kind: engine.EventExternal, InboxID: 2})
	if err != nil || len(dirs) != 0 {
		t.Fatalf("expected empty while active action running, got %+v err=%v", dirs, err)
	}

	// think_done 带两个工具 → 派生两个 act。
	dirs, err = rt.Decide(engine.StateView{BotID: "b1"}, engine.Event{
		Kind: engine.EventThinkDone,
		ToolCalls: []engine.ToolCall{
			{ID: "c1", Name: "im__send", Arguments: json.RawMessage(`{"text":"a"}`)},
			{ID: "c2", Name: "notes__read", Arguments: json.RawMessage(`{}`)},
		},
	})
	if err != nil || len(dirs) != 2 || dirs[0].Kind != engine.DirectiveAct || dirs[1].CallID != "c2" {
		t.Fatalf("expected 2 act directives, got %+v err=%v", dirs, err)
	}

	// 第一个动作完成但仍有 1 个活跃动作 → 等齐后再 think。
	dirs, err = rt.Decide(engine.StateView{BotID: "b1", ActiveActions: 1}, engine.Event{Kind: engine.EventActionDone, CallID: "c1"})
	if err != nil || len(dirs) != 0 {
		t.Fatalf("expected wait for barrier, got %+v err=%v", dirs, err)
	}

	// 最后一个动作完成 → 立即 think。
	dirs, err = rt.Decide(engine.StateView{BotID: "b1", ActiveActions: 0}, engine.Event{Kind: engine.EventActionDone, CallID: "c2"})
	if err != nil || len(dirs) != 1 || dirs[0].Kind != engine.DirectiveThink {
		t.Fatalf("expected [think] after barrier cleared, got %+v err=%v", dirs, err)
	}
}

func TestDefaultPolicySleepGateAndTimeout(t *testing.T) {
	rt, err := New("", 0)
	if err != nil {
		t.Fatalf("New default: %v", err)
	}

	// 有未读时纯文本结束 → 注入休眠门禁 note + think。
	dirs, err := rt.Decide(engine.StateView{UnreadIDs: []int64{3}}, engine.Event{Kind: engine.EventThinkDone, Thought: "done"})
	if err != nil || len(dirs) != 2 || dirs[0].Kind != engine.DirectiveNote || !strings.Contains(dirs[0].Text, engine.SleepGateMarker) || dirs[1].Kind != engine.DirectiveThink {
		t.Fatalf("expected sleep gate note+think, got %+v err=%v", dirs, err)
	}

	// 驳回达 2 次且无待处理 → compact。
	dirs, err = rt.Decide(engine.StateView{UnreadIDs: []int64{3}, GateRejects: 2}, engine.Event{Kind: engine.EventThinkDone, Thought: "done"})
	if err != nil || len(dirs) != 1 || dirs[0].Kind != engine.DirectiveCompact {
		t.Fatalf("expected compact after max rejects, got %+v err=%v", dirs, err)
	}

	// 动作超时 → cancel_action。
	dirs, err = rt.Decide(engine.StateView{ActiveActions: 1}, engine.Event{Kind: engine.EventInternal, Name: engine.EventNameActionTimeout, CallID: "slow-1"})
	if err != nil || len(dirs) != 1 || dirs[0].Kind != engine.DirectiveCancelAction || dirs[0].CallID != "slow-1" {
		t.Fatalf("expected cancel_action, got %+v err=%v", dirs, err)
	}
}

func TestCustomInterruptAndStepLimit(t *testing.T) {
	src := `def on_event(state, event):
    if event["kind"] == "external" and "STOP" in event["text"]:
        if state["thinking"]:
            return [{"kind": "cancel_think"}, {"kind": "note", "text": "URGENT"}, {"kind": "think"}]
    return []
`
	rt, err := New(src, 1000)
	if err != nil {
		t.Fatalf("New custom: %v", err)
	}
	dirs, err := rt.Decide(engine.StateView{Thinking: true}, engine.Event{Kind: engine.EventExternal, Text: "STOP now"})
	if err != nil || len(dirs) != 3 || dirs[0].Kind != engine.DirectiveCancelThink || dirs[1].Text != "URGENT" || dirs[2].Kind != engine.DirectiveThink {
		t.Fatalf("unexpected interrupt directives: %+v err=%v", dirs, err)
	}

	// 语法错误与缺少入口应返回 ErrInvalidScript（同时匹配 engine.ErrInvalidConfig）。
	if err := Validate("def broken(:"); !errors.Is(err, ErrInvalidScript) || !errors.Is(err, engine.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidScript for syntax error, got %v", err)
	}
	if err := Validate("x = 1"); !errors.Is(err, ErrInvalidScript) {
		t.Fatalf("expected ErrInvalidScript for missing on_event, got %v", err)
	}

	// 超步数限制应返回 ErrExecFailed。
	loopSrc := `def on_event(state, event):
    for i in range(5000):
        pass
    return []
`
	loopRT, err := New(loopSrc, 500)
	if err != nil {
		t.Fatalf("New loop: %v", err)
	}
	if _, err := loopRT.Decide(engine.StateView{}, engine.Event{Kind: engine.EventExternal}); !errors.Is(err, ErrExecFailed) {
		t.Fatalf("expected ErrExecFailed on step limit, got %v", err)
	}
}

func TestMultiModelAndToolsetDirectives(t *testing.T) {
	src := `def on_event(state, event):
    if event["kind"] == "external":
        if len(state["active_thinks"]) > 0:
            tid = state["active_thinks"][0]["id"]
            return [{"kind": "cancel_think", "think_id": tid}, {"kind": "think", "model": "deep"}]
        return [{"kind": "think", "model": "fast"}]
    if event["kind"] == "think_done":
        return [{"kind": "act", "call_id": "c1", "toolset": "local", "tool": "run", "args": "{}"}]
    return []
`
	rt, err := New(src, 1000)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	dirs, err := rt.Decide(engine.StateView{Thinking: true, ActiveThinks: []engine.ThinkTaskView{{ID: 7, Model: "fast"}}}, engine.Event{Kind: engine.EventExternal})
	if err != nil || len(dirs) != 2 || dirs[0].Kind != engine.DirectiveCancelThink || dirs[0].ThinkID != 7 || dirs[1].Model != "deep" {
		t.Fatalf("unexpected multi-model directives: %+v err=%v", dirs, err)
	}
	dirs, err = rt.Decide(engine.StateView{}, engine.Event{Kind: engine.EventThinkDone, ThinkID: 7, Model: "fast"})
	if err != nil || len(dirs) != 1 || dirs[0].Toolset != "local" || dirs[0].Tool != "run" {
		t.Fatalf("unexpected toolset directive: %+v err=%v", dirs, err)
	}
}

type memProgramStore struct {
	src string
	ver int
}

func (m *memProgramStore) GetProgram(_ context.Context, name string) (*engine.ProgramRecord, error) {
	if m.src == "" {
		return nil, nil
	}
	return &engine.ProgramRecord{Name: name, Source: m.src, Version: m.ver}, nil
}

func (m *memProgramStore) PutProgram(_ context.Context, _, source string) (int, error) {
	m.src = source
	m.ver++
	return m.ver, nil
}

func TestToolsetGetSetAndDisable(t *testing.T) {
	ctx := context.Background()
	st := &memProgramStore{src: "def on_event(s, e): return []"}
	rt, err := New(DefaultSource, 0)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := NewToolset(rt, ToolsetOptions{Store: st})
	ts.LoadSaved(ctx)
	if rt.Source() != st.src {
		t.Fatalf("expected persisted program loaded, got %q", rt.Source())
	}
	if len(ts.ListTools()) != 2 {
		t.Fatalf("expected 2 tools, got %+v", ts.ListTools())
	}
	res, err := ts.Call(ctx, engine.ToolCall{ID: "1", Name: toolSetProgram, Arguments: json.RawMessage(`{"source":"def broken(:"}`)})
	if err != nil || !res.IsError {
		t.Fatalf("expected error on invalid script, got %+v err=%v", res, err)
	}
	res, err = ts.Call(ctx, engine.ToolCall{ID: "2", Name: toolSetProgram, Arguments: json.RawMessage(`{"source":"def on_event(s, e): return [{\"kind\":\"compact\"}]"}`)})
	if err != nil || res.IsError || st.ver != 1 {
		t.Fatalf("expected update persisted, got %+v ver=%d err=%v", res, st.ver, err)
	}

	ro := NewToolset(rt, ToolsetOptions{DisableSelfWrite: true})
	if len(ro.ListTools()) != 1 {
		t.Fatalf("expected 1 read-only tool, got %+v", ro.ListTools())
	}
}
