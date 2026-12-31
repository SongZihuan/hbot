package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role       string `json:"role"`
				Content    string `json:"content"`
				ToolCallID string `json:"tool_call_id"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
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
			tcs = append(tcs, map[string]any{
				"id": "call-slow-bg", "type": "function",
				"function": map[string]any{"name": "work__slow_bg", "arguments": `{}`},
			})
		} else {
			if strings.Contains(last.Content, "urgent incoming") {
				sawUrgent = true
			}
			if strings.Contains(last.Content, "e2e-urgent-bg-done") {
				sawBGResult = true
			}
			for i, id := range ids {
				arg, _ := json.Marshal(map[string]string{"id": id})
				tcs = append(tcs, map[string]any{
					"id": "ack-" + strconv.Itoa(step) + "-" + strconv.Itoa(i), "type": "function",
					"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
				})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cmpl", "object": "chat.completion", "created": step, "model": "test-model",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{"role": "assistant", "content": "", "tool_calls": tcs},
			}},
			"usage": map[string]any{"prompt_tokens": 2, "completion_tokens": 2, "total_tokens": 4},
		})
	}))
	defer srv.Close()

	cfg := botcore.Config{
		BotID:         "urgent-bg-bot",
		DataDir:       dir,
		ActionTimeout: 10 * time.Second,
		PollInterval:  20 * time.Millisecond,
		PollWaitSec:   1,
		LLM: botcore.LLMConfig{
			Provider: "openai", Model: "test-model", BaseURL: srv.URL,
			WireMode: "chat_completions", HTTPClient: srv.Client(),
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	inst, err := botcore.New(cfg, botcore.WithEmbeddedMCP("work", workMock))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- inst.Run(ctx) }()

	select {
	case <-slowStarted:
	case <-time.After(3 * time.Second):
		cancel()
		if err := <-errCh; err != nil {
			t.Errorf("Run: %v", err)
		}
		_ = inst.Close()
		t.Fatal("work__slow_bg did not start")
	}

	workMock.push("evt-urgent", "task.event", "2", "urgent incoming")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := sawReceipt && sawUrgent
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	if !sawReceipt || !sawUrgent {
		mu.Unlock()
		close(releaseSlow)
		cancel()
		if err := <-errCh; err != nil {
			t.Errorf("Run: %v", err)
		}
		_ = inst.Close()
		t.Fatalf("expected immediate handoff receipt and urgent handling (receipt=%v urgent=%v)", sawReceipt, sawUrgent)
	}
	mu.Unlock()

	select {
	case <-slowCancelled:
		close(releaseSlow)
		cancel()
		if err := <-errCh; err != nil {
			t.Errorf("Run: %v", err)
		}
		_ = inst.Close()
		t.Fatal("background-capable tool should not be cancelled on urgent handoff")
	default:
	}

	close(releaseSlow)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := sawBGResult
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("Close: %v", err)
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
	defer releaseUnblock()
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role       string `json:"role"`
				Content    string `json:"content"`
				ToolCallID string `json:"tool_call_id"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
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
			tcs = append(tcs, map[string]any{
				"id": "call-stuck", "type": "function",
				"function": map[string]any{"name": "work__stuck_fg", "arguments": `{"background_timeout":"0"}`},
			})
		} else {
			if strings.Contains(last.Content, "urgent fg interrupt") {
				sawUrgent = true
			}
			for i, id := range ids {
				arg, _ := json.Marshal(map[string]string{"id": id})
				tcs = append(tcs, map[string]any{
					"id": "ack-" + strconv.Itoa(step) + "-" + strconv.Itoa(i), "type": "function",
					"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
				})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cmpl", "object": "chat.completion", "created": step, "model": "test-model",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{"role": "assistant", "content": "", "tool_calls": tcs},
			}},
			"usage": map[string]any{"prompt_tokens": 2, "completion_tokens": 2, "total_tokens": 4},
		})
	}))
	defer srv.Close()

	cfg := botcore.Config{
		BotID:         "urgent-fg-bot",
		DataDir:       dir,
		ActionTimeout: 10 * time.Second,
		PollInterval:  20 * time.Millisecond,
		PollWaitSec:   1,
		LLM: botcore.LLMConfig{
			Provider: "openai", Model: "test-model", BaseURL: srv.URL,
			WireMode: "chat_completions", HTTPClient: srv.Client(),
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	inst, err := botcore.New(cfg, botcore.WithEmbeddedMCP("work", workMock))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- inst.Run(ctx) }()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		cancel()
		if err := <-errCh; err != nil {
			t.Errorf("Run: %v", err)
		}
		_ = inst.Close()
		t.Fatal("work__stuck_fg did not start")
	}

	workMock.push("evt-urgent-fg", "task.event", "2", "urgent fg interrupt")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := sawUncertain && sawUrgent
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	gotEarly := sawUncertain && sawUrgent
	mu.Unlock()
	if !gotEarly {
		releaseUnblock()
		cancel()
		if err := <-errCh; err != nil {
			t.Errorf("Run: %v", err)
		}
		_ = inst.Close()
		t.Fatal("expected engine to cancel unresponsive tool and handle urgent event while tool remained blocked")
	}
	// 先释放阻塞的 MCP 服务端 handler，再等待引擎与嵌入式 MCP 连接关闭；
	// 期间迟到结果不得泄漏进模型上下文。
	releaseUnblock()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("Close: %v", err)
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

