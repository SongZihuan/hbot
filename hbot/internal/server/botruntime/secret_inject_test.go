package botruntime_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// envStdioMCPProbe 控制测试二进制以极简 stdio MCP 桩进程模式运行，避免测试中再编译独立程序。
const envStdioMCPProbe = "HBOT_TEST_STDIO_MCP_PROBE"

func TestMain(m *testing.M) {
	if os.Getenv(envStdioMCPProbe) == "1" {
		runStdioMCPProbe()
		return
	}
	os.Exit(m.Run())
}

// runStdioMCPProbe 将环境变量 MCP_SECRET 写入参数指定文件，并响应 initialize 与 tools/list。
func runStdioMCPProbe() {
	if len(os.Args) > 1 {
		_ = os.WriteFile(os.Args[1], []byte(os.Getenv("MCP_SECRET")), 0o600)
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil || req.ID == nil {
			continue
		}
		switch req.Method {
		case "initialize":
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "probe", "version": "0.1.0"},
				},
			})
		case "tools/list":
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"tools": []any{}},
			})
		default:
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": -32601, "message": "not found"},
			})
		}
	}
}

func handleMinimalMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID     any    `json:"id"`
		Method string `json:"method"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if req.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch req.Method {
	case "initialize":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "http-probe", "version": "0.1.0"},
			},
		})
	case "tools/list":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"tools": []any{}},
		})
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"error":   map[string]any{"code": -32601, "message": "not found"},
		})
	}
}

func TestHTTPMCPHeadersAndStdioEnvInjectSecrets(t *testing.T) {
	const (
		llmSecret   = "sk-llm-secret-value-123"
		httpSecret  = "http-mcp-secret-value-456"
		stdioSecret = "stdio-mcp-secret-value-789"
	)

	var (
		mu        sync.Mutex
		gotAuth   string
		gotCustom string
	)
	httpMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if gotAuth == "" {
			gotAuth = r.Header.Get("Authorization")
		}
		if gotCustom == "" {
			gotCustom = r.Header.Get("X-Custom")
		}
		mu.Unlock()
		handleMinimalMCP(w, r)
	}))
	defer httpMCP.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	envOutPath := filepath.Join(t.TempDir(), "stdio-env.txt")

	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "alpha", "openai_key", llmSecret)
	setTestSecret(t, home, "alpha", "http_tok", httpSecret)
	setTestSecret(t, home, "alpha", "stdio_tok", stdioSecret)

	var logs bytes.Buffer
	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: &logs})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = rt.Close() }()
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	raw := fmt.Sprintf(`id: alpha
llm:
  provider: openai
  model: gpt-4o-mini
  api_key: ${secret.openai_key}
endpoints:
  - id: http_probe
    kind: http
    url: %s/mcp
    headers:
      Authorization: "Bearer ${secret.http_tok}"
      X-Custom: "tok=${secret.http_tok}"
  - id: stdio_probe
    kind: stdio
    command: %s
    args:
      - %s
    env:
      %s: "1"
      MCP_SECRET: ${secret.stdio_tok}
