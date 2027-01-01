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
