package host

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/app"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
)

func TestRunProbeAndHalt(t *testing.T) {
	home := t.TempDir()

	// Probe on stopped home returns stopped without error.
	st, err := Probe(context.Background(), home)
	if err != nil || st.State != "stopped" {
		t.Fatalf("expected stopped status, got %+v err=%v", st, err)
	}

	orig := runApp
	runApp = func(ctx context.Context, h, _ string, _ io.Writer, onReady func(botIDs []string, opsAddr string)) error {
		toks, err := opsapi.OpenTokenStore(filepath.Join(h, "data", "ops_tokens.json"))
		if err != nil {
			return err
		}
		bindControlPair(h, opsapi.NewPairManager(toks))
		if onReady != nil {
			onReady([]string{"default"}, "127.0.0.1:9090")
		}
		<-ctx.Done()
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, home, "", &bytes.Buffer{})
	}()
	waited := false
	defer func() {
		cancel()
		if !waited {
			if err := <-done; err != nil {
				t.Errorf("Run cleanup error: %v", err)
			}
		}
		runApp = orig
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, err = Probe(context.Background(), home)
		if err == nil && st.State == "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st.State != "running" || len(st.Bots) != 1 || st.Bots[0] != "default" || st.OpsAddr != "127.0.0.1:9090" {
		t.Fatalf("expected running status with bot 'default', got %+v err=%v", st, err)
	}

	pairRes, err := Pair(context.Background(), home, PairRequest{Label: "laptop"})
	if err != nil || pairRes.Code == "" {
		t.Fatalf("Pair: res=%+v err=%v", pairRes, err)
	}

	if err := Halt(context.Background(), home); err != nil {
		t.Fatalf("Halt: %v", err)
	}
	select {
	case err := <-done:
		waited = true
		if err != nil {
			t.Fatalf("Run exited with error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Run to exit")
	}
}

func TestBuildServiceEnvReplacesEphemeralFNM(t *testing.T) {
	fakeHome := t.TempDir()
	fnmDefault := filepath.Join(fakeHome, ".local", "share", "fnm", "aliases", "default", "bin")
	if err := os.MkdirAll(fnmDefault, 0o700); err != nil {
		t.Fatal(err)
	}
	rawPath := "/Users/test/.local/state/fnm_multishells/999_123/bin:/opt/homebrew/bin:/usr/bin"
	env := buildServiceEnv(rawPath, fakeHome)
	gotPath := env["PATH"]
	if strings.Contains(gotPath, "fnm_multishells") {
		t.Fatalf("ephemeral fnm_multishells path must be replaced, got %q", gotPath)
	}
	if !strings.Contains(gotPath, fnmDefault) || !strings.Contains(gotPath, "/opt/homebrew/bin") {
		t.Fatalf("expected stable fnm and homebrew paths, got %q", gotPath)
	}
}

func TestRunEmptyBotsKeepsOpsUp(t *testing.T) {
	home := t.TempDir()
	opsAddr := freeTCPAddr(t)
	writeHostConfig(t, home, opsAddr)

	st, bots := runHostUntilReady(t, home)
	if st.State != "running" {
		t.Fatalf("expected running, got %+v", st)
	}
	if len(st.Bots) != 0 {
		t.Fatalf("expected no running bots, got %+v", st)
	}
	if err := pingHealthz(opsAddr); err != nil {
		t.Fatalf("ops healthz: %v", err)
	}
	if len(bots) != 0 {
		t.Fatalf("expected empty ops bot list, got %+v", bots)
	}
}

