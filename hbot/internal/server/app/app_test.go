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
	"github.com/gofrs/flock"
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
	// 预先将两个 Bot 标为期望运行，以验证服务端重启时故障隔离不会影响健康 Bot 与 Ops。
	startHostBotExpectResult(t, home, "healthy")
	startHostBotExpectResult(t, home, "broken")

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

	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	go func() {
		done1 <- app.Run(ctx1, home, filepath.Join(home, "config.yaml"), io.Discard)
	}()
	stopped1 := false
	t.Cleanup(func() {
		cancel1()
		if stopped1 {
			return
		}
		select {
		case err := <-done1:
			if err != nil {
				t.Errorf("Run 1 cleanup error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("timed out waiting for Run 1 to exit")
		}
	})
	waitOpsReady(t, opsAddr)
	token := pairAndRedeem(t, home, opsAddr)

	// 1. 为 demo 与 idle 上传密文密钥。
	pubKey := fetchSealPublicKey(t, opsAddr, token)
	setSealedSecret(t, opsAddr, token, "demo", "openai_key", pubKey, "sk-e2e-secret-value")
	setSealedSecret(t, opsAddr, token, "idle", "openai_key", pubKey, "sk-e2e-idle-value")

	// 2. 通过 Ops API 推送 Bot 定义：存入数据库后默认保持 stopped。
	def := "id: demo\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n"
	doAuthed(t, http.MethodPut, "http://"+opsAddr+"/v1/ops/bots/demo", token, "application/yaml", []byte(def), http.StatusOK)
	idleDef := "id: idle\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n"
	doAuthed(t, http.MethodPut, "http://"+opsAddr+"/v1/ops/bots/idle", token, "application/yaml", []byte(idleDef), http.StatusOK)

	if got := botByID(listOpsBots(t, opsAddr, token), "demo").State; got != "stopped" {
		t.Fatalf("expected demo stopped after push, got %q", got)
	}

	// 3. 启动 demo，idle 保持未启动。
	doAuthed(t, http.MethodPost, "http://"+opsAddr+"/v1/ops/bots/demo/start", token, "application/json", nil, http.StatusOK)
	if got := botByID(listOpsBots(t, opsAddr, token), "demo").State; got != "running" {
		t.Fatalf("expected demo running after start, got %q", got)
	}

	// 4. 查询定义应返回模板引用，不得泄露真实密钥。
	raw := doAuthed(t, http.MethodGet, "http://"+opsAddr+"/v1/ops/bots/demo", token, "", nil, http.StatusOK)
	if strings.Contains(string(raw), "sk-e2e-secret-value") || !strings.Contains(string(raw), "${secret.openai_key}") {
		t.Fatalf("unexpected bot get response: %s", string(raw))
	}

	// 5. 关闭并重启宿主服务，验证期望运行的 demo 恢复运行而未启动的 idle 保持停止。
	cancel1()
	stopped1 = true
	select {
	case err := <-done1:
		if err != nil {
			t.Fatalf("Run 1 exited with error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Run 1 to exit")
	}

	token2, _ := runHostUntilReady(t, home, opsAddr)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if botByID(listOpsBots(t, opsAddr, token2), "demo").State == "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	botsAfter := listOpsBots(t, opsAddr, token2)
	if got := botByID(botsAfter, "demo").State; got != "running" {
		t.Fatalf("expected demo recovered to running after restart, got %+v", botsAfter)
	}
	if got := botByID(botsAfter, "idle").State; got != "stopped" {
		t.Fatalf("expected idle to remain stopped after restart, got %+v", botsAfter)
	}
	rawAfter := doAuthed(t, http.MethodGet, "http://"+opsAddr+"/v1/ops/bots/demo", token2, "", nil, http.StatusOK)
	if strings.Contains(string(rawAfter), "sk-e2e-secret-value") || !strings.Contains(string(rawAfter), "${secret.openai_key}") {
		t.Fatalf("unexpected bot get response after restart: %s", string(rawAfter))
	}
}

func TestOpsDynamicAddStopRestartDeleteAndCleanExit(t *testing.T) {
	home := t.TempDir()
	opsAddr := freeTCPAddr(t)
	writeHostConfig(t, home, opsAddr)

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
	token := pairAndRedeem(t, home, opsAddr)
	pubKey := fetchSealPublicKey(t, opsAddr, token)
	setSealedSecret(t, opsAddr, token, "alpha", "openai_key", pubKey, "sk-alpha-test")
	setSealedSecret(t, opsAddr, token, "beta", "openai_key", pubKey, "sk-beta-test")

	alphaDef := "id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n"
	betaDef := "id: beta\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n"
	doAuthed(t, http.MethodPut, "http://"+opsAddr+"/v1/ops/bots/alpha", token, "application/yaml", []byte(alphaDef), http.StatusOK)
	doAuthed(t, http.MethodPut, "http://"+opsAddr+"/v1/ops/bots/beta", token, "application/yaml", []byte(betaDef), http.StatusOK)

	doAuthed(t, http.MethodPost, "http://"+opsAddr+"/v1/ops/bots/alpha/start", token, "application/json", nil, http.StatusOK)
	doAuthed(t, http.MethodPost, "http://"+opsAddr+"/v1/ops/bots/beta/start", token, "application/json", nil, http.StatusOK)
	betaStarted := botByID(listOpsBots(t, opsAddr, token), "beta").StartedAt

	doAuthed(t, http.MethodPost, "http://"+opsAddr+"/v1/ops/bots/alpha/restart", token, "application/json", nil, http.StatusOK)
	if got := botByID(listOpsBots(t, opsAddr, token), "alpha").State; got != "running" {
		t.Fatalf("expected alpha running after restart, got %q", got)
	}
	if got := botByID(listOpsBots(t, opsAddr, token), "beta"); got.State != "running" || !got.StartedAt.Equal(betaStarted) {
		t.Fatalf("expected beta unaffected after alpha restart, got %+v", got)
	}

	doAuthed(t, http.MethodPost, "http://"+opsAddr+"/v1/ops/bots/alpha/stop", token, "application/json", nil, http.StatusOK)
	if got := botByID(listOpsBots(t, opsAddr, token), "alpha").State; got != "stopped" {
		t.Fatalf("expected alpha stopped, got %q", got)
	}

	doAuthed(t, http.MethodDelete, "http://"+opsAddr+"/v1/ops/bots/alpha", token, "", nil, http.StatusOK)
	if got := botByID(listOpsBots(t, opsAddr, token), "alpha").ID; got != "" {
		t.Fatalf("expected alpha removed, got %+v", got)
	}
	if got := botByID(listOpsBots(t, opsAddr, token), "beta"); got.State != "running" || !got.StartedAt.Equal(betaStarted) {
		t.Fatalf("expected beta still running after alpha delete, got %+v", got)
	}

	cancel()
	stopped = true
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("expected clean exit nil error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for host exit")
	}

	if _, err := app.Pair(context.Background(), home, opsapi.PairIssueRequest{Label: "after-exit"}); !errors.Is(err, localipc.ErrNotRunning) {
		t.Fatalf("expected ErrNotRunning after exit, got %v", err)
	}
	betaLock := flock.New(filepath.Join(home, "bots", "beta", ".lock"))
	locked, err := betaLock.TryLock()
	if err != nil || !locked {
		t.Fatalf("expected beta lock released after host exit: locked=%v err=%v", locked, err)
	}
	_ = betaLock.Unlock()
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
	token := pairAndRedeem(t, home, opsAddr)
	return token, waitBotsSettled(t, opsAddr, token)
}

func pairAndRedeem(t *testing.T, home, opsAddr string) string {
	t.Helper()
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
	return redeemPair(t, opsAddr, pairRes.Code)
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

func startHostBotExpectResult(t *testing.T, home, id string) {
	t.Helper()
	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: filepath.Join(home, "config.yaml"), LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("botruntime.New: %v", err)
	}
	defer func() { _ = rt.Close() }()
	// 启动失败也会持久化期望状态 running，供重启后验证故障隔离。
	_ = rt.StartBot(id)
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