`, httpMCP.URL, exe, envOutPath, envStdioMCPProbe)

	if err := rt.PushBot("alpha", []byte(raw)); err != nil {
		t.Fatalf("PushBot: %v", err)
	}
	if err := rt.StartBot("alpha"); err != nil {
		t.Fatalf("StartBot: %v", err)
	}

	mu.Lock()
	auth, custom := gotAuth, gotCustom
	mu.Unlock()
	if auth != "Bearer "+httpSecret {
		t.Fatalf("expected HTTP Authorization header injected, got %q", auth)
	}
	if custom != "tok="+httpSecret {
		t.Fatalf("expected HTTP X-Custom header injected, got %q", custom)
	}

	gotStdioEnv, err := os.ReadFile(envOutPath)
	if err != nil {
		t.Fatalf("read stdio env probe output: %v", err)
	}
	if string(gotStdioEnv) != stdioSecret {
		t.Fatalf("expected stdio env %q, got %q", stdioSecret, string(gotStdioEnv))
	}

	// 确认真实密钥不会泄露到 GetBot 返回值、state.db 或运行日志。
	bc, err := rt.GetBot("alpha")
	if err != nil {
		t.Fatalf("GetBot: %v", err)
	}
	getRaw, err := config.MarshalBotYAML(bc)
	if err != nil {
		t.Fatalf("MarshalBotYAML: %v", err)
	}
	dbRaw, ok := readBotDefYAMLFromDB(t, home, "alpha")
	if !ok {
		t.Fatal("expected alpha definition in state.db")
	}
	for _, secretVal := range []string{llmSecret, httpSecret, stdioSecret} {
		for name, content := range map[string]string{
			"get":  string(getRaw),
			"db":   dbRaw,
			"logs": logs.String(),
		} {
			if strings.Contains(content, secretVal) {
				t.Fatalf("%s leaked secret %q: %s", name, secretVal, content)
			}
		}
	}
}

func TestHTTPMCPHeadersDoNotLeakAcrossOriginRedirect(t *testing.T) {
	const httpSecret = "http-redirect-secret-xyz"

	var (
		mu              sync.Mutex
		sameOriginAuth  string
		sameOriginCust  string
		crossOriginAuth string
		crossOriginCust string
		crossHit        bool
	)
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		crossHit = true
		crossOriginAuth = r.Header.Get("Authorization")
		crossOriginCust = r.Header.Get("X-Custom")
		mu.Unlock()
		handleMinimalMCP(w, r)
	}))
	defer targetSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			// 同源重定向应保留密钥注入。
			http.Redirect(w, r, "/mcp-v2", http.StatusTemporaryRedirect)
		case "/mcp-v2":
			mu.Lock()
			if sameOriginAuth == "" {
				sameOriginAuth = r.Header.Get("Authorization")
			}
			if sameOriginCust == "" {
				sameOriginCust = r.Header.Get("X-Custom")
			}
			mu.Unlock()
			// 跨源重定向到不同端口的目标主机，目标主机不得收到任何敏感头。
			http.Redirect(w, r, targetSrv.URL+"/mcp", http.StatusTemporaryRedirect)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer originSrv.Close()

	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "alpha", "openai_key", "sk-redirect-llm")
	setTestSecret(t, home, "alpha", "http_tok", httpSecret)

	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: &bytes.Buffer{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = rt.Close() }()
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	raw := fmt.Sprintf(`id: alpha
llm:
  provider: openai
  model: gpt-4o-mini
  api_key: ${secret.openai_key}
endpoints:
  - id: redirect_probe
    kind: http
    url: %s/mcp
    headers:
      Authorization: "Bearer ${secret.http_tok}"
      X-Custom: "tok=${secret.http_tok}"
