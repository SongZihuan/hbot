package botcore_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/cron"
	"github.com/SongZihuan/hbot/botcore/store"
	"github.com/SongZihuan/hbot/botcore/todo"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"
)

// 验证：队列不空时持续唤醒直到办完/放弃/推迟；队列清空后阻塞不重复调用模型；后台事件能再次唤醒。
func TestSyncLoopKeepsWakingBlocksWhenEmptyAndWakesOnEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	st, err := store.Open("b-loop", dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if _, err := st.WriteMemory(ctx, "AGENTS.md", "Always verify facts."); err != nil {
		t.Fatalf("WriteMemory: %v", err)
	}
	t1, _ := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T1", Title: "complete me"})
	t2, _ := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T2", Title: "abandon me"})
	t3, _ := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T3", Title: "defer me"})
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	var calls atomic.Int32
	var sawMemSnap atomic.Bool
	var sawWokenEvent atomic.Bool

	srv := newChatLLMServer(t, func(_ *http.Request, req chatReq) (int, map[string]any) {
		for _, m := range req.Messages {
			if m.Role == "system" && strings.Contains(m.Content, "Always verify facts.") {
				sawMemSnap.Store(true)
			}
		}
		n := calls.Add(1)
		switch n {
		case 1:
			// 纯文本输出不会移出队列，主循环必须继续唤醒。
			return 0, chatTextResp(int(n), "thinking without resolving")
		case 2:
			// 只读 todo__list 也不会移出队列。
			return 0, chatToolResp(int(n), "", []map[string]any{chatToolCall("l1", todo.ToolList, `{}`)})
		case 3:
			// 分别通过三种结局清空 T1、T2、T3。
			return 0, chatToolResp(int(n), "", []map[string]any{
				chatToolCall("r1", todo.ToolComplete, `{"id":"`+t1.ID+`","notes":"ok"}`),
				chatToolCall("r2", todo.ToolAbandon, `{"id":"`+t2.ID+`","reason":"nope"}`),
				chatToolCall("r3", todo.ToolDefer, `{"id":"`+t3.ID+`","after":"30m","reason":"later"}`),
			})
		default:
			for _, msg := range req.Messages {
				if msg.Role == "user" && strings.Contains(msg.Content, "wake-after-sleep") {
					sawWokenEvent.Store(true)
					var tcs []map[string]any
					for i, id := range extractTodoIDs(msg.Content) {
						arg, _ := json.Marshal(map[string]string{"id": id})
						tcs = append(tcs, chatToolCall(fmt.Sprintf("r4-%d", i), todo.ToolComplete, string(arg)))
					}
					return 0, chatToolResp(int(n), "", tcs)
				}
			}
			return 0, chatTextResp(int(n), "unexpected")
		}
	})

	imMock := newLoopMockMCPServer(t, "im", "msg")
	stop := startInstance(t, botcore.Config{
		BotID:        "b-loop",
		DataDir:      dir,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	}, botcore.WithEmbeddedMCP("im", imMock))

	waitUntil(t, 3*time.Second, "等待前三轮模型调用清空待办队列", func() bool {
		n, ok := countPendingTodosInDB(dir)
		return ok && n == 0 && calls.Load() >= 3
	})
	waitQuiet(150*time.Millisecond, "确认队列清空后空闲不重复调用模型")
	if got := calls.Load(); got != 3 {
		t.Fatalf("expected idle loop blocked without calling model again: got %d calls, want 3", got)
	}

	// 后台投递新事件，主循环应被立即唤醒。
	imMock.push("e-wake", "msg", "1", "wake-after-sleep")
	waitUntil(t, 3*time.Second, "等待新事件唤醒并完成待办", func() bool {
		n, ok := countPendingTodosInDB(dir)
		return sawWokenEvent.Load() && calls.Load() >= 4 && ok && n == 0
	})

	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if !sawMemSnap.Load() {
		t.Fatal("expected AGENTS.md snapshot injected")
	}

	st2, err := store.Open("b-loop", dir)
	if err != nil {
		t.Fatalf("store.Open 2: %v", err)
	}
	defer func() { _ = st2.Close() }()

	crons, err := st2.ListCrons(ctx, storecontract.CronPending)
	if err != nil || len(crons) != 1 || crons[0].ID != cron.DeferCronID(t3.ID) || crons[0].TodoID != t3.ID {
		t.Fatalf("expected deferred cron entry for %s, got %+v err=%v", t3.ID, crons, err)
	}
	if g, _ := st2.GetTodo(ctx, "T1"); g.Status != storecontract.TodoDone {
		t.Fatalf("expected T1 done, got %+v", g)
	}
	if g, _ := st2.GetTodo(ctx, "T2"); g.Status != storecontract.TodoAbandoned {
		t.Fatalf("expected T2 abandoned, got %+v", g)
	}
	if g, _ := st2.GetTodo(ctx, "T3"); g.Status != storecontract.TodoDeferred {
		t.Fatalf("expected T3 deferred, got %+v", g)
	}
}

