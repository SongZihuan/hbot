package tests_test

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBotCoreE2EUrgentThinkBackgroundHandoff(t *testing.T) {
	dir := t.TempDir()
	workMock := newMockMCPServer(t, "work", "task.event")
	slowStarted := make(chan struct{})
	var startOnce sync.Once
	releaseSlow := make(chan struct{})
	var releaseSlowOnce sync.Once
	releaseSlowFn := func() { releaseSlowOnce.Do(func() { close(releaseSlow) }) }
	slowCancelled := make(chan struct{}, 1)
	mcp.AddTool(workMock.srv, &mcp.Tool{Name: "slow_bg", Description: "slow background-capable tool"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			startOnce.Do(func() { close(slowStarted) })
			select {
			case <-releaseSlow:
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "e2e-urgent-bg-done"}}}, nil, nil
			case <-ctx.Done():
				select {
				case slowCancelled <- struct{}{}:
				default:
				}
				return nil, nil, ctx.Err()
			}
		})
	workMock.push("evt-start", "task.event", "1", "start slow bg")

	var mu sync.Mutex
	var step int
	var sawReceipt, sawUrgent, sawBGResult bool
	srv := newMockLLMServer(t, func(req chatCompletionRequest) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		last := req.Messages[len(req.Messages)-1]
		ids := extractTodoIDs(last.Content)
		step++
		var tcs []map[string]any
		for _, m := range req.Messages {
			if m.Role == "tool" && m.ToolCallID == "call-slow-bg" && strings.Contains(m.Content, `"job_id"`) && strings.Contains(m.Content, `"status":"running"`) {
				sawReceipt = true
			}
		}
		if step == 1 && strings.Contains(last.Content, "start slow bg") {
			tcs = append(tcs, toolCallParam("call-slow-bg", "work__slow_bg", `{}`))
		} else {
			if strings.Contains(last.Content, "urgent incoming") {
				sawUrgent = true
			}
			if strings.Contains(last.Content, "e2e-urgent-bg-done") {
				sawBGResult = true
			}
			tcs = append(tcs, completeTodoCalls("ack-"+strconv.Itoa(step), ids, "")...)
		}
		return chatCompletionResp("cmpl", step, "", "", tcs, nil)
	})

	stop := startBotInstance(t, botcore.Config{
		BotID:         "urgent-bg-bot",
		DataDir:       dir,
		ActionTimeout: 10 * time.Second,
		PollInterval:  20 * time.Millisecond,
		PollWaitSec:   1,
		LLM:           newTestLLMConfig(srv),
	}, botcore.WithEmbeddedMCP("work", workMock))
	// 后注册 cleanup（LIFO），保证任意失败退出时先放行 slow_bg 再停机。
	t.Cleanup(releaseSlowFn)

	select {
	case <-slowStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("work__slow_bg did not start")
	}

	workMock.push("evt-urgent", "task.event", "2", "urgent incoming")
	waitUntil(t, 2*time.Second, "immediate handoff receipt and urgent handling", func() bool {
		mu.Lock()
		ok := sawReceipt && sawUrgent
		mu.Unlock()
		return ok
	})
	mu.Lock()
	if !sawReceipt || !sawUrgent {
		mu.Unlock()
		t.Fatalf("expected immediate handoff receipt and urgent handling (receipt=%v urgent=%v)", sawReceipt, sawUrgent)
	}
	mu.Unlock()

	select {
	case <-slowCancelled:
		t.Fatal("background-capable tool should not be cancelled on urgent handoff")
	default:
	}

	releaseSlowFn()
	waitUntil(t, 3*time.Second, "background job completion result after urgent handoff", func() bool {
		mu.Lock()
		ok := sawBGResult
		mu.Unlock()
		return ok
	})
	if err := stop(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !sawBGResult {
		t.Fatal("expected background job completion result after urgent handoff")
	}
}

func TestBotCoreE2EUrgentThinkCancelUnresponsiveForegroundOnly(t *testing.T) {
	dir := t.TempDir()
	workMock := newMockMCPServer(t, "work", "task.event")
	started := make(chan struct{})
	var startOnce sync.Once
	unblock := make(chan struct{})
	var unblockOnce sync.Once
	releaseUnblock := func() { unblockOnce.Do(func() { close(unblock) }) }
	mcp.AddTool(workMock.srv, &mcp.Tool{Name: "stuck_fg", Description: "ignores cancel"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			startOnce.Do(func() { close(started) })
			// 完全忽略 ctx.Done()，验证不响应取消的工具也不会卡住主循环。
			<-unblock
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "LATE_E2E_RESULT"}}}, nil, nil
		})
	workMock.push("evt-fg", "task.event", "1", "run stuck fg")

	var mu sync.Mutex
	var step int
	var sawUncertain, sawUrgent, sawLate bool
	srv := newMockLLMServer(t, func(req chatCompletionRequest) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		last := req.Messages[len(req.Messages)-1]
		ids := extractTodoIDs(last.Content)
		step++
		var tcs []map[string]any
		for _, m := range req.Messages {
			if m.Role == "tool" && m.ToolCallID == "call-stuck" && strings.Contains(m.Content, "副作用不确定") {
				sawUncertain = true
			}
			if m.Role == "tool" && strings.Contains(m.Content, "LATE_E2E_RESULT") {
				sawLate = true
			}
		}
		if step == 1 && strings.Contains(last.Content, "run stuck fg") {
			tcs = append(tcs, toolCallParam("call-stuck", "work__stuck_fg", `{"background_timeout":"0"}`))
		} else {
			if strings.Contains(last.Content, "urgent fg interrupt") {
				sawUrgent = true
			}
			tcs = append(tcs, completeTodoCalls("ack-"+strconv.Itoa(step), ids, "")...)
		}
		return chatCompletionResp("cmpl", step, "", "", tcs, nil)
	})

	stop := startBotInstance(t, botcore.Config{
		BotID:         "urgent-fg-bot",
		DataDir:       dir,
		ActionTimeout: 10 * time.Second,
		PollInterval:  20 * time.Millisecond,
		PollWaitSec:   1,
		LLM:           newTestLLMConfig(srv),
	}, botcore.WithEmbeddedMCP("work", workMock))
	// 后注册 cleanup（LIFO），保证任意失败退出时先放行 stuck_fg 再停机。
	t.Cleanup(releaseUnblock)

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("work__stuck_fg did not start")
	}

	workMock.push("evt-urgent-fg", "task.event", "2", "urgent fg interrupt")
	waitUntil(t, 2*time.Second, "engine cancels unresponsive tool and handles urgent event", func() bool {
		mu.Lock()
		ok := sawUncertain && sawUrgent
		mu.Unlock()
		return ok
	})
	mu.Lock()
	gotEarly := sawUncertain && sawUrgent
	mu.Unlock()
	if !gotEarly {
		t.Fatal("expected engine to cancel unresponsive tool and handle urgent event while tool remained blocked")
	}
	// 先释放阻塞的 MCP 服务端 handler，再等待引擎与嵌入式 MCP 连接关闭；
	// 期间迟到结果不得泄漏进模型上下文。
	releaseUnblock()
	waitEnsureNotHappened(50*time.Millisecond, "确认迟到工具返回值未泄漏进模型上下文")
	if err := stop(); err != nil {
		t.Fatalf("Run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !sawUncertain || !sawUrgent {
		t.Fatalf("expected uncertain side effect result and urgent handling (uncertain=%v urgent=%v)", sawUncertain, sawUrgent)
	}
	if sawLate {
		t.Fatal("late tool return must not leak into model request")
	}
}