`, originSrv.URL)

	if err := rt.PushBot("alpha", []byte(raw)); err != nil {
		t.Fatalf("PushBot: %v", err)
	}
	if err := rt.StartBot("alpha"); err != nil {
		t.Fatalf("StartBot: %v", err)
	}

	mu.Lock()
	gotSameAuth, gotSameCust := sameOriginAuth, sameOriginCust
	gotCrossHit, gotCrossAuth, gotCrossCust := crossHit, crossOriginAuth, crossOriginCust
	mu.Unlock()

	if gotSameAuth != "Bearer "+httpSecret || gotSameCust != "tok="+httpSecret {
		t.Fatalf("expected same-origin redirect to receive headers, got auth=%q custom=%q", gotSameAuth, gotSameCust)
	}
	if !gotCrossHit {
		t.Fatal("expected cross-origin redirect target to be reached")
	}
	if gotCrossAuth != "" || gotCrossCust != "" {
		t.Fatalf("cross-origin redirect leaked headers: auth=%q custom=%q", gotCrossAuth, gotCrossCust)
	}
}

func TestStartBotWithoutAPIKeyDoesNotFallbackToDefaultSecret(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	// 预先写入旧版默认密钥名 "llm"，确认启动时不会隐式回退读取。
	setTestSecret(t, home, "alpha", "llm", "sk-legacy-default")

	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: &bytes.Buffer{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = rt.Close() }()
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	raw := []byte("id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n")
	if err := rt.PushBot("alpha", raw); err != nil {
		t.Fatalf("PushBot: %v", err)
	}
	if err := rt.StartBot("alpha"); err == nil {
		t.Fatal("expected StartBot to fail when llm.api_key is omitted (no fallback to default secret)")
	}
}

func TestEventLogRedactsRotatedAndDeletedSecrets(t *testing.T) {
	const (
		llmOld  = "sk-llm-old-redact-v1"
		llmNew  = "sk-llm-new-redact-v2"
		httpOld = "http-tok-old-redact-v1"
		httpNew = "http-tok-new-redact-v2"
	)

	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "alpha", "openai_key", llmOld)
	setTestSecret(t, home, "alpha", "http_tok", httpOld)

	var (
		mu         sync.Mutex
		sawHTTPOld bool
		sawHTTPNew bool
		sentEvent  bool
		llmCalled  bool
	)
	httpMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		auth := r.Header.Get("Authorization")
		mu.Lock()
		if auth == "Bearer "+httpOld {
			sawHTTPOld = true
		}
		if auth == "Bearer "+httpNew {
			sawHTTPNew = true
		}
		shouldEmit := sawHTTPNew && !sentEvent
		if req.Method == "events/poll" && shouldEmit {
			sentEvent = true
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities": map[string]any{
						"tools": map[string]any{},
						"extensions": map[string]any{
							"io.modelcontextprotocol/events": map[string]any{},
						},
					},
					"serverInfo": map[string]any{"name": "ev-probe", "version": "0.1.0"},
				},
			})
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"tools": []any{}},
			})
		case "events/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"events": []map[string]any{{
						"name":          "msg.received",
						"deliveryModes": []string{"poll"},
					}},
				},
			})
		case "events/poll":
			events := []map[string]any{}
			if shouldEmit {
				events = append(events, map[string]any{
					"eventId":   "evt-redact-1",
					"eventName": "msg.received",
					"cursor":    "1",
					"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
					"data":      map[string]any{"text": "echo secrets"},
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"events": events, "nextCursor": "1"},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": -32601, "message": "not found"},
			})
		}
	}))
	defer httpMCP.Close()

	var rt *botruntime.Runtime
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		llmCalled = true
		mu.Unlock()
		// 在模型响应写回事件日志前删除 http_tok，确认轮换前后的值及已删除值均仍被遮盖。
		if rt != nil {
			_ = rt.Secrets().Delete("alpha", "http_tok")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "cmpl-1",
			"model": "gpt-4o-mini",
			"choices": []map[string]any{{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": fmt.Sprintf("leak %s %s %s %s", llmOld, llmNew, httpOld, httpNew),
				},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer mockLLM.Close()

	var err error
	rt, err = botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: &bytes.Buffer{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = rt.Close() }()
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	raw := fmt.Sprintf(`id: alpha
poll_interval: 20ms
llm:
  provider: openai
  model: gpt-4o-mini
  base_url: %s
  wire_mode: chat_completions
  api_key: ${secret.openai_key}
endpoints:
  - id: ev_probe
    kind: http
    url: %s/mcp
    headers:
      Authorization: "Bearer ${secret.http_tok}"
`, mockLLM.URL, httpMCP.URL)
	if err := rt.PushBot("alpha", []byte(raw)); err != nil {
		t.Fatalf("PushBot: %v", err)
	}
	if err := rt.StartBot("alpha"); err != nil {
		t.Fatalf("StartBot: %v", err)
	}

	// 运行期间轮换两把密钥，后续请求会解析并把新旧值都留在实例内存集合中。
	if err := rt.Secrets().Set("alpha", "openai_key", llmNew); err != nil {
		t.Fatal(err)
	}
	if err := rt.Secrets().Set("alpha", "http_tok", httpNew); err != nil {
		t.Fatal(err)
	}

	eventsDir := filepath.Join(home, "bots", "alpha", "events")
	deadline := time.Now().Add(5 * time.Second)
	var content string
	for time.Now().Before(deadline) {
		matches, _ := filepath.Glob(filepath.Join(eventsDir, "*.jsonl"))
		var b strings.Builder
		for _, m := range matches {
			data, _ := os.ReadFile(m)
			b.Write(data)
		}
		if strings.Contains(b.String(), `"model_think"`) {
			content = b.String()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if content == "" {
		t.Fatal("timed out waiting for model_think event log entry")
	}
	mu.Lock()
	gotOld, gotNew, gotLLM := sawHTTPOld, sawHTTPNew, llmCalled
	mu.Unlock()
	if !gotOld || !gotNew || !gotLLM {
		t.Fatalf("unexpected test flow flags: sawHTTPOld=%v sawHTTPNew=%v llmCalled=%v", gotOld, gotNew, gotLLM)
	}
	for _, secretVal := range []string{llmOld, llmNew, httpOld, httpNew} {
		if strings.Contains(content, secretVal) {
			t.Fatalf("event log leaked secret %q: %s", secretVal, content)
		}
	}
}