// 验证：同一步内的工具严格按序串行执行，且结果按 tool_call_id 顺序配对落盘。
func TestSyncLoopExecutesToolsSeriallyInOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	st, err := store.Open("b-serial", dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if _, err := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T1", Title: "serial"}); err != nil {
		t.Fatalf("CreateTodo: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	var mu sync.Mutex
	var events []string
	var inFlight atomic.Int32
	var sawOverlap atomic.Bool

	opMock := newLoopMockMCPServer(t, "op", "")
	for _, stepName := range []string{"step1", "step2", "step3"} {
		name := "op__" + stepName
		mcp.AddTool(opMock.srv, &mcp.Tool{Name: stepName, Description: name},
			func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
				if inFlight.Add(1) > 1 {
					sawOverlap.Store(true)
				}
				mu.Lock()
				events = append(events, "start:"+name)
				mu.Unlock()
				time.Sleep(15 * time.Millisecond)
				mu.Lock()
				events = append(events, "end:"+name)
				mu.Unlock()
				inFlight.Add(-1)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok:" + name}}}, nil, nil
			})
	}

	srv := newChatLLMServer(t, func(_ *http.Request, _ chatReq) (int, map[string]any) {
		return 0, chatToolResp(1, "", []map[string]any{
			chatToolCall("c1", "op__step1", `{}`),
			chatToolCall("c2", "op__step2", `{}`),
			chatToolCall("c3", "op__step3", `{}`),
			chatToolCall("c4", todo.ToolComplete, `{"id":"T1"}`),
		})
	})

	stop := startInstance(t, botcore.Config{
		BotID:        "b-serial",
		DataDir:      dir,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	}, botcore.WithEmbeddedMCP("op", opMock))

	waitUntil(t, 3*time.Second, "等待 T1 完成且 6 条时间线消息全部落盘", func() bool {
		status, okStatus := todoStatusInDB(dir, "T1")
		rows, okRows := countTimelineRowsInDB(dir)
		return okStatus && status == storecontract.TodoDone && okRows && rows == 6
	})
	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}

	if sawOverlap.Load() {
		t.Fatalf("tools executed concurrently: %v", events)
	}
	want := []string{
		"start:op__step1", "end:op__step1",
		"start:op__step2", "end:op__step2",
		"start:op__step3", "end:op__step3",
	}
	if strings.Join(events, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected tool execution order: got %v want %v", events, want)
	}

	st2, err := store.Open("b-serial", dir)
	if err != nil {
		t.Fatalf("store.Open 2: %v", err)
	}
	defer func() { _ = st2.Close() }()

	msgs, err := st2.ListActiveTimeline(ctx, 20)
	if err != nil {
		t.Fatalf("ListActiveTimeline: %v", err)
	}
	if len(msgs) != 6 || msgs[0].Role != "user" || !strings.Contains(msgs[0].Content, "id=T1") || msgs[1].Role != "assistant" {
		t.Fatalf("expected pending todo snapshot + 1 assistant + 4 tool results, got %+v", msgs)
	}
	for i, wantID := range []string{"c1", "c2", "c3", "c4"} {
		tr := msgs[i+2].ToolResult
		if tr == nil || tr.ToolCallID != wantID {
			t.Fatalf("tool result %d mismatch: got %+v want %s", i, tr, wantID)
		}
	}
}

