package tests_test

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type e2eLLMServer struct {
	srv            *httptest.Server
	mu             sync.Mutex
	seenHistory    []string
	sawAgentsMD    bool
	sawDynamicTool bool
	calledStep     int
	sawCrossEp     bool
}

func newE2ELLMServer(t *testing.T) *e2eLLMServer {
	t.Helper()
	m := &e2eLLMServer{}
	m.srv = newMockLLMServer(t, func(req chatCompletionRequest) map[string]any {
		m.mu.Lock()
		defer m.mu.Unlock()

		for _, tool := range req.Tools {
			if tool.Function.Name == "im__status" {
				m.sawDynamicTool = true
			}
		}

		var resp map[string]any
		if len(req.Messages) > 0 {
			for _, msg := range req.Messages {
				if msg.Role == "system" && strings.Contains(msg.Content, "PINNED_AGENTS_RULE") {
					m.sawAgentsMD = true
				}
			}
			last := req.Messages[len(req.Messages)-1]
			if last.Role == "user" {
				m.seenHistory = append(m.seenHistory, last.Content)
				ids := extractTodoIDs(last.Content)
				m.calledStep++
				switch m.calledStep {
				case 1:
					tcs := []map[string]any{
						toolCallParam("t1", "im__send_message", `{"text":"hello back"}`),
						toolCallParam("mem1", "memory__write", `{"name":"log.md","content":"remembered"}`),
					}
					tcs = append(tcs, completeTodoCalls("c", ids, "done")...)
					resp = chatCompletionResp("chatcmpl-1", 1, "", "", tcs, map[string]any{"prompt_tokens": 6, "completion_tokens": 6, "total_tokens": 12})
				default:
					if strings.Contains(last.Content, "do you remember im?") {
						for _, msg := range req.Messages {
							if strings.Contains(msg.Content, "hello back") {
								m.sawCrossEp = true
							}
						}
					}
					tcs := completeTodoCalls("m-"+strconv.Itoa(m.calledStep), ids, "done")
					resp = chatCompletionResp("chatcmpl-ack", m.calledStep, "", "", tcs, map[string]any{"prompt_tokens": 5, "completion_tokens": 5, "total_tokens": 10})
				}
			}
		}
		if resp == nil {
			resp = chatCompletionResp("chatcmpl-done", 3, "done", "", nil, map[string]any{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5})
		}
		return resp
	})
	return m
}

