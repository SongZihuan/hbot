package irc

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSendSucceedsWhenTargetOnline(t *testing.T) {
	fake := startFakeIRC(t)
	svc, ctx, cancel := startSendTestService(t, fake)
	defer cancel()

	alice := dialPeer(t, fake.addr(), "alice")
	defer alice.close()

	waitSendOK(t, ctx, svc, "alice", "hello online")
	msg, err := svc.Send(ctx, "alice", "hello online again")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if msg.Nick != "alice" || msg.Lines != 1 {
		t.Fatalf("unexpected send result: %+v", msg)
	}
	if !fake.waitInbox("alice", "hello online again", 2*time.Second) {
		t.Fatal("alice did not receive hello online again")
	}
}

func TestSendReturnsErrorWhenNickMissing(t *testing.T) {
	fake := startFakeIRC(t)
	svc, ctx, cancel := startSendTestService(t, fake)
	defer cancel()

	waitConnected(t, ctx, svc)

	_, err := svc.Send(ctx, "ghost", "lost reminder")
	if err == nil {
		t.Fatal("expected error for missing nick")
	}
	if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "ERR_NOSUCHNICK") {
		t.Fatalf("expected 401 ERR_NOSUCHNICK, got %v", err)
	}
}

func TestSendMultilineBlankLineSucceedsWhenServerRejectsEmptyPrivmsg(t *testing.T) {
	fake := startFakeIRC(t)
	svc, ctx, cancel := startSendTestService(t, fake)
	defer cancel()

	alice := dialPeer(t, fake.addr(), "alice")
	defer alice.close()
	waitSendOK(t, ctx, svc, "alice", "warmup")

	msg, err := svc.Send(ctx, "alice", "first\n\nsecond")
	if err != nil {
		t.Fatalf("multiline send with blank line failed: %v", err)
	}
	if msg.Nick != "alice" || msg.Lines != 3 {
		t.Fatalf("unexpected send result: %+v", msg)
	}
	if !fake.waitInbox("alice", "first", 2*time.Second) || !fake.waitInbox("alice", "second", 2*time.Second) {
		t.Fatal("alice did not receive both non-empty lines")
	}
}

func TestSendBlankLineDoesNotFailConcurrentOnlineSend(t *testing.T) {
	fake := startFakeIRC(t)
	svc, ctx, cancel := startSendTestService(t, fake)
	defer cancel()

	alice := dialPeer(t, fake.addr(), "alice")
	defer alice.close()
	bob := dialPeer(t, fake.addr(), "bob")
	defer bob.close()
	waitSendOK(t, ctx, svc, "alice", "warmup-alice")
	waitSendOK(t, ctx, svc, "bob", "warmup-bob")

	errCh := make(chan error, 1)
	go func() {
		_, err := svc.Send(ctx, "alice", "hello\n\nworld")
		errCh <- err
	}()
	msg, err := svc.Send(ctx, "bob", "still here")
	if err != nil {
		t.Fatalf("concurrent online send failed: %v", err)
	}
	if msg.Nick != "bob" {
		t.Fatalf("unexpected nick: %+v", msg)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("multiline send with blank line failed: %v", err)
	}
}

func TestSendReturnsErrorWhenChannelMissing(t *testing.T) {
	fake := startFakeIRC(t)
	svc, ctx, cancel := startSendTestService(t, fake)
	defer cancel()

	waitConnected(t, ctx, svc)

	_, err := svc.Send(ctx, "#missing", "channel message")
	if err == nil {
		t.Fatal("expected error for missing channel")
	}
	if !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "ERR_NOSUCHCHANNEL") {
		t.Fatalf("expected 403 ERR_NOSUCHCHANNEL, got %v", err)
	}
}