// 验证：思考期间新到的待办不会丢失，并会在后续思考中被处理。
func TestSyncLoopRetainsTodosArrivingDuringThink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	st, err := store.Open("b-during", dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if _, err := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T1", Title: "first"}); err != nil {
		t.Fatalf("CreateTodo: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	think1Entered := make(chan struct{})
	releaseThink1 := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseThink1) }) }

	var sawSecond atomic.Bool
	var calls atomic.Int32

	srv := newChatLLMServer(t, func(r *http.Request, req chatReq) (int, map[string]any) {
		n := calls.Add(1)
		if n == 1 {
			close(think1Entered)
			select {
			case <-releaseThink1:
			case <-r.Context().Done():
				return 0, chatTextResp(int(n), "cancelled")
			}
			return 0, chatToolResp(int(n), "", []map[string]any{chatToolCall("c1", todo.ToolComplete, `{"id":"T1"}`)})
		}
		for _, m := range req.Messages {
			if m.Role == "user" && strings.Contains(m.Content, "during-think-event") {
				sawSecond.Store(true)
				var tcs []map[string]any
				for i, id := range extractTodoIDs(m.Content) {
					arg, _ := json.Marshal(map[string]string{"id": id})
					tcs = append(tcs, chatToolCall(fmt.Sprintf("c2-%d", i), todo.ToolComplete, string(arg)))
				}
				return 0, chatToolResp(int(n), "", tcs)
			}
		}
		return 0, chatTextResp(int(n), "missing event")
	})

	imMock := newLoopMockMCPServer(t, "im", "msg")
	stop := startInstance(t, botcore.Config{
		BotID:        "b-during",
		DataDir:      dir,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	}, botcore.WithEmbeddedMCP("im", imMock))
	// 后注册 cleanup（LIFO），保证退出时先放行阻塞中的第一轮思考请求再停机。
	t.Cleanup(release)

	select {
	case <-think1Entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first think did not start")
	}
	imMock.push("e-mid", "msg", "1", "during-think-event")
	waitUntil(t, 3*time.Second, "等待思考期间到达的新待办写入 state.db", func() bool {
		n, ok := countTodosInDB(dir)
		return ok && n == 2
	})
	release()

	waitUntil(t, 3*time.Second, "等待第二轮思考消费思考期间到达的待办", func() bool {
		n, ok := countPendingTodosInDB(dir)
		return sawSecond.Load() && calls.Load() >= 2 && ok && n == 0
	})
	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

