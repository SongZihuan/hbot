package botcore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/store"
	"github.com/SongZihuan/hbot/botcore/todo"
	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestUrgentThinkPairsAllCallsAndSkipsRemainingInStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	st, err := store.Open("b-skip", dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if _, err := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T1", Title: "multi calls"}); err != nil {
		t.Fatalf("CreateTodo: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	started := make(chan struct{})
	var startOnce sync.Once
	testDone := make(chan struct{})
	var testDoneOnce sync.Once
	closeTestDone := func() { testDoneOnce.Do(func() { close(testDone) }) }

	var executedCalls []string
	var mu sync.Mutex
	var sawUrgent atomic.Bool

	mMock := newLoopMockMCPServer(t, "m", "msg")
	for _, toolName := range []string{"one", "two", "three"} {
		short := toolName
		full := "m__" + short
		mcp.AddTool(mMock.srv, &mcp.Tool{Name: short, Description: full},
			func(callCtx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
				mu.Lock()
				executedCalls = append(executedCalls, full)
				mu.Unlock()
				if short == "one" {
					startOnce.Do(func() { close(started) })
					select {
					case <-callCtx.Done():
						return nil, nil, callCtx.Err()
					case <-testDone:
						return nil, nil, context.Canceled
					}
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "unexpected"}}}, nil, nil
			})
	}

	var step atomic.Int32
	srv := newChatLLMServer(t, func(_ *http.Request, req chatReq) (int, map[string]any) {
		n := step.Add(1)
		if n == 1 {
			return 0, chatToolResp(int(n), "", []map[string]any{
				chatToolCall("c1", "m__one", `{}`),
				chatToolCall("c2", "m__two", `{}`),
				chatToolCall("c3", "m__three", `{}`),
			})
		}
		var lastUser string
		for _, m := range req.Messages {
			if m.Role == "user" {
				lastUser = m.Content
				if strings.Contains(m.Content, "urgent skip") {
					sawUrgent.Store(true)
				}
			}
		}
		var tcs []map[string]any
		for i, id := range extractTodoIDs(lastUser) {
			arg, _ := json.Marshal(map[string]string{"id": id})
			tcs = append(tcs, chatToolCall(fmt.Sprintf("ack-%d-%d", n, i), todo.ToolComplete, string(arg)))
		}
		if len(tcs) == 0 {
			return 0, chatTextResp(int(n), "none")
		}
		return 0, chatToolResp(int(n), "", tcs)
	})

	fgOnly := &botcore.ToolTimeoutPolicy{
		DefaultForeground: 5 * time.Second,
		MaxForeground:     5 * time.Second,
		DefaultBackground: 0,
		MaxBackground:     0,
	}
	stop := startInstance(t, botcore.Config{
		BotID:              "b-skip",
		DataDir:            dir,
		DefaultToolTimeout: fgOnly,
		PollInterval:       15 * time.Millisecond,
		PollWaitSec:        1,
		LLM:                newTestLLMConfig(srv),
	}, botcore.WithEmbeddedMCP("m", mMock))
	// 后注册 cleanup（LIFO），确保退出前先释放阻塞中的 m__one handler。
	t.Cleanup(closeTestDone)

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("m__one did not start")
	}
	mMock.push("e-skip", "msg", "1", "urgent skip")
	waitUntil(t, 3*time.Second, "等待突发事件立即被处理并清空待办", func() bool {
		n, ok := countPendingTodosInDB(dir)
		return sawUrgent.Load() && ok && n == 0
	})

	closeTestDone()
	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}

	mu.Lock()
	if strings.Join(executedCalls, ",") != "m__one" {
		mu.Unlock()
		t.Fatalf("expected only m__one executed, got %v", executedCalls)
	}
	mu.Unlock()

	st2, err := store.Open("b-skip", dir)
	if err != nil {
		t.Fatalf("store.Open 2: %v", err)
	}
	defer func() { _ = st2.Close() }()

	msgs, err := st2.ListActiveTimeline(ctx, 50)
	if err != nil {
		t.Fatalf("ListActiveTimeline: %v", err)
	}
	results := make(map[string]llmcontract.ToolResult)
	for _, m := range msgs {
		if m.ToolResult != nil {
			results[m.ToolResult.ToolCallID] = llmcontract.ToolResult{
				ToolCallID: m.ToolResult.ToolCallID,
				Name:       m.ToolResult.Name,
				Content:    m.ToolResult.Content,
				IsError:    m.ToolResult.IsError,
			}
		}
	}
	if !strings.Contains(results["c1"].Content, "副作用不确定") {
		t.Fatalf("expected c1 uncertain side effects, got %+v", results["c1"])
	}
	for _, id := range []string{"c2", "c3"} {
		r, ok := results[id]
		if !ok || !r.IsError || !strings.Contains(r.Content, "尚未执行") {
			t.Fatalf("expected paired skipped result for %s, got %+v", id, r)
		}
	}
}

