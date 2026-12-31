package chat

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestFollowReconnectsAfterRefusedRetry(t *testing.T) {
	fake := startFake(t)
	fake.seed("hbot", "alice", "before", "m-before")

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	errOut := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: errOut}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	waitForOutput(t, out, "before", 5*time.Second)

	addr := fake.addr()
	fake.shutdown()
	// Keep the port closed long enough for the first reconnect to be refused.
	time.Sleep(2500 * time.Millisecond)

	fake.seed("hbot", "alice", "during-down", "m-during")
	if err := fake.listen(addr); err != nil {
		t.Fatalf("relisten: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		fake.deliverLive("hbot", "alice", "after-restart", "m-after")
		got := out.String()
		if strings.Contains(got, "during-down") && strings.Contains(got, "after-restart") {
			if strings.Count(got, "during-down") != 1 || strings.Count(got, "after-restart") != 1 {
				t.Fatalf("follow duplicated recovered messages: %q", got)
			}
			if strings.Contains(got, "Error, disconnected") || strings.Contains(got, "Error while reconnecting") {
				t.Fatalf("reconnect logs leaked to stdout: %q", got)
			}
			if strings.TrimSpace(errOut.String()) == "" {
				t.Fatal("reconnect notice missing from stderr")
			}
			cancel()
			if err := <-done; err != nil && !strings.Contains(err.Error(), "context canceled") {
				t.Fatalf("Tail follow: %v", err)
			}
			return
		}
		select {
		case err := <-done:
			t.Fatalf("Tail exited during restart: %v out=%q errOut=%q", err, got, errOut.String())
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	err := <-done
	t.Fatalf("follow did not resume with catch-up: out=%q errOut=%q tailErr=%v", out.String(), errOut.String(), err)
}

func TestFollowReconnectWithoutHistoryStillReceivesLive(t *testing.T) {
	fake := startFake(t)
	fake.noHistory = true
	fake.liveOnWelcome = "before-live"

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	errOut := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: errOut}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	waitForOutput(t, out, "before-live", 5*time.Second)

	addr := fake.addr()
	fake.liveOnWelcome = ""
	fake.shutdown()
	time.Sleep(400 * time.Millisecond)
	if err := fake.listen(addr); err != nil {
		t.Fatalf("relisten: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		fake.deliverLive("hbot", "alice", "after-live", "m-after-live")
		if strings.Contains(out.String(), "after-live") {
			cancel()
			if err := <-done; err != nil && !strings.Contains(err.Error(), "context canceled") {
				t.Fatalf("Tail follow: %v", err)
			}
			return
		}
		select {
		case err := <-done:
			t.Fatalf("Tail exited during restart: %v out=%q", err, out.String())
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	err := <-done
	t.Fatalf("base IRC follow did not resume: out=%q err=%v", out.String(), err)
}

func TestFollowReconnectGivesUpWithError(t *testing.T) {
	restore := shortenFollowRetry(t, 30*time.Millisecond, 60*time.Millisecond, 4)
	defer restore()
	fake := startFake(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	errOut := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: errOut}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	time.Sleep(300 * time.Millisecond)
	fake.shutdown()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("follow hung or returned success after unrecovered disconnect")
		}
		if !strings.Contains(err.Error(), "reconnect") {
			t.Fatalf("expected reconnect error, got %v", err)
		}
	case <-ctx.Done():
		t.Fatal("follow stayed hung after server stayed down")
	}
}

func TestFollowReconnectCancelDuringBackoff(t *testing.T) {
	restore := shortenFollowRetry(t, 200*time.Millisecond, 200*time.Millisecond, 6)
	defer restore()
	fake := startFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	out := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: &lockedBuffer{}}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	time.Sleep(300 * time.Millisecond)
	fake.shutdown()
	time.Sleep(150 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil && !strings.Contains(err.Error(), "context canceled") {
			t.Fatalf("cancel during reconnect: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel during reconnect wait did not return")
	}
}

func shortenFollowRetry(t *testing.T, minDelay, maxDelay time.Duration, limit int) func() {
	t.Helper()
	oldMin, oldMax, oldLimit := followRetryMin, followRetryMax, followRetryLimit
	followRetryMin, followRetryMax, followRetryLimit = minDelay, maxDelay, limit
	return func() {
		followRetryMin, followRetryMax, followRetryLimit = oldMin, oldMax, oldLimit
	}
}

func waitForOutput(t *testing.T, out *lockedBuffer, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(out.String(), want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("missing %q in %q", want, out.String())
}
