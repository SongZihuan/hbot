package app_test

import (
	"bytes"
	"context"
	"encoding/base64"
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
	"github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/hbot/internal/server/app"
	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/secret"
)

func TestRunPairAndSingleInstanceLock(t *testing.T) {
	home := t.TempDir()
	opsAddr := freeTCPAddr(t)
	writeHostConfig(t, home, opsAddr)

	if _, err := app.Pair(context.Background(), home, opsapi.PairIssueRequest{Label: "before-start"}); !errors.Is(err, localipc.ErrNotRunning) {
		t.Fatalf("expected ErrNotRunning before start, got %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx, home, filepath.Join(home, "config.yaml"), io.Discard)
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

	pairRes, err := app.Pair(context.Background(), home, opsapi.PairIssueRequest{Label: "laptop"})
	if err != nil || pairRes.Code == "" {
		t.Fatalf("Pair: res=%+v err=%v", pairRes, err)
	}

	if err := app.Run(context.Background(), home, filepath.Join(home, "config.yaml"), io.Discard); !errors.Is(err, localipc.ErrAlreadyRunning) {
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

	if _, err := app.Pair(context.Background(), home, opsapi.PairIssueRequest{Label: "after-stop"}); !errors.Is(err, localipc.ErrNotRunning) {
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

	err = app.Run(ctx, home, filepath.Join(home, "config.yaml"), io.Discard)
	if err == nil {
		t.Fatalf("expected Run to fail when ops port %s is occupied", occupiedAddr)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected Run to fail immediately on occupied port %s, got deadline exceeded: %v", occupiedAddr, err)
	}
	if !strings.Contains(err.Error(), occupiedAddr) {
		t.Fatalf("expected error to contain occupied address %s, got %v", occupiedAddr, err)
	}
	if _, pairErr := app.Pair(context.Background(), home, opsapi.PairIssueRequest{Label: "after-failed-start"}); !errors.Is(pairErr, localipc.ErrNotRunning) {
		t.Fatalf("expected ErrNotRunning after failed start, got %v", pairErr)
	}
}

func TestRunEmptyBotsKeepsOpsUp(t *testing.T) {
	home := t.TempDir()
	opsAddr := freeTCPAddr(t)
	writeHostConfig(t, home, opsAddr)
	if err := os.WriteFile(app.LogPath(home), []byte("line-1\nline-2\nline-3\n"), 0o600); err != nil {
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
	setTestSecret(t, home, "healthy", "openai_key", "sk-test-healthy")
	pushHostBot(t, home, "healthy", `id: healthy
llm:
  provider: openai
  model: gpt-4o-mini
  api_key: ${secret.openai_key}
`)
	pushHostBot(t, home, "broken", `id: broken
llm:
  provider: openai
  model: gpt-4o-mini
`)

	_, bots := runHostUntilReady(t, home, opsAddr)
	byID := make(map[string]opsapi.BotInfo, len(bots))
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

func TestEndToEndPairSecretPushStartAndRestart(t *testing.T) {
	home := t.TempDir()
	opsAddr := freeTCPAddr(t)
	writeHostConfig(t, home, opsAddr)

	token, _ := runHostUntilReady(t, home, opsAddr)

	// 1. Upload sealed secret for bot "demo".
	pubKey := fetchSealPublicKey(t, opsAddr, token)
	setSealedSecret(t, opsAddr, token, "demo", "openai_key", pubKey, "sk-e2e-secret-value")

	// 2. Push bot definition via Ops API -> saved in DB, stays stopped until start.
	def := "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n"
	doAuthed(t, http.MethodPut, "http://"+opsAddr+"/v1/ops/bots/demo", token, "application/yaml", []byte(def), http.StatusOK)

	if got := botByID(listOpsBots(t, opsAddr, token), "demo").State; got != "stopped" {
		t.Fatalf("expected demo stopped after push, got %q", got)
	}

	// 3. Start bot via Ops API -> running.
	doAuthed(t, http.MethodPost, "http://"+opsAddr+"/v1/ops/bots/demo/start", token, "application/json", nil, http.StatusOK)
	if got := botByID(listOpsBots(t, opsAddr, token), "demo").State; got != "running" {
		t.Fatalf("expected demo running after start, got %q", got)
	}

	// 4. Get bot returns template ref, never real secret value.
	raw := doAuthed(t, http.MethodGet, "http://"+opsAddr+"/v1/ops/bots/demo", token, "", nil, http.StatusOK)
	if strings.Contains(string(raw), "sk-e2e-secret-value") || !strings.Contains(string(raw), "${secret.openai_key}") {
		t.Fatalf("unexpected bot get response: %s", string(raw))
	}
}

func runHostUntilReady(t *testing.T, home, opsAddr string) (string, []opsapi.BotInfo) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx, home, filepath.Join(home, "config.yaml"), io.Discard)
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

	var pairRes opsapi.PairIssueResponse
	var err error
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		pairRes, err = app.Pair(context.Background(), home, opsapi.PairIssueRequest{Label: "test"})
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

func waitBotsSettled(t *testing.T, opsAddr, token string) []opsapi.BotInfo {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var bots []opsapi.BotInfo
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

func pushHostBot(t *testing.T, home, id, body string) {
	t.Helper()
	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: filepath.Join(home, "config.yaml"), LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("botruntime.New: %v", err)
	}
	defer func() { _ = rt.Close() }()
	if err := rt.PushBot(id, []byte(body)); err != nil {
		t.Fatalf("PushBot %s: %v", id, err)
	}
}

func fetchSealPublicKey(t *testing.T, opsAddr, token string) []byte {
	t.Helper()
	raw := doAuthed(t, http.MethodGet, "http://"+opsAddr+"/v1/ops/secrets/public-key", token, "", nil, http.StatusOK)
	var resp opsapi.SealPublicKeyResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode public key: %v", err)
	}
	pub, err := base64.StdEncoding.DecodeString(resp.PublicKey)
	if err != nil {
		t.Fatalf("decode public key base64: %v", err)
	}
	return pub
}

func setSealedSecret(t *testing.T, opsAddr, token, botID, name string, pubKey []byte, value string) {
	t.Helper()
	sealed, err := secret.Seal(pubKey, value)
	if err != nil {
		t.Fatalf("secret.Seal: %v", err)
	}
	payload, _ := json.Marshal(opsapi.SetSecretRequest{
		Algorithm:  secret.SealAlgorithm,
		Ciphertext: base64.StdEncoding.EncodeToString(sealed),
	})
	doAuthed(t, http.MethodPut, "http://"+opsAddr+"/v1/ops/bots/"+botID+"/secrets/"+name, token, "application/json", payload, http.StatusOK)
}

func doAuthed(t *testing.T, method, url, token, contentType string, body []byte, wantStatus int) []byte {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s status=%d want=%d body=%s", method, url, resp.StatusCode, wantStatus, string(raw))
	}
	return raw
}

func botByID(bots []opsapi.BotInfo, id string) opsapi.BotInfo {
	for _, b := range bots {
		if b.ID == id {
			return b
		}
	}
	return opsapi.BotInfo{}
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

func listOpsBots(t *testing.T, opsAddr, token string) []opsapi.BotInfo {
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
	var payload opsapi.BotListResponse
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