func TestPreExistingTodosAndDuplicatesDoNotInterruptForegroundTool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	st, err := store.Open("b-no-spurious", dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if _, err := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T1", Title: "pre-existing 1"}); err != nil {
		t.Fatalf("CreateTodo T1: %v", err)
	}
	if _, err := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T2", Title: "pre-existing 2"}); err != nil {
		t.Fatalf("CreateTodo T2: %v", err)
	}
	// Cursor 留空，以便随后 MCP 轮询投递相同的 dup-1 事件触发去重分支（newly==false）。
	if _, _, err := st.EnqueueObservation(ctx, storecontract.ObservationRecord{
		EndpointID: "ext",
		EventID:    "dup-1",
		EventName:  "msg",
		Text:       "already queued",
	}); err != nil {
		t.Fatalf("EnqueueObservation dup-1: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	toolStarted := make(chan struct{})
	var startOnce sync.Once
	dupPolled := make(chan struct{})
	var dupOnce sync.Once
	var toolDoneNormal, idleEventDone atomic.Bool

	extMock := newLoopMockMCPServer(t, "ext", "msg")
	extMock.setOnPoll(func(evs []contract.EventEnvelope) {
		for _, ev := range evs {
			if ev.EventID == "dup-1" {
				dupOnce.Do(func() { close(dupPolled) })
			}
		}
	})
	mcp.AddTool(extMock.srv, &mcp.Tool{Name: "slow", Description: "slow foreground-only tool"},
		func(callCtx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			startOnce.Do(func() { close(toolStarted) })
			// 等待重复事件实际被 MCP 轮询返回后，再留出短暂窗口确认不会误触发打断。
			select {
			case <-dupPolled:
			case <-callCtx.Done():
				return nil, nil, callCtx.Err()
			}
			select {
			case <-time.After(80 * time.Millisecond):
				toolDoneNormal.Store(true)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "normal-ok"}}}, nil, nil
			case <-callCtx.Done():
				return nil, nil, callCtx.Err()
			}
		})

	var step atomic.Int32
	srv := newChatLLMServer(t, func(_ *http.Request, req chatReq) (int, map[string]any) {
		n := step.Add(1)
		if n == 1 {
			return 0, chatToolResp(int(n), "", []map[string]any{chatToolCall("norm-1", "ext__slow", `{}`)})
		}
		var lastUser string
		for _, m := range req.Messages {
			if m.Role == "user" {
				lastUser = m.Content
				if strings.Contains(m.Content, "arrived while idle") {
					idleEventDone.Store(true)
				}
			}
		}
		var tcs []map[string]any
		for i, id := range extractTodoIDs(lastUser) {
			arg, _ := json.Marshal(map[string]string{"id": id})
			tcs = append(tcs, chatToolCall(fmt.Sprintf("ack-%d-%d", n, i), todo.ToolComplete, string(arg)))
		}
		if len(tcs) == 0 {
			return 0, chatTextResp(int(n), "none")
		}
		return 0, chatToolResp(int(n), "", tcs)
	})

	fgOnly := &botcore.ToolTimeoutPolicy{
		DefaultForeground: 2 * time.Second,
		MaxForeground:     2 * time.Second,
		DefaultBackground: 0,
		MaxBackground:     0,
	}
	stop := startInstance(t, botcore.Config{
		BotID:              "b-no-spurious",
		DataDir:            dir,
		DefaultToolTimeout: fgOnly,
		PollInterval:       15 * time.Millisecond,
		PollWaitSec:        1,
		LLM:                newTestLLMConfig(srv),
	}, botcore.WithEmbeddedMCP("ext", extMock))

	select {
	case <-toolStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("ext__slow did not start")
	}
	// 发送重复事件（newly==false），不得打断前台工具。
	extMock.push("dup-1", "msg", "1", "already queued")
	waitUntil(t, 3*time.Second, "等待前台工具在重复事件到达后正常完成", toolDoneNormal.Load)

	// 等待进入空闲后推送新事件，应照常在下一轮处理。
	waitUntil(t, 3*time.Second, "等待预存待办清空进入空闲", func() bool {
		n, ok := countPendingTodosInDB(dir)
		return ok && n == 0
	})
	extMock.push("idle-1", "msg", "2", "arrived while idle")
	waitUntil(t, 3*time.Second, "等待空闲期间新事件被正常处理", func() bool {
		n, ok := countPendingTodosInDB(dir)
		return idleEventDone.Load() && ok && n == 0
	})

	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}

	st2, err := store.Open("b-no-spurious", dir)
	if err != nil {
		t.Fatalf("store.Open 2: %v", err)
	}
	defer func() { _ = st2.Close() }()

	msgs, err := st2.ListActiveTimeline(ctx, 50)
	if err != nil {
		t.Fatalf("ListActiveTimeline: %v", err)
	}
	var normRes storecontract.TimelineToolResult
	for _, m := range msgs {
		if m.ToolResult != nil && m.ToolResult.ToolCallID == "norm-1" {
			normRes = *m.ToolResult
		}
	}
	if normRes.IsError || normRes.Content != "normal-ok" {
		t.Fatalf("expected normal-ok result, got %+v", normRes)
	}
}