func TestSendReturnsErrorWhenCannotSendToChan(t *testing.T) {
	fake := startFakeIRC(t)
	svc, ctx, cancel := startSendTestService(t, fake)
	defer cancel()

	waitConnected(t, ctx, svc)

	_, err := svc.Send(ctx, "#nowhere", "channel message")
	if err == nil {
		t.Fatal("expected error for cannot send to channel")
	}
	if !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "ERR_CANNOTSENDTOCHAN") {
		t.Fatalf("expected 404 ERR_CANNOTSENDTOCHAN, got %v", err)
	}
}

func TestSendSucceedsWhenNoErrorInAckWindow(t *testing.T) {
	fake := startFakeIRC(t)
	fake.silentSendErrors = true
	svc, ctx, cancel := startSendTestService(t, fake)
	defer cancel()

	waitConnected(t, ctx, svc)

	start := time.Now()
	msg, err := svc.Send(ctx, "ghost", "no numeric reply")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("expected success when ack window has no error, got %v", err)
	}
	if msg.Nick != "ghost" || msg.Lines != 1 {
		t.Fatalf("unexpected send result: %+v", msg)
	}
	if elapsed < 50*time.Millisecond {
		t.Fatalf("returned before ack window elapsed: %s", elapsed)
	}
}

func TestSendMissingNickDoesNotFailConcurrentOnlineSend(t *testing.T) {
	fake := startFakeIRC(t)
	svc, ctx, cancel := startSendTestService(t, fake)
	defer cancel()

	alice := dialPeer(t, fake.addr(), "alice")
	defer alice.close()
	waitSendOK(t, ctx, svc, "alice", "warmup")

	errCh := make(chan error, 1)
	go func() {
		_, err := svc.Send(ctx, "ghost", "missing")
		errCh <- err
	}()
	msg, err := svc.Send(ctx, "alice", "still here")
	if err != nil {
		t.Fatalf("online send failed: %v", err)
	}
	if msg.Nick != "alice" {
		t.Fatalf("unexpected nick: %+v", msg)
	}
	if err := <-errCh; err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected concurrent missing nick to fail with 401, got %v", err)
	}
}

func TestMCPSendMessageReportsMissingNick(t *testing.T) {
	fake := startFakeIRC(t)
	svc, err := NewService(Config{
		Addr:           fake.addr(),
		Nick:           "hbot",
		ReconnectFreq:  150 * time.Millisecond,
		SendAckTimeout: 80 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(svc)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	c1, c2 := net.Pipe()
	done := make(chan error, 1)
	go func() {
		defer func() { _ = c1.Close() }()
		done <- srv.ServeStream(ctx, c1)
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1.0.0"}, nil)
	cs, err := client.Connect(ctx, &mcp.IOTransport{Reader: c2, Writer: c2}, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer func() { _ = cs.Close() }()

	waitConnected(t, ctx, svc)

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "send_message",
		Arguments: map[string]any{"nick": "ghost", "text": "lost reminder"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res == nil || !res.IsError {
		t.Fatalf("expected tool error for missing nick, got %+v", res)
	}
	text := ""
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	if !strings.Contains(text, "401") {
		t.Fatalf("tool error missing 401: %q", text)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ServeStream: %v", err)
	}
}

func startSendTestService(t *testing.T, fake *fakeIRC) (*Service, context.Context, context.CancelFunc) {
	t.Helper()
	svc, err := NewService(Config{
		Addr:           fake.addr(),
		Nick:           "hbot",
		ReconnectFreq:  150 * time.Millisecond,
		SendAckTimeout: 80 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	go svc.Run(ctx)
	return svc, ctx, cancel
}

func waitConnected(t *testing.T, ctx context.Context, svc *Service) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, err := svc.Send(ctx, "nobody-yet", "probe")
		if err != nil && strings.Contains(err.Error(), "not connected") {
			time.Sleep(30 * time.Millisecond)
			continue
		}
		return
	}
	t.Fatal("irc service did not become ready")
}

func waitSendOK(t *testing.T, ctx context.Context, svc *Service, nick, text string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		_, err := svc.Send(ctx, nick, text)
		if err == nil {
			return
		}
		last = err
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("send to %s failed: %v", nick, last)
}