func TestBotCoreE2ESingleMindMemoryTodoAndRestart(t *testing.T) {
	dir := t.TempDir()
	memDir := filepath.Join(dir, "memory")
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		t.Fatalf("mkdir memory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "AGENTS.md"), []byte("PINNED_AGENTS_RULE"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	imMock := newMockMCPServer(t, "im", "msg.received")
	workMock := newMockMCPServer(t, "work", "task.updated")
	imMock.push("evt-1", "msg.received", "1", "first ping")

	model := newE2ELLMServer(t)
	llmCfg := newTestLLMConfig(model.srv)

	stop1 := startBotInstance(t, botcore.Config{
		BotID:        "test-bot",
		DataDir:      dir,
		SystemPrompt: "test",
		PollInterval: 30 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          llmCfg,
	},
		botcore.WithEmbeddedMCP("im", imMock),
		botcore.WithEmbeddedMCP("work", workMock),
	)

	waitUntil(t, 3*time.Second, "im reply 'hello back'", func() bool {
		return len(imMock.replies()) == 1
	})
	if got := imMock.replies(); len(got) != 1 || got[0] != "hello back" {
		t.Fatalf("expected reply 'hello back', got %v", got)
	}
	// 等待 evt-1 对应的 T1 落盘为 done，确保同一批串行工具调用中的 memory__write 与 todo__complete 已完成，
	// 避免随后推送 evt-dyn 时触发突发思考跳过前序工具。
	waitTodoDone(t, dir, "im", "evt-1", 3*time.Second)

	// 动态注册工具后，等待 MCP tools/list 刷新完成，再通过真实 MCP 事件触发下次思考，黑盒验证新工具出现在模型请求 tools 中。
	toolsListBefore := imMock.toolsListCount()
	mcp.AddTool(imMock.srv, &mcp.Tool{Name: "status", Description: "status"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})
	waitUntil(t, 3*time.Second, "im tools/list refreshed after dynamic tool registration", func() bool {
		return imMock.toolsListCount() > toolsListBefore
	})
	imMock.push("evt-dyn", "msg.received", "2", "check tools")
	waitUntil(t, 3*time.Second, "dynamically added tool im__status in LLM request tools", func() bool {
		model.mu.Lock()
		sawDyn := model.sawDynamicTool
		n := len(model.seenHistory)
		model.mu.Unlock()
		return sawDyn && n >= 2
	})
	model.mu.Lock()
	sawDyn := model.sawDynamicTool
	model.mu.Unlock()
	if !sawDyn {
		t.Fatal("expected dynamically added tool im__status in LLM request tools")
	}
	// 等待 evt-dyn 对应的 T2 实际落盘为 done 后再取消第一次运行，
	// 避免重启后 T2 仍为 pending 被再次投递并提前占满历史记录数。
	waitTodoDone(t, dir, "im", "evt-dyn", 3*time.Second)

	if err := stop1(); err != nil {
		t.Fatalf("inst1.Run: %v", err)
	}

	// 验证 memory/log.md 已落盘。
	if raw, err := os.ReadFile(filepath.Join(memDir, "log.md")); err != nil || string(raw) != "remembered" {
		t.Fatalf("expected memory/log.md='remembered', got %q err=%v", string(raw), err)
	}

	// 在同一 DataDir 上重启实例；经真实 MCP 通道重放 evt-1（新游标，去重），并从另一个端点推送 evt-2。
	imMock.push("evt-1", "msg.received", "3", "first ping")
	workMock.push("evt-2", "task.updated", "1", "do you remember im?")
	stop2 := startBotInstance(t, botcore.Config{
		BotID:        "test-bot",
		DataDir:      dir,
		SystemPrompt: "test",
		PollInterval: 30 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          llmCfg,
	},
		botcore.WithEmbeddedMCP("im", imMock),
		botcore.WithEmbeddedMCP("work", workMock),
	)

	var sawWorkEvent bool
	waitUntil(t, 3*time.Second, "'do you remember im?' in seenHistory", func() bool {
		model.mu.Lock()
		defer model.mu.Unlock()
		for _, h := range model.seenHistory {
			if strings.Contains(h, "do you remember im?") {
				sawWorkEvent = true
				return true
			}
		}
		return false
	})
	if err := stop2(); err != nil {
		t.Fatalf("inst2.Run: %v", err)
	}
	if !sawWorkEvent {
		model.mu.Lock()
		hist := append([]string(nil), model.seenHistory...)
		model.mu.Unlock()
		t.Fatalf("timed out waiting for 'do you remember im?' in seenHistory, got %v", hist)
	}

	model.mu.Lock()
	defer model.mu.Unlock()
	if !model.sawAgentsMD {
		t.Fatal("expected AGENTS.md pinned into system prompt")
	}
	if !model.sawCrossEp {
		t.Fatalf("expected single-mind timeline continuity across endpoints (im -> work), history=%v", model.seenHistory)
	}
	if len(model.seenHistory) != 3 ||
		!strings.Contains(model.seenHistory[0], "first ping") ||
		!strings.Contains(model.seenHistory[1], "check tools") ||
		!strings.Contains(model.seenHistory[2], "do you remember im?") {
		t.Fatalf("unexpected seenHistory: %v", model.seenHistory)
	}
}

func TestBotCoreE2EBackgroundJobAndRestartRecovery(t *testing.T) {
	dir := t.TempDir()
	workMock := newMockMCPServer(t, "work", "task.start")
	releaseSlow := make(chan struct{})
	var releaseSlowOnce sync.Once
	releaseSlowFn := func() { releaseSlowOnce.Do(func() { close(releaseSlow) }) }
	mcp.AddTool(workMock.srv, &mcp.Tool{Name: "slow_job", Description: "slow task"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			select {
			case <-releaseSlow:
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "e2e-bg-result"}}}, nil, nil
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		})
	hangStarted := make(chan struct{})
	var hangStartOnce sync.Once
	blockForever := make(chan struct{})
	var closeBlockOnce sync.Once
	releaseBlockFn := func() { closeBlockOnce.Do(func() { close(blockForever) }) }
	mcp.AddTool(workMock.srv, &mcp.Tool{Name: "hang_job", Description: "hanging task"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			hangStartOnce.Do(func() { close(hangStarted) })
			select {
			case <-blockForever:
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "never"}}}, nil, nil
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		})
	workMock.push("evt-bg", "task.start", "1", "run slow job")

	var mu sync.Mutex
	var step int
	var sawBGResult bool
	var hangRequested bool
	var interruptedCount int
	srv := newMockLLMServer(t, func(req chatCompletionRequest) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		last := req.Messages[len(req.Messages)-1]
		ids := extractTodoIDs(last.Content)
		step++
		var tcs []map[string]any
		if strings.Contains(last.Content, "run slow job") {
			tcs = append(tcs, toolCallParam("call-slow", "work__slow_job", `{}`))
		}
		if strings.Contains(last.Content, "run hang job") && !hangRequested {
			hangRequested = true
			tcs = append(tcs, toolCallParam("call-hang", "work__hang_job", `{"foreground_timeout":"0"}`))
		}
		if strings.Contains(last.Content, "e2e-bg-result") {
			sawBGResult = true
		}
		if strings.Contains(last.Content, "interrupted") && strings.Contains(last.Content, "副作用不确定") {
			interruptedCount++
		}
		tcs = append(tcs, completeTodoCalls("ack-"+strconv.Itoa(step), ids, "")...)
		return chatCompletionResp("cmpl", step, "", "", tcs, nil)
	})

	cfg := botcore.Config{
		BotID:         "bg-bot",
		DataDir:       dir,
		ActionTimeout: 40 * time.Millisecond,
		PollInterval:  30 * time.Millisecond,
		PollWaitSec:   1,
		LLM:           newTestLLMConfig(srv),
	}

	// 第 1 次运行：触发前台超时转后台，完成后唤醒主循环并消费结果。
	stop1 := startBotInstance(t, cfg, botcore.WithEmbeddedMCP("work", workMock))
	// 后注册 cleanup（LIFO），保证任意失败退出时先解除阻塞的 MCP handler 再停机。
	t.Cleanup(releaseSlowFn)
	t.Cleanup(releaseBlockFn)

	waitJobStatus(t, dir, "work__slow_job", "running", 3*time.Second)
	releaseSlowFn()
	waitUntil(t, 3*time.Second, "background completion result delivered as todo in E2E", func() bool {
		mu.Lock()
		ok := sawBGResult
		mu.Unlock()
		return ok
	})

	// 同一运行中启动一个 fg=0 后台阻塞任务，在运行期间直接退出，真实留下 running 状态记录。
	workMock.push("evt-hang", "task.start", "2", "run hang job")
	select {
	case <-hangStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("expected work__hang_job started in background")
	}
	if err := stop1(); err != nil {
		t.Fatalf("Run 1: %v", err)
	}

	// 第 2 次启动：必须恢复 1 条「已中断（副作用不确定）」事件；第 3 次启动不得重复。
	for run := 2; run <= 3; run++ {
		stopN := startBotInstance(t, cfg, botcore.WithEmbeddedMCP("work", workMock))
		waitUntil(t, 2*time.Second, "interrupted event recovered after restart", func() bool {
			mu.Lock()
			c := interruptedCount
			mu.Unlock()
			return c >= 1
		})
		waitEnsureNotHappened(120*time.Millisecond, "确认重启后不会产生重复的 interrupted 事件")
		if err := stopN(); err != nil {
			t.Fatalf("Run %d: %v", run, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if interruptedCount != 1 {
		t.Fatalf("expected exactly 1 interrupted event across restarts, got %d", interruptedCount)
	}
}
