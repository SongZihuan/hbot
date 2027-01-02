package botcore_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"
)

// listParams 包装 SEP-3415 events/list 请求参数。
type listParams struct {
	mcp.ParamsBase
	contract.EventListParams
}

// listResult 包装 SEP-3415 events/list 响应结果。
type listResult struct {
	mcp.ResultBase
	contract.EventListResult
}

// pollParams 包装 SEP-3415 events/poll 请求参数。
type pollParams struct {
	mcp.ParamsBase
	contract.EventPollParams
}

// pollResult 包装 SEP-3415 events/poll 响应结果。
type pollResult struct {
	mcp.ResultBase
	contract.EventPollResult
}

// loopMockMCPServer 是根包外部黑盒测试共用的嵌入式 MCP 假服务端。
type loopMockMCPServer struct {
	// name 是 MCP 服务端名称。
	name string
	// srv 是底层 go-sdk MCP Server。
	srv *mcp.Server
	// mu 保护 events。
	mu sync.Mutex
	// events 保存待被 events/poll 拉取的事件队列。
	events []contract.EventEnvelope
	// onPoll 可选，在某次 events/poll 准备返回非空事件批后回调，用于确定性同步。
	onPoll func([]contract.EventEnvelope)
}

// newLoopMockMCPServer 创建并注册 SEP-3415 events/list 与 events/poll 的嵌入式 MCP 假服务端。
func newLoopMockMCPServer(t *testing.T, name, eventName string) *loopMockMCPServer {
	t.Helper()
	m := &loopMockMCPServer{
		name: name,
		srv:  mcp.NewServer(&mcp.Implementation{Name: name, Version: "1.0.0"}, nil),
	}
	if eventName != "" {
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
			t.Fatalf("register events/list: %v", err)
		}
		if err := mcp.AddReceivingCustomMethod(m.srv, contract.MethodEventsPoll,
			func(_ context.Context, _ *mcp.ServerSession, p *pollParams) (*pollResult, error) {
				m.mu.Lock()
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
				cb := m.onPoll
				m.mu.Unlock()
				if len(out) > 0 && cb != nil {
					cb(out)
				}
				return &pollResult{
					EventPollResult: contract.EventPollResult{
						Events:     out,
						NextCursor: next,
					},
				}, nil
			}); err != nil {
			t.Fatalf("register events/poll: %v", err)
		}
	}
	return m
}

// Name 返回 MCP 服务端名称。
func (m *loopMockMCPServer) Name() string { return m.name }

// ServeStream 将进程内字节流连接到 MCP Server，直至 ctx 取消。
func (m *loopMockMCPServer) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	ss, err := m.srv.Connect(ctx, &mcp.IOTransport{Reader: rw, Writer: rw}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = ss.Close() }()
	<-ctx.Done()
	return nil
}

// push 向假事件流追加一条待轮询投递的事件信封。
func (m *loopMockMCPServer) push(id, eventName, cursor, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"text": text})
	m.events = append(m.events, contract.EventEnvelope{
		EventID:   id,
		EventName: eventName,
		Cursor:    cursor,
		Timestamp: time.Now().UTC(),
		Data:      raw,
	})
}

// setOnPoll 设置在 events/poll 返回非空事件批时触发的回调。
func (m *loopMockMCPServer) setOnPoll(fn func([]contract.EventEnvelope)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onPoll = fn
}

// chatMsg 描述假 LLM 服务收到的 OpenAI Chat Completions 消息字段。
type chatMsg struct {
	// Role 是消息角色（system / user / assistant / tool）。
	Role string `json:"role"`
	// Content 是消息正文。
	Content string `json:"content"`
	// ToolCallID 是 role=tool 时关联的工具调用 ID。
	ToolCallID string `json:"tool_call_id"`
}

// chatReq 描述假 LLM 服务收到的最小 Chat Completions 请求体。
type chatReq struct {
	// Messages 是本轮发送给模型的对话消息列表。
	Messages []chatMsg `json:"messages"`
}

