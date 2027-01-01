package tests

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"
)

type listParams struct {
	mcp.ParamsBase
	contract.EventListParams
}
type listResult struct {
	mcp.ResultBase
	contract.EventListResult
}
type pollParams struct {
	mcp.ParamsBase
	contract.EventPollParams
}
type pollResult struct {
	mcp.ResultBase
	contract.EventPollResult
}

type mockMCPServer struct {
	name    string
	srv     *mcp.Server
	mu      sync.Mutex
	events  []contract.EventEnvelope
	replied []string
}

func newMockMCPServer(t *testing.T, name, eventName string) *mockMCPServer {
	t.Helper()
	m := &mockMCPServer{
		name: name,
		srv:  mcp.NewServer(&mcp.Implementation{Name: name, Version: "1.0.0"}, nil),
	}
	type sendArgs struct {
		Text string `json:"text"`
	}
	mcp.AddTool(m.srv, &mcp.Tool{
		Name:        "send_message",
		Description: "send reply message",
	}, func(_ context.Context, _ *mcp.CallToolRequest, args sendArgs) (*mcp.CallToolResult, any, error) {
		m.mu.Lock()
		m.replied = append(m.replied, args.Text)
		m.mu.Unlock()
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "sent:" + args.Text}},
		}, nil, nil
	})

	if err := mcp.AddReceivingCustomMethod(m.srv, contract.MethodEventsList,
		func(_ context.Context, _ *mcp.ServerSession, _ *listParams) (*listResult, error) {
			return &listResult{
				EventListResult: contract.EventListResult{
					Events: []contract.EventDef{
						{Name: eventName, DeliveryModes: []contract.EventDeliveryMode{contract.EventDeliveryPoll}},
					},
				},
			}, nil
		}); err != nil {
		t.Fatalf("register list: %v", err)
	}
	if err := mcp.AddReceivingCustomMethod(m.srv, contract.MethodEventsPoll,
		func(_ context.Context, _ *mcp.ServerSession, p *pollParams) (*pollResult, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			var out []contract.EventEnvelope
			after := p.Cursor == ""
			for _, ev := range m.events {
				if after {
					out = append(out, ev)
				} else if ev.Cursor == p.Cursor {
					after = true
				}
			}
			next := p.Cursor
			if len(out) > 0 {
				next = out[len(out)-1].Cursor
			}
			return &pollResult{
				EventPollResult: contract.EventPollResult{
					Events:     out,
					NextCursor: next,
				},
			}, nil
		}); err != nil {
		t.Fatalf("register poll: %v", err)
	}
	return m
}

func (m *mockMCPServer) Name() string { return m.name }

func (m *mockMCPServer) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	ss, err := m.srv.Connect(ctx, &mcp.IOTransport{Reader: rw, Writer: rw}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = ss.Close() }()
	<-ctx.Done()
	return nil
}

func (m *mockMCPServer) push(id, eventName, cursor, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"chat_id": "chat-1", "text": text})
	m.events = append(m.events, contract.EventEnvelope{
		EventID:   id,
		EventName: eventName,
		Cursor:    cursor,
		Timestamp: time.Now().UTC(),
		Data:      raw,
	})
}

func (m *mockMCPServer) replies() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.replied))
	copy(out, m.replied)
	return out
}

var todoIDRe = regexp.MustCompile(`\[todo id=([^\s\]]+)`)

