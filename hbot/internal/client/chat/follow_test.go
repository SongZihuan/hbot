package chat

import (
	"context"
	"fmt"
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
		if err != nil {
			t.Fatalf("cancel during reconnect: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel during reconnect wait did not return")
	}
}

func TestFollowCatchUpRetryKeepsLaterPages(t *testing.T) {
	fake := startFake(t)
	fake.pageLimit = 2
	fake.seed("hbot", "alice", "before", "m-before")

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: &lockedBuffer{}}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	waitForOutput(t, out, "before", 5*time.Second)

	addr := fake.addr()
	fake.shutdown()
	time.Sleep(400 * time.Millisecond)
	for i, text := range []string{"gap-one", "gap-two", "gap-three", "gap-four", "gap-five"} {
		fake.seed("hbot", "alice", text, fmt.Sprintf("gap-%d", i+1))
	}
	fake.dropHistoryAfter = 1
	if err := fake.listen(addr); err != nil {
		t.Fatalf("relisten: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		got := out.String()
		if strings.Contains(got, "gap-five") {
			for _, want := range []string{"gap-one", "gap-two", "gap-three", "gap-four", "gap-five"} {
				if strings.Count(got, want) != 1 {
					t.Fatalf("catch-up retry lost or duplicated %q: %q", want, got)
				}
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("Tail follow: %v", err)
			}
			return
		}
		select {
		case err := <-done:
			t.Fatalf("Tail exited during catch-up retry: %v out=%q", err, got)
		default:
		}
		time.Sleep(40 * time.Millisecond)
	}
	cancel()
	t.Fatalf("catch-up retry missed later pages: %q", out.String())
}

func TestFollowQuietReconnectKeepsCatchUpCursor(t *testing.T) {
	fake := startFake(t)
	fake.seed("hbot", "alice", "before", "m-before")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	errOut := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: errOut}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	waitForOutput(t, out, "before", 5*time.Second)

	addr := fake.addr()
	fake.shutdown()
	time.Sleep(400 * time.Millisecond)
	if err := fake.listen(addr); err != nil {
		t.Fatalf("relisten: %v", err)
	}
	waitForOutput(t, errOut, "chat: reconnected", 6*time.Second)

	fake.shutdown()
	time.Sleep(400 * time.Millisecond)
	for i := 0; i < 101; i++ {
		fake.seed("hbot", "alice", fmt.Sprintf("late-%03d", i), fmt.Sprintf("late-%03d", i))
	}
	if err := fake.listen(addr); err != nil {
		t.Fatalf("second relisten: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		got := out.String()
		if strings.Contains(got, "late-000") && strings.Contains(got, "late-100") {
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("Tail follow: %v", err)
			}
			return
		}
		select {
		case err := <-done:
			t.Fatalf("Tail exited after quiet reconnect: %v out=%q", err, got)
		default:
		}
		time.Sleep(40 * time.Millisecond)
	}
	cancel()
	t.Fatalf("quiet reconnect lost catch-up cursor: %q", out.String())
}

func TestFollowLiveMessagesAdvanceCatchUpCursor(t *testing.T) {
	fake := startFake(t)

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: &lockedBuffer{}}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(out.String(), "live-one") {
		fake.deliverLive("hbot", "alice", "live-one", "live-one")
		time.Sleep(40 * time.Millisecond)
	}
	waitForOutput(t, out, "live-one", time.Second)

	addr := fake.addr()
	fake.shutdown()
	time.Sleep(300 * time.Millisecond)
	for i := 0; i < 101; i++ {
		fake.seed("hbot", "alice", fmt.Sprintf("gap-%03d", i), fmt.Sprintf("gap-%03d", i))
	}
	if err := fake.listen(addr); err != nil {
		t.Fatalf("relisten: %v", err)
	}

	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		got := out.String()
		if strings.Contains(got, "gap-000") && strings.Contains(got, "gap-100") {
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("Tail follow: %v", err)
			}
			return
		}
		select {
		case err := <-done:
			t.Fatalf("Tail exited after live follow: %v out=%q", err, got)
		default:
		}
		time.Sleep(40 * time.Millisecond)
	}
	cancel()
	t.Fatalf("live follow did not catch up full gap: %q", out.String())
}

