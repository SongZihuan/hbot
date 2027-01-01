package serverhost_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/localipc"
	"github.com/SongZihuan/hbot/hbot/internal/common/opsproto"
	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/serverhost"
)

func TestRunPairAndSingleInstanceLock(t *testing.T) {
	home := t.TempDir()
	opsAddr := freeTCPAddr(t)
	writeHostConfig(t, home, opsAddr)

	if _, err := serverhost.Pair(context.Background(), home, opsproto.PairIssueRequest{Label: "before-start"}); !errors.Is(err, localipc.ErrNotRunning) {
		t.Fatalf("expected ErrNotRunning before start, got %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serverhost.Run(ctx, home, filepath.Join(home, "config.yaml"), io.Discard)
	}()
	stopped := false
	t.Cleanup(func() {
		cancel()
		if stopped {
			return
		}
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run cleanup error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("timed out waiting for Run to exit")
		}
	})

	waitOpsReady(t, opsAddr)

	pairRes, err := serverhost.Pair(context.Background(), home, opsproto.PairIssueRequest{Label: "laptop"})
	if err != nil || pairRes.Code == "" {
		t.Fatalf("Pair: res=%+v err=%v", pairRes, err)
	}

	if err := serverhost.Run(context.Background(), home, filepath.Join(home, "config.yaml"), io.Discard); !errors.Is(err, localipc.ErrAlreadyRunning) {
		t.Fatalf("expected ErrAlreadyRunning for second instance, got %v", err)
	}

	cancel()
	stopped = true
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run exited with error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Run to exit")
	}

	if _, err := serverhost.Pair(context.Background(), home, opsproto.PairIssueRequest{Label: "after-stop"}); !errors.Is(err, localipc.ErrNotRunning) {
		t.Fatalf("expected ErrNotRunning after stop, got %v", err)
	}
}

func TestRunFailsWhenOpsPortOccupied(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen occupied port: %v", err)
	}
	defer func() { _ = ln.Close() }()
	occupiedAddr := ln.Addr().String()

	home := t.TempDir()
	writeHostConfig(t, home, occupiedAddr)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err = serverhost.Run(ctx, home, filepath.Join(home, "config.yaml"), io.Discard)
	if err == nil {
		t.Fatalf("expected Run to fail when ops port %s is occupied", occupiedAddr)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected Run to fail immediately on occupied port %s, got deadline exceeded: %v", occupiedAddr, err)
	}
	if !strings.Contains(err.Error(), occupiedAddr) {
		t.Fatalf("expected error to contain occupied address %s, got %v", occupiedAddr, err)
	}
	if _, pairErr := serverhost.Pair(context.Background(), home, opsproto.PairIssueRequest{Label: "after-failed-start"}); !errors.Is(pairErr, localipc.ErrNotRunning) {
		t.Fatalf("expected ErrNotRunning after failed start, got %v", pairErr)
	}
}

func TestRunEmptyBotsKeepsOpsUp(t *testing.T) {
	home := t.TempDir()
	opsAddr := freeTCPAddr(t)
	writeHostConfig(t, home, opsAddr)
	if err := os.WriteFile(serverhost.LogPath(home), []byte("line-1\nline-2\nline-3\n"), 0o600); err != nil {
		t.Fatalf("write log: %v", err)
	}

	token, bots := runHostUntilReady(t, home, opsAddr)
	if len(bots) != 0 {
		t.Fatalf("expected empty ops bot list, got %+v", bots)
	}

	logs := fetchOpsLogs(t, opsAddr, token, 2)
	if logs != "line-2\nline-3\n" {
		t.Fatalf("expected last 2 log lines, got %q", logs)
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
	setTestSecret(t, home, "healthy", "llm", "sk-test-healthy")

	_, bots := runHostUntilReady(t, home, opsAddr)
	byID := make(map[string]opsproto.BotInfo, len(bots))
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

func runHostUntilReady(t *testing.T, home, opsAddr string) (string, []opsproto.BotInfo) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serverhost.Run(ctx, home, filepath.Join(home, "config.yaml"), io.Discard)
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

	waitOpsReady(t, opsAddr)

	var pairRes opsproto.PairIssueResponse
	var err error
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		pairRes, err = serverhost.Pair(context.Background(), home, opsproto.PairIssueRequest{Label: "test"})
		if err == nil && pairRes.Code != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || pairRes.Code == "" {
		t.Fatalf("Pair: res=%+v err=%v", pairRes, err)
	}

	token := redeemPair(t, opsAddr, pairRes.Code)
	return token, waitBotsSettled(t, opsAddr, token)
}

func waitOpsReady(t *testing.T, opsAddr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := pingHealthz(opsAddr); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("ops healthz at %s did not become ready", opsAddr)
}

func waitBotsSettled(t *testing.T, opsAddr, token string) []opsproto.BotInfo {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var bots []opsproto.BotInfo
	for time.Now().Before(deadline) {
		bots = listOpsBots(t, opsAddr, token)
		settled := true
		for _, b := range bots {
			if b.State != "running" && b.State != "failed" {
				settled = false
				break
			}
		}
		if settled {
			return bots
		}
		time.Sleep(20 * time.Millisecond)
	}
	return bots
}

func setTestSecret(t *testing.T, home, botID, scope, value string) {
	t.Helper()
	store, err := botruntime.OpenSecretStore(home)
	if err != nil {
		t.Fatalf("OpenSecretStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err := store.Set(botID, scope, value); err != nil {
		t.Fatalf("store.Set(%s, %s): %v", botID, scope, err)
	}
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
	body, _ := json.Marshal(opsproto.PairRedeemRequest{Code: code})
	resp, err := http.Post("http://"+opsAddr+"/v1/ops/pair/exchange", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("pair exchange: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var redeemed opsproto.PairRedeemResponse
	if err := json.NewDecoder(resp.Body).Decode(&redeemed); err != nil {
		t.Fatalf("decode pair: %v", err)
	}
	if resp.StatusCode != http.StatusOK || redeemed.Token == "" {
		t.Fatalf("pair exchange status=%d resp=%+v", resp.StatusCode, redeemed)
	}
	return redeemed.Token
}

func listOpsBots(t *testing.T, opsAddr, token string) []opsproto.BotInfo {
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
	var payload opsproto.BotListResponse
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode bots: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bots status=%d", resp.StatusCode)
	}
	return payload.Bots
}

func fetchOpsLogs(t *testing.T, opsAddr, token string, lines int) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+opsAddr+"/v1/ops/logs?lines="+strconv.Itoa(lines), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get logs: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read logs: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get logs status=%d body=%q", resp.StatusCode, string(raw))
	}
	return string(raw)
}

type statusError int

func (e statusError) Error() string { return http.StatusText(int(e)) }

func errStatus(code int) error { return statusError(code) }