func TestBotCoreE2EIdleEventRunsNormally(t *testing.T) {
	dir := t.TempDir()
	workMock := newMockMCPServer(t, "work", "task.event")
	mcp.AddTool(workMock.srv, &mcp.Tool{Name: "fast_op", Description: "normal fast tool"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			time.Sleep(50 * time.Millisecond)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "idle-normal-ok"}}}, nil, nil
		})

	var mu sync.Mutex
	var step int
	var sawNormalResult bool
	var sawUrgentMarker bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role       string `json:"role"`
				Content    string `json:"content"`
				ToolCallID string `json:"tool_call_id"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		last := req.Messages[len(req.Messages)-1]
		ids := extractTodoIDs(last.Content)
		step++
		var tcs []map[string]any
		for _, m := range req.Messages {
			if m.Role == "tool" && m.ToolCallID == "call-fast" {
				if strings.Contains(m.Content, "idle-normal-ok") {
					sawNormalResult = true
				}
				if strings.Contains(m.Content, "突发思考") {
					sawUrgentMarker = true
				}
			}
		}
		if step == 1 && strings.Contains(last.Content, "idle ping") {
			tcs = append(tcs, map[string]any{
				"id": "call-fast", "type": "function",
				"function": map[string]any{"name": "work__fast_op", "arguments": `{}`},
			})
		} else {
			// 第 2 步才办结待办，确保模型请求中携带并检查第 1 步工具的正常完成结果。
			for i, id := range ids {
				arg, _ := json.Marshal(map[string]string{"id": id})
				tcs = append(tcs, map[string]any{
					"id": "ack-" + strconv.Itoa(step) + "-" + strconv.Itoa(i), "type": "function",
					"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
				})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cmpl", "object": "chat.completion", "created": step, "model": "test-model",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{"role": "assistant", "content": "", "tool_calls": tcs},
			}},
			"usage": map[string]any{"prompt_tokens": 2, "completion_tokens": 2, "total_tokens": 4},
		})
	}))
	defer srv.Close()

	cfg := botcore.Config{
		BotID:         "idle-bot",
		DataDir:       dir,
		ActionTimeout: 5 * time.Second,
		PollInterval:  20 * time.Millisecond,
		PollWaitSec:   1,
		LLM: botcore.LLMConfig{
			Provider: "openai", Model: "test-model", BaseURL: srv.URL,
			WireMode: "chat_completions", HTTPClient: srv.Client(),
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	inst, err := botcore.New(cfg, botcore.WithEmbeddedMCP("work", workMock))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- inst.Run(ctx) }()

	// 先让主循环进入空闲等待，再投递事件。
	time.Sleep(100 * time.Millisecond)
	workMock.push("evt-idle", "task.event", "1", "idle ping")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := sawNormalResult
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !sawNormalResult || sawUrgentMarker {
		t.Fatalf("expected normal result without urgent interruption (normal=%v urgent=%v)", sawNormalResult, sawUrgentMarker)
	}
}