func TestFollowOlderLiveMessageKeepsCatchUpCursor(t *testing.T) {
	fake := startFake(t)
	fake.timeOnly = true
	fake.seedAt("hbot", "alice", "newer-live", "", "2026-01-02T00:00:02.000Z")

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: &lockedBuffer{}}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	waitForOutput(t, out, "newer-live", 5*time.Second)

	fake.deliverLiveAt("hbot", "alice", "older-live", "", "2026-01-02T00:00:01.000Z")
	waitForOutput(t, out, "older-live", 5*time.Second)

	addr := fake.addr()
	fake.shutdown()
	time.Sleep(300 * time.Millisecond)
	fake.seedAt("hbot", "alice", "gap-after", "", "2026-01-02T00:00:03.000Z")
	if err := fake.listen(addr); err != nil {
		t.Fatalf("relisten: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		got := out.String()
		if strings.Contains(got, "gap-after") {
			if strings.Count(got, "newer-live") != 1 {
				t.Fatalf("older live message rewound catch-up cursor: %q", got)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("Tail follow: %v", err)
			}
			return
		}
		select {
		case err := <-done:
			t.Fatalf("Tail exited after older live message: %v out=%q", err, got)
		default:
		}
		time.Sleep(40 * time.Millisecond)
	}
	cancel()
	t.Fatalf("older live message lost catch-up: %q", out.String())
}

func TestFollowInterruptedHistoryDoesNotSkip(t *testing.T) {
	fake := startFake(t)
	fake.pageLimit = 1
	fake.historyDelay = 400 * time.Millisecond
	fake.liveDuringHistory = "live-now"
	fake.seed("hbot", "alice", "before", "m-before")
	fake.seed("hbot", "alice", "mid", "m-mid")
	fake.seed("hbot", "alice", "tailmsg", "m-tail")

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: &lockedBuffer{}}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	waitForOutput(t, out, "before", 5*time.Second)
	addr := fake.addr()
	fake.shutdown()
	time.Sleep(300 * time.Millisecond)
	fake.historyDelay = 0
	fake.liveDuringHistory = ""
	if err := fake.listen(addr); err != nil {
		t.Fatalf("relisten: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		got := out.String()
		if strings.Contains(got, "mid") && strings.Contains(got, "tailmsg") {
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("Tail follow: %v", err)
			}
			return
		}
		select {
		case err := <-done:
			t.Fatalf("Tail exited after interrupted history: %v out=%q", err, got)
		default:
		}
		time.Sleep(40 * time.Millisecond)
	}
	cancel()
	t.Fatalf("interrupted history skipped messages: %q", out.String())
}

func TestFollowHistoryCancelReturnsSuccess(t *testing.T) {
	fake := startFake(t)
	fake.historyDelay = 2 * time.Second
	fake.seed("hbot", "alice", "before", "m-before")

	ctx, cancel := context.WithCancel(context.Background())
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: &lockedBuffer{}, Err: &lockedBuffer{}}
	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	time.Sleep(200 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cancel during history: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel during history did not return")
	}
}

func TestFollowRecoversWhenHistoryDisconnects(t *testing.T) {
	fake := startFake(t)
	fake.historyDelay = 800 * time.Millisecond
	fake.seed("hbot", "alice", "before", "m-before")

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: &lockedBuffer{}}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	time.Sleep(200 * time.Millisecond)
	addr := fake.addr()
	fake.shutdown()
	time.Sleep(400 * time.Millisecond)
	fake.historyDelay = 0
	if err := fake.listen(addr); err != nil {
		t.Fatalf("relisten: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		fake.deliverLive("hbot", "alice", "after-history-drop", "m-after-hist")
		if strings.Contains(out.String(), "after-history-drop") {
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("Tail follow: %v", err)
			}
			return
		}
		select {
		case err := <-done:
			t.Fatalf("Tail aborted after history disconnect: %v out=%q", err, out.String())
		default:
		}
		time.Sleep(40 * time.Millisecond)
	}
	cancel()
	t.Fatalf("follow did not recover from history disconnect: %q", out.String())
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
