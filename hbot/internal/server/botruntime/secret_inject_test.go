package botruntime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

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
	}))
	defer httpMCP.Close()

	envOutPath := filepath.Join(t.TempDir(), "stdio-env.txt")
	stdioBin := buildStdioMCPProbe(t)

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
      MCP_SECRET: ${secret.stdio_tok}
`, httpMCP.URL, stdioBin, envOutPath)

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

	// Verify none of the real secret values leak into DB, GetBot, or logs.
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

func TestStartBotWithoutAPIKeyDoesNotFallbackToDefaultSecret(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	// Store legacy default secret name "llm"; bot must NOT fall back to it.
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

// buildStdioMCPProbe 编译一个极简标准输入输出 MCP 桩进程，将 MCP_SECRET 写入指定文件并响应 initialize / tools/list。
func buildStdioMCPProbe(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	bin := filepath.Join(dir, "mcp-probe")
	code := `package main

import (
	"bufio"
	"encoding/json"
	"os"
)

func main() {
	if len(os.Args) > 1 {
		_ = os.WriteFile(os.Args[1], []byte(os.Getenv("MCP_SECRET")), 0o600)
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req struct {
			ID     any    ` + "`json:\"id\"`" + `
			Method string ` + "`json:\"method\"`" + `
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		if req.ID == nil {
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
`
	if err := os.WriteFile(src, []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", bin, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build stdio mcp probe: %v\n%s", err, string(out))
	}
	return bin
}