func TestRunFailedBotKeepsHealthyBotAndOps(t *testing.T) {
	home := t.TempDir()
	opsAddr := freeTCPAddr(t)
	writeHostConfig(t, home, opsAddr)
	writeHostBot(t, home, "healthy", `id: healthy
llm:
  provider: openai
  model: gpt-4o-mini
`)
	writeHostBot(t, home, "broken", `id: broken
llm:
  provider: openai
  model: gpt-4o-mini
`)
	if err := app.SecretSet(home, filepath.Join(home, "config.yaml"), "healthy", "llm", "sk-test-healthy"); err != nil {
		t.Fatalf("SecretSet: %v", err)
	}

	st, bots := runHostUntilReady(t, home)
	if st.State != "running" {
		t.Fatalf("expected running, got %+v", st)
	}
	if len(st.Bots) != 1 || st.Bots[0] != "healthy" {
		t.Fatalf("expected only healthy bot in host status, got %+v", st)
	}
	if err := pingHealthz(opsAddr); err != nil {
		t.Fatalf("ops healthz: %v", err)
	}

	byID := make(map[string]app.BotInfo, len(bots))
	for _, b := range bots {
		byID[b.ID] = b
	}
	if byID["healthy"].State != "running" {
		t.Fatalf("expected healthy running via ops, got %+v", bots)
	}
	broken := byID["broken"]
	if broken.State != "failed" || strings.TrimSpace(broken.LastError) == "" {
		t.Fatalf("expected broken failed with reason via ops, got %+v", broken)
	}
}

func runHostUntilReady(t *testing.T, home string) (Status, []app.BotInfo) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, home, filepath.Join(home, "config.yaml"), io.Discard)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run cleanup error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("timed out waiting for Run to exit")
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	var st Status
	var err error
	for time.Now().Before(deadline) {
		st, err = Probe(context.Background(), home)
		if err == nil && st.State == "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st.State != "running" {
		t.Fatalf("server did not become running: %+v err=%v", st, err)
	}

	pairRes, err := Pair(context.Background(), home, PairRequest{Label: "test"})
	if err != nil || pairRes.Code == "" {
		t.Fatalf("Pair: res=%+v err=%v", pairRes, err)
	}
	token := redeemPair(t, st.OpsAddr, pairRes.Code)
	return st, listOpsBots(t, st.OpsAddr, token)
}

func writeHostConfig(t *testing.T, home, opsAddr string) {
	t.Helper()
	raw := "home_dir: " + home + "\nserver:\n  ops_addr: " + opsAddr + "\n"
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func writeHostBot(t *testing.T, home, id, body string) {
	t.Helper()
	dir := filepath.Join(home, "bot.d")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir bot.d: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".yaml"), []byte(body), 0o600); err != nil {
		t.Fatalf("write bot %s: %v", id, err)
	}
}

func freeTCPAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return addr
}

func pingHealthz(opsAddr string) error {
	resp, err := http.Get("http://" + opsAddr + "/healthz")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return errStatus(resp.StatusCode)
	}
	return nil
}

func redeemPair(t *testing.T, opsAddr, code string) string {
	t.Helper()
	body, _ := json.Marshal(opsapi.PairRedeemRequest{Code: code})
	resp, err := http.Post("http://"+opsAddr+"/v1/ops/pair/exchange", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("pair exchange: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var redeemed opsapi.PairRedeemResponse
	if err := json.NewDecoder(resp.Body).Decode(&redeemed); err != nil {
		t.Fatalf("decode pair: %v", err)
	}
	if resp.StatusCode != http.StatusOK || redeemed.Token == "" {
		t.Fatalf("pair exchange status=%d resp=%+v", resp.StatusCode, redeemed)
	}
	return redeemed.Token
}

func listOpsBots(t *testing.T, opsAddr, token string) []app.BotInfo {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+opsAddr+"/v1/ops/bots", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("list bots: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var payload struct {
		Bots []app.BotInfo `json:"bots"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode bots: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bots status=%d", resp.StatusCode)
	}
	return payload.Bots
}

type statusError int

func (e statusError) Error() string { return http.StatusText(int(e)) }

func errStatus(code int) error { return statusError(code) }

func TestTailLogs(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(LogPath(home), []byte("l1\nl2\nl3\nl4\nl5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := TailLogs(context.Background(), home, 2, false, &buf); err != nil {
		t.Fatalf("TailLogs: %v", err)
	}
	if buf.String() != "l4\nl5\n" {
		t.Fatalf("expected last 2 lines, got %q", buf.String())
	}
}
