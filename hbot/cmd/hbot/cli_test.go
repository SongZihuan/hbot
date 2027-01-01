package main_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
)

func buildHBot(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "hbot")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}
	return bin
}

func runCLI(t *testing.T, bin string, env []string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if env != nil {
		cmd.Env = env
	}
	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

func TestCLISubtractionHelpAndRemovedCommands(t *testing.T) {
	bin := buildHBot(t)

	// Root help: server, ops, version present; chat absent.
	out, _, err := runCLI(t, bin, nil, "--help")
	if err != nil {
		t.Fatalf("hbot --help failed: %v", err)
	}
	for _, want := range []string{"server", "ops", "version"} {
		if !strings.Contains(out, "\n  "+want+" ") {
			t.Errorf("hbot --help missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\n  chat ") {
		t.Errorf("hbot --help must not list chat:\n%s", out)
	}
	if _, _, err := runCLI(t, bin, nil, "chat"); err == nil {
		t.Error("expected `hbot chat` to fail")
	}

	// Server help: init, start, pair, service and --home/--config present; removed subcommands absent.
	out, _, err = runCLI(t, bin, nil, "server", "--help")
	if err != nil {
		t.Fatalf("hbot server --help failed: %v", err)
	}
	for _, want := range []string{"\n  init ", "\n  start ", "\n  pair ", "\n  service ", "--home", "--config"} {
		if !strings.Contains(out, want) {
			t.Errorf("hbot server --help missing %q:\n%s", want, out)
		}
	}
	for _, forbid := range []string{"stop", "restart", "status", "logs", "validate"} {
		if strings.Contains(out, "\n  "+forbid+" ") {
			t.Errorf("hbot server --help must not list %q:\n%s", forbid, out)
		}
		if _, _, err := runCLI(t, bin, nil, "server", forbid); err == nil {
			t.Errorf("expected `hbot server %s` to fail", forbid)
		}
	}

	// Server start help: --foreground absent and rejected.
	out, _, err = runCLI(t, bin, nil, "server", "start", "--help")
	if err != nil {
		t.Fatalf("hbot server start --help failed: %v", err)
	}
	if strings.Contains(out, "--foreground") {
		t.Errorf("hbot server start --help must not list --foreground:\n%s", out)
	}
	if _, _, err := runCLI(t, bin, nil, "server", "start", "--foreground"); err == nil {
		t.Error("expected `hbot server start --foreground` to fail")
	}

	// Server service help: lifecycle actions remain.
	out, _, err = runCLI(t, bin, nil, "server", "service", "--help")
	if err != nil {
		t.Fatalf("hbot server service --help failed: %v", err)
	}
	for _, want := range []string{"install", "uninstall", "start", "stop", "restart", "status"} {
		if !strings.Contains(out, "\n  "+want+" ") {
			t.Errorf("hbot server service --help missing %q:\n%s", want, out)
		}
	}

	// Ops help: remote flags present; --local, --home, --config absent.
	out, _, err = runCLI(t, bin, nil, "ops", "--help")
	if err != nil {
		t.Fatalf("hbot ops --help failed: %v", err)
	}
	for _, want := range []string{"--url", "--token", "--client-config"} {
		if !strings.Contains(out, want) {
			t.Errorf("hbot ops --help missing %q:\n%s", want, out)
		}
	}
	for _, forbid := range []string{"--local", "--home", "--config"} {
		if strings.Contains(out, forbid) {
			t.Errorf("hbot ops --help must not list %q:\n%s", forbid, out)
		}
	}
	if _, _, err := runCLI(t, bin, nil, "ops", "--local", "status"); err == nil {
		t.Error("expected `hbot ops --local status` to fail")
	}
}

func TestOpsBotListRequiresRemoteURL(t *testing.T) {
	bin := buildHBot(t)
	t.Setenv("HBOT_OPS_URL", "")
	t.Setenv("HBOT_OPS_TOKEN", "")
	clientCfg := filepath.Join(t.TempDir(), "client.yaml")

	_, stderr, err := runCLI(t, bin, os.Environ(), "ops", "bot", "list", "--client-config", clientCfg)
	if err == nil {
		t.Fatal("expected `hbot ops bot list` without remote URL to fail")
	}
	if !strings.Contains(stderr, "remote ops URL not configured") {
		t.Fatalf("unexpected stderr: %q", stderr)
	}
}

func TestServerInitCreatesBaseConfigOnly(t *testing.T) {
	bin := buildHBot(t)
	home := t.TempDir()

	out, stderr, err := runCLI(t, bin, nil, "server", "init", "--home", home)
	if err != nil {
		t.Fatalf("hbot server init failed: %v\nstderr=%s", err, stderr)
	}
	if !strings.Contains(out, "initialized ") {
		t.Fatalf("unexpected stdout: %q", out)
	}
	if _, err := os.Stat(filepath.Join(home, "config.yaml")); err != nil {
		t.Fatalf("expected config.yaml to exist after init: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "bot.d")); !os.IsNotExist(err) {
		t.Errorf("expected bot.d not to be created after init, stat=%v", err)
	}
	rawCfg, err := os.ReadFile(filepath.Join(home, "config.yaml"))
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	if !strings.Contains(string(rawCfg), "ops_addr: 127.0.0.1:8788") {
		t.Errorf("expected initialized config.yaml to contain ops_addr: 127.0.0.1:8788, got:\n%s", string(rawCfg))
	}
	if strings.Contains(string(rawCfg), "bots:") {
		t.Errorf("expected config.yaml not to contain bots, got:\n%s", string(rawCfg))
	}
}

func TestOpsBotCheckCLI(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/ops/bots/{id}/check", func(w http.ResponseWriter, r *http.Request) {
		var req opsapi.BotCheckRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id := r.PathValue("id")
		if strings.Contains(req.DefinitionYAML, "missing_key") {
			_ = json.NewEncoder(w).Encode(opsapi.BotCheckResponse{
				ID:    id,
				Valid: false,
				Error: "bot \"alpha\" missing referenced secrets: missing_key",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(opsapi.BotCheckResponse{
			ID:    id,
			Valid: true,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	bin := buildHBot(t)
	dir := t.TempDir()
	okFile := filepath.Join(dir, "ok.yaml")
	badFile := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(okFile, []byte("id: alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badFile, []byte("api_key: ${secret.missing_key}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, stderr, err := runCLI(t, bin, nil, "ops", "--url", srv.URL, "--token", "tok", "bot", "check", "alpha", okFile)
	if err != nil {
		t.Fatalf("expected valid check exit 0, got err=%v stderr=%q", err, stderr)
	}
	if !strings.Contains(out, "checked bot alpha: ok") {
		t.Fatalf("unexpected stdout: %q", out)
	}

	_, stderr, err = runCLI(t, bin, nil, "ops", "--url", srv.URL, "--token", "tok", "bot", "check", "alpha", badFile)
	if err == nil {
		t.Fatal("expected invalid check to exit non-zero")
	}
	if !strings.Contains(stderr, "missing_key") {
		t.Fatalf("expected stderr to mention missing_key, got %q", stderr)
	}
}
