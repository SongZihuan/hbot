package host

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