func extractTodoIDs(text string) []string {
	matches := todoIDRe.FindAllStringSubmatch(text, -1)
	var out []string
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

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
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		m.mu.Lock()
		defer m.mu.Unlock()

		for _, tool := range req.Tools {
			if tool.Function.Name == "im__status" {
				m.sawDynamicTool = true
			}
		}

		var resp any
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
						{
							"id":       "t1",
							"type":     "function",
							"function": map[string]any{"name": "im__send_message", "arguments": `{"text":"hello back"}`},
						},
						{
							"id":       "mem1",
							"type":     "function",
							"function": map[string]any{"name": "memory__write", "arguments": `{"name":"log.md","content":"remembered"}`},
						},
					}
					for i, id := range ids {
						arg, _ := json.Marshal(map[string]string{"id": id, "notes": "done"})
						tcs = append(tcs, map[string]any{
							"id":       "c-" + strconv.Itoa(i),
							"type":     "function",
							"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
						})
					}
					resp = map[string]any{
						"id":      "chatcmpl-1",
						"object":  "chat.completion",
						"created": 1,
						"model":   "test-model",
						"choices": []map[string]any{{
							"index":         0,
							"finish_reason": "tool_calls",
							"message": map[string]any{
								"role":       "assistant",
								"content":    "",
								"tool_calls": tcs,
							},
						}},
						"usage": map[string]any{"prompt_tokens": 6, "completion_tokens": 6, "total_tokens": 12},
					}
				default:
					if strings.Contains(last.Content, "do you remember im?") {
						for _, msg := range req.Messages {
							if strings.Contains(msg.Content, "hello back") {
								m.sawCrossEp = true
							}
						}
					}
					var tcs []map[string]any
					for i, id := range ids {
						arg, _ := json.Marshal(map[string]string{"id": id, "notes": "done"})
						tcs = append(tcs, map[string]any{
							"id":       "m-" + strconv.Itoa(m.calledStep) + "-" + strconv.Itoa(i),
							"type":     "function",
							"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
						})
					}
					resp = map[string]any{
						"id":      "chatcmpl-ack",
						"object":  "chat.completion",
						"created": m.calledStep,
						"model":   "test-model",
						"choices": []map[string]any{{
							"index":         0,
							"finish_reason": "tool_calls",
							"message": map[string]any{
								"role":       "assistant",
								"content":    "",
								"tool_calls": tcs,
							},
						}},
						"usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 5, "total_tokens": 10},
					}
				}
			}
		}
		if resp == nil {
			resp = map[string]any{
				"id":      "chatcmpl-done",
				"object":  "chat.completion",
				"created": 3,
				"model":   "test-model",
				"choices": []map[string]any{{
					"index":         0,
					"finish_reason": "stop",
					"message": map[string]any{
						"role":    "assistant",
						"content": "done",
					},
				}},
				"usage": map[string]any{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	return m
}

// waitTodoDone 在超时前只读轮询 state.db，等待指定 (source, event_id) 对应的待办进入 done 状态。
//
// 使用 SQLite 只读 URI 打开，避免干扰正在运行的实例连接或触发写锁竞争；
// 若数据库文件或对应记录尚未落盘则继续重试直至超时。
func waitTodoDone(dir, source, eventID string, timeout time.Duration) error {
	dbURI := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(filepath.Join(dir, "state.db")),
		RawQuery: "mode=ro&_pragma=busy_timeout(5000)",
	}).String()
	db, err := sql.Open("sqlite", dbURI)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	deadline := time.Now().Add(timeout)
	var lastStatus string
	var lastErr error
	for {
		var status string
		err := db.QueryRow(
			`SELECT status FROM todos WHERE source = ? AND event_id = ?`,
			source, eventID,
		).Scan(&status)
		if err == nil {
			if status == string(storecontract.TodoDone) {
				return nil
			}
			lastStatus = status
			lastErr = nil
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("todo (%s, %s) did not reach done before %s (lastStatus=%q, lastErr=%v)",
				source, eventID, timeout, lastStatus, lastErr)
		}
		time.Sleep(15 * time.Millisecond)
	}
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
	defer model.srv.Close()
	llmCfg := botcore.LLMConfig{
		Provider:   "openai",
		Model:      "test-model",
		BaseURL:    model.srv.URL,
		WireMode:   "chat_completions",
		HTTPClient: model.srv.Client(),
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	inst1, err := botcore.New(botcore.Config{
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
	if err != nil {
		t.Fatalf("botcore.New 1: %v", err)
	}
	runErr1 := make(chan error, 1)
	go func() { runErr1 <- inst1.Run(ctx1) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(imMock.replies()) == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got := imMock.replies(); len(got) != 1 || got[0] != "hello back" {
		t.Fatalf("expected reply 'hello back', got %v", got)
	}
	// 等待 evt-1 对应的 T1 落盘为 done，确保同一批串行工具调用中的 memory__write 与 todo__complete 已完成，
	// 避免随后推送 evt-dyn 时触发突发思考跳过前序工具。
	if err := waitTodoDone(dir, "im", "evt-1", 3*time.Second); err != nil {
		cancel1()
		if runErr := <-runErr1; runErr != nil {
			t.Errorf("inst1.Run: %v", runErr)
		}
		_ = inst1.Close()
		t.Fatalf("wait evt-1 done: %v", err)
	}

	// 动态注册工具后，通过真实 MCP 事件触发下次思考，黑盒验证新工具出现在模型请求 tools 中。
	mcp.AddTool(imMock.srv, &mcp.Tool{Name: "status", Description: "status"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})
	time.Sleep(150 * time.Millisecond)
	imMock.push("evt-dyn", "msg.received", "2", "check tools")
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		model.mu.Lock()
		sawDyn := model.sawDynamicTool
		n := len(model.seenHistory)
		model.mu.Unlock()
		if sawDyn && n >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	model.mu.Lock()
	sawDyn := model.sawDynamicTool
	model.mu.Unlock()
	if !sawDyn {
		cancel1()
		if runErr := <-runErr1; runErr != nil {
			t.Errorf("inst1.Run: %v", runErr)
		}
		_ = inst1.Close()
		t.Fatal("expected dynamically added tool im__status in LLM request tools")
	}
	// 等待 evt-dyn 对应的 T2 实际落盘为 done 后再取消第一次运行，
	// 避免重启后 T2 仍为 pending 被再次投递并提前占满历史记录数。
	if err := waitTodoDone(dir, "im", "evt-dyn", 3*time.Second); err != nil {
		cancel1()
		if runErr := <-runErr1; runErr != nil {
			t.Errorf("inst1.Run: %v", runErr)
		}
		_ = inst1.Close()
		t.Fatalf("wait evt-dyn done: %v", err)
	}

	cancel1()
	if err := <-runErr1; err != nil {
		t.Fatalf("inst1.Run: %v", err)
	}
	if err := inst1.Close(); err != nil {
		t.Fatalf("inst1.Close: %v", err)
	}

	// 验证 memory/log.md 已落盘。
	if raw, err := os.ReadFile(filepath.Join(memDir, "log.md")); err != nil || string(raw) != "remembered" {
		t.Fatalf("expected memory/log.md='remembered', got %q err=%v", string(raw), err)
	}

	// 在同一 DataDir 上重启实例；经真实 MCP 通道重放 evt-1（新游标，去重），并从另一个端点推送 evt-2。
	imMock.push("evt-1", "msg.received", "3", "first ping")
	workMock.push("evt-2", "task.updated", "1", "do you remember im?")
	ctx2, cancel2 := context.WithCancel(context.Background())
	inst2, err := botcore.New(botcore.Config{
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
	if err != nil {
		t.Fatalf("botcore.New 2: %v", err)
	}
	runErr2 := make(chan error, 1)
	go func() { runErr2 <- inst2.Run(ctx2) }()

	deadline = time.Now().Add(3 * time.Second)
	var sawWorkEvent bool
	for time.Now().Before(deadline) {
		model.mu.Lock()
		for _, h := range model.seenHistory {
			if strings.Contains(h, "do you remember im?") {
				sawWorkEvent = true
				break
			}
		}
		model.mu.Unlock()
		if sawWorkEvent {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	cancel2()
	if err := <-runErr2; err != nil {
		t.Fatalf("inst2.Run: %v", err)
	}
	if err := inst2.Close(); err != nil {
		t.Fatalf("inst2.Close: %v", err)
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		last := req.Messages[len(req.Messages)-1]
		ids := extractTodoIDs(last.Content)
		step++
		var tcs []map[string]any
		if strings.Contains(last.Content, "run slow job") {
			tcs = append(tcs, map[string]any{
				"id": "call-slow", "type": "function",
				"function": map[string]any{"name": "work__slow_job", "arguments": `{}`},
			})
		}
		if strings.Contains(last.Content, "run hang job") && !hangRequested {
			hangRequested = true
			tcs = append(tcs, map[string]any{
				"id": "call-hang", "type": "function",
				"function": map[string]any{"name": "work__hang_job", "arguments": `{"foreground_timeout":"0"}`},
			})
		}
		if strings.Contains(last.Content, "e2e-bg-result") {
			sawBGResult = true
		}
		if strings.Contains(last.Content, "interrupted") && strings.Contains(last.Content, "副作用不确定") {
			interruptedCount++
		}
		for i, id := range ids {
			arg, _ := json.Marshal(map[string]string{"id": id})
			tcs = append(tcs, map[string]any{
				"id": "ack-" + strconv.Itoa(step) + "-" + strconv.Itoa(i), "type": "function",
				"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
			})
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
	defer close(blockForever)

	cfg := botcore.Config{
		BotID:         "bg-bot",
		DataDir:       dir,
		ActionTimeout: 40 * time.Millisecond,
		PollInterval:  30 * time.Millisecond,
		PollWaitSec:   1,
		LLM: botcore.LLMConfig{
			Provider: "openai", Model: "test-model", BaseURL: srv.URL,
			WireMode: "chat_completions", HTTPClient: srv.Client(),
		},
	}

	// 第 1 次运行：触发前台超时转后台，完成后唤醒主循环并消费结果。
	ctx1, cancel1 := context.WithCancel(context.Background())
	inst1, err := botcore.New(cfg, botcore.WithEmbeddedMCP("work", workMock))
	if err != nil {
		t.Fatalf("New 1: %v", err)
	}
	errCh1 := make(chan error, 1)
	go func() { errCh1 <- inst1.Run(ctx1) }()

	time.Sleep(150 * time.Millisecond)
	close(releaseSlow)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := sawBGResult
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	if !sawBGResult {
		mu.Unlock()
		cancel1()
		if err := <-errCh1; err != nil {
			t.Errorf("Run 1: %v", err)
		}
		_ = inst1.Close()
		t.Fatal("expected background completion result delivered as todo in E2E")
	}
	mu.Unlock()

	// 同一运行中启动一个 fg=0 后台阻塞任务，在运行期间直接退出，真实留下 running 状态记录。
	workMock.push("evt-hang", "task.start", "2", "run hang job")
	select {
	case <-hangStarted:
	case <-time.After(3 * time.Second):
		cancel1()
		if err := <-errCh1; err != nil {
			t.Errorf("Run 1: %v", err)
		}
		_ = inst1.Close()
		t.Fatal("expected work__hang_job started in background")
	}
	cancel1()
	if err := <-errCh1; err != nil {
		t.Fatalf("Run 1: %v", err)
	}
	if err := inst1.Close(); err != nil {
		t.Fatalf("Close 1: %v", err)
	}

	// 第 2 次启动：必须恢复 1 条「已中断（副作用不确定）」事件；第 3 次启动不得重复。
	for run := 2; run <= 3; run++ {
		ctxN, cancelN := context.WithCancel(context.Background())
		instN, err := botcore.New(cfg, botcore.WithEmbeddedMCP("work", workMock))
		if err != nil {
			t.Fatalf("New %d: %v", run, err)
		}
		errChN := make(chan error, 1)
		go func() { errChN <- instN.Run(ctxN) }()
		deadline = time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			c := interruptedCount
			mu.Unlock()
			if c >= 1 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		time.Sleep(120 * time.Millisecond)
		cancelN()
		if err := <-errChN; err != nil {
			t.Fatalf("Run %d: %v", run, err)
		}
		if err := instN.Close(); err != nil {
			t.Fatalf("Close %d: %v", run, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if interruptedCount != 1 {
		t.Fatalf("expected exactly 1 interrupted event across restarts, got %d", interruptedCount)
	}
}