// 验证：启动时恢复全部持久化待办（>50 条）；加载失败直接报错不静默忽略。
func TestSyncLoopRecoversAllTodosAndFailsOnStartupLoadError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	st, err := store.Open("b-65", dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	for i := 1; i <= 65; i++ {
		if _, err := st.CreateTodo(ctx, storecontract.TodoCreateInput{
			ID:    fmt.Sprintf("T%d", i),
			Title: fmt.Sprintf("item-%d", i),
		}); err != nil {
			t.Fatalf("CreateTodo %d: %v", i, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	var calls atomic.Int32
	srv := newChatLLMServer(t, func(_ *http.Request, req chatReq) (int, map[string]any) {
		n := calls.Add(1)
		var lastUser string
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "user" {
				lastUser = req.Messages[i].Content
				break
			}
		}
		var tcs []map[string]any
		for i, id := range extractTodoIDs(lastUser) {
			arg, _ := json.Marshal(map[string]string{"id": id})
			tcs = append(tcs, chatToolCall(fmt.Sprintf("done-%d-%d", n, i), todo.ToolComplete, string(arg)))
		}
		if len(tcs) == 0 {
			return 0, chatTextResp(int(n), "none")
		}
		return 0, chatToolResp(int(n), "", tcs)
	})

	stop := startInstance(t, botcore.Config{
		BotID:        "b-65",
		DataDir:      dir,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	})

	waitUntil(t, 5*time.Second, "等待全部 65 条持久化待办恢复并完成", func() bool {
		n, ok := countPendingTodosInDB(dir)
		return ok && n == 0
	})
	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}

	st2, err := store.Open("b-65", dir)
	if err != nil {
		t.Fatalf("store.Open 2: %v", err)
	}
	defer func() { _ = st2.Close() }()
	doneItems, err := st2.ListTodos(ctx, storecontract.TodoDone)
	if err != nil || len(doneItems) != 65 {
		t.Fatalf("expected 65 done todos, got %d err=%v", len(doneItems), err)
	}
	pendingItems, err := st2.ListTodos(ctx, storecontract.TodoPending)
	if err != nil || len(pendingItems) != 0 {
		t.Fatalf("expected 0 pending todos, got %d err=%v", len(pendingItems), err)
	}

	// 启动加载失败必须直接返回错误，不能静默忽略积压。
	dirFail := t.TempDir()
	stFail, err := store.Open("b-fail", dirFail)
	if err != nil {
		t.Fatalf("store.Open fail: %v", err)
	}
	if err := stFail.Close(); err != nil {
		t.Fatalf("stFail.Close: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dirFail, "state.db"))
	if err != nil {
		t.Fatalf("sql.Open fail db: %v", err)
	}
	// 保留索引所需列但删去业务列：让 initSchema 通过，并在启动期 load pending todos 时稳定失败。
	if _, err := db.Exec(`DROP TABLE todos; CREATE TABLE todos (seq INTEGER, source TEXT, event_id TEXT, status TEXT)`); err != nil {
		_ = db.Close()
		t.Fatalf("corrupt todos table: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

	instFail, err := botcore.New(botcore.Config{
		BotID:        "b-fail",
		DataDir:      dirFail,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	})
	if err != nil {
		t.Fatalf("botcore.New fail: %v", err)
	}
	if err := instFail.Serve(ctx); err == nil || !strings.Contains(err.Error(), "load pending todos") {
		t.Fatalf("expected startup load error, got %v", err)
	}
	select {
	case <-instFail.Ready():
		t.Fatal("Ready must remain open when startup fails")
	default:
	}
}

// 验证：思考失败时保留待办并退避重试，恢复后仍能正常处理。
func TestSyncLoopRetriesAfterThinkFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	st, err := store.Open("b-retry", dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if _, err := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T1", Title: "survive error"}); err != nil {
		t.Fatalf("CreateTodo: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	var calls atomic.Int32
	srv := newChatLLMServer(t, func(_ *http.Request, _ chatReq) (int, map[string]any) {
		n := calls.Add(1)
		if n <= 2 {
			// 返回 400 避免 openai-go SDK 内部自动重试 5xx，确保验证主循环自身的退避重试与待办保留。
			return http.StatusBadRequest, map[string]any{
				"error": map[string]any{"message": "temporary outage", "type": "invalid_request_error"},
			}
		}
		return 0, chatToolResp(int(n), "", []map[string]any{chatToolCall("c1", todo.ToolComplete, `{"id":"T1"}`)})
	})

	stop := startInstance(t, botcore.Config{
		BotID:        "b-retry",
		DataDir:      dir,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	})

	waitUntil(t, 10*time.Second, "等待主循环退避重试并完成 T1", func() bool {
		status, ok := todoStatusInDB(dir, "T1")
		return ok && status == storecontract.TodoDone
	})
	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 3 think attempts, got %d", calls.Load())
	}

	st2, err := store.Open("b-retry", dir)
	if err != nil {
		t.Fatalf("store.Open 2: %v", err)
	}
	defer func() { _ = st2.Close() }()
	if g, err := st2.GetTodo(ctx, "T1"); err != nil || g.Status != storecontract.TodoDone {
		t.Fatalf("expected T1 done, got %+v err=%v", g, err)
	}
}

func TestTodoCompleteAndAbandonCancelLinkedCronsOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	st, err := store.Open("b-cron-link", dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	tDone, err := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T1", Title: "done task"})
	if err != nil {
		t.Fatalf("CreateTodo T1: %v", err)
	}
	tAbandon, err := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T2", Title: "abandon task"})
	if err != nil {
		t.Fatalf("CreateTodo T2: %v", err)
	}
	future := time.Now().UTC().Add(time.Hour)
	if _, err := st.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "defer-todo-T1", FireAt: future, Reason: "defer T1", TodoID: tDone.ID}); err != nil {
		t.Fatalf("ScheduleCron T1: %v", err)
	}
	if _, err := st.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "linked-T2", FireAt: future, Reason: "linked T2", TodoID: tAbandon.ID}); err != nil {
		t.Fatalf("ScheduleCron T2: %v", err)
	}
	if _, err := st.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "independent", FireAt: future, Reason: "keep me"}); err != nil {
		t.Fatalf("ScheduleCron independent: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	srv := newChatLLMServer(t, func(_ *http.Request, _ chatReq) (int, map[string]any) {
		return 0, chatToolResp(1, "", []map[string]any{
			chatToolCall("c1", todo.ToolComplete, `{"id":"T1"}`),
			chatToolCall("c2", todo.ToolAbandon, `{"id":"T2","reason":"no longer needed"}`),
		})
	})

	stop := startInstance(t, botcore.Config{
		BotID:        "b-cron-link",
		DataDir:      dir,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	})

	waitUntil(t, 3*time.Second, "等待 T1 完成、T2 放弃并写入时间线", func() bool {
		pending, okPending := countPendingTodosInDB(dir)
		rows, okRows := countTimelineRowsInDB(dir)
		return okPending && pending == 0 && okRows && rows >= 4
	})
	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}

	st2, err := store.Open("b-cron-link", dir)
	if err != nil {
		t.Fatalf("store.Open 2: %v", err)
	}
	defer func() { _ = st2.Close() }()
	pending, err := st2.ListCrons(ctx, storecontract.CronPending)
	if err != nil || len(pending) != 1 || pending[0].ID != "independent" {
		t.Fatalf("expected only independent cron pending, got %+v err=%v", pending, err)
	}
}