// newChatLLMServer 启动 OpenAI Chat Completions 假服务。
//
// 若 handler 返回 status != 0，则直接写入 HTTP 错误状态码；否则返回 JSON 响应 body。
func newChatLLMServer(t *testing.T, handler func(r *http.Request, req chatReq) (status int, body map[string]any)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
			return
		}
		var req chatReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		status, body := handler(r, req)
		w.Header().Set("Content-Type", "application/json")
		if status != 0 && status != http.StatusOK {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newTestLLMConfig 返回指向假 httptest LLM 服务的 [botcore.LLMConfig]。
func newTestLLMConfig(srv *httptest.Server) botcore.LLMConfig {
	return botcore.LLMConfig{
		Provider:   "openai",
		Model:      "test-model",
		BaseURL:    srv.URL,
		WireMode:   "chat_completions",
		HTTPClient: srv.Client(),
	}
}

// chatToolCall 构造一条 Chat Completions function tool_call 对象。
func chatToolCall(id, name, arguments string) map[string]any {
	if arguments == "" {
		arguments = "{}"
	}
	return map[string]any{
		"id":   id,
		"type": "function",
		"function": map[string]any{
			"name":      name,
			"arguments": arguments,
		},
	}
}

// chatToolResp 构造包含工具调用列表的 Chat Completions 响应。
func chatToolResp(created int, content string, calls []map[string]any) map[string]any {
	return map[string]any{
		"id":      "chatcmpl-tool",
		"object":  "chat.completion",
		"created": created,
		"model":   "test-model",
		"choices": []map[string]any{{
			"index":         0,
			"finish_reason": "tool_calls",
			"message": map[string]any{
				"role":       "assistant",
				"content":    content,
				"tool_calls": calls,
			},
		}},
		"usage": map[string]any{"prompt_tokens": 2, "completion_tokens": 2, "total_tokens": 4},
	}
}

// chatTextResp 构造纯文本的 Chat Completions 响应。
func chatTextResp(created int, content string) map[string]any {
	return map[string]any{
		"id":      "chatcmpl-text",
		"object":  "chat.completion",
		"created": created,
		"model":   "test-model",
		"choices": []map[string]any{{
			"index":         0,
			"finish_reason": "stop",
			"message": map[string]any{
				"role":    "assistant",
				"content": content,
			},
		}},
		"usage": map[string]any{"prompt_tokens": 2, "completion_tokens": 2, "total_tokens": 4},
	}
}

// todoIDRe 匹配模型提示词中待办条目标头里的 ID。
var todoIDRe = regexp.MustCompile(`\[todo id=([^\s\]]+)`)

// extractTodoIDs 按出现顺序提取文本中全部待办 ID。
func extractTodoIDs(text string) []string {
	matches := todoIDRe.FindAllStringSubmatch(text, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

// waitUntil 在超时前周期性轮询 cond；超时后以 desc 说明正在等待的条件并失败。
func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时（%s）：%s", timeout, desc)
}

// waitQuiet 仅用于确认某段静默窗口内没有发生预期外的额外动作。
//
// 参数 reason 说明该负向确认窗口所验证的业务语义。
func waitQuiet(d time.Duration, reason string) {
	_ = reason
	time.Sleep(d)
}

// startInstance 启动 [botcore.Instance] 并等待 [botcore.Instance.Ready]，返回幂等停机函数。
func startInstance(t *testing.T, cfg botcore.Config, opts ...botcore.Option) func() error {
	t.Helper()
	inst, err := botcore.New(cfg, opts...)
	if err != nil {
		t.Fatalf("botcore.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- inst.Serve(ctx)
	}()
	select {
	case <-inst.Ready():
	case err := <-errCh:
		cancel()
		t.Fatalf("inst.Serve exited before ready: %v", err)
	}

	var (
		once     sync.Once
		closeErr error
	)
	stop := func() error {
		once.Do(func() {
			cancel()
			closeErr = <-errCh
		})
		return closeErr
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("stop instance: %v", err)
		}
	})
	return stop
}

// openReadOnlyStateDB 以 SQLite 只读 URI 打开 state.db，避免干扰正在运行的实例连接。
func openReadOnlyStateDB(dir string) (*sql.DB, error) {
	dbURI := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(filepath.Join(dir, "state.db")),
		RawQuery: "mode=ro&_pragma=busy_timeout(5000)",
	}).String()
	return sql.Open("sqlite", dbURI)
}

// todoStatusInDB 只读查询 state.db 中指定待办的当前状态。
func todoStatusInDB(dir, id string) (storecontract.TodoStatus, bool) {
	db, err := openReadOnlyStateDB(dir)
	if err != nil {
		return "", false
	}
	defer func() { _ = db.Close() }()
	var status string
	if err := db.QueryRow(`SELECT status FROM todos WHERE id = ?`, id).Scan(&status); err != nil {
		return "", false
	}
	return storecontract.TodoStatus(status), true
}

// countPendingTodosInDB 只读统计 state.db 中处于 pending 状态的待办条数。
func countPendingTodosInDB(dir string) (int, bool) {
	db, err := openReadOnlyStateDB(dir)
	if err != nil {
		return 0, false
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM todos WHERE status = 'pending'`).Scan(&n); err != nil {
		return 0, false
	}
	return n, true
}

// countTodosInDB 只读统计 state.db 中全部待办条数。
func countTodosInDB(dir string) (int, bool) {
	db, err := openReadOnlyStateDB(dir)
	if err != nil {
		return 0, false
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM todos`).Scan(&n); err != nil {
		return 0, false
	}
	return n, true
}

// countTimelineRowsInDB 只读统计 state.db 中 timeline 表的行数。
func countTimelineRowsInDB(dir string) (int, bool) {
	db, err := openReadOnlyStateDB(dir)
	if err != nil {
		return 0, false
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM timeline`).Scan(&n); err != nil {
		return 0, false
	}
	return n, true
}
