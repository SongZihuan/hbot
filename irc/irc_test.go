package irc_test

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/contract"
	"github.com/SongZihuan/hbot/irc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type listParams struct {
	mcp.ParamsBase
	contract.EventListParams
}
type listResult struct {
	mcp.ResultBase
	contract.EventListResult
}
type pollParams struct {
	mcp.ParamsBase
	contract.EventPollParams
}
type pollResult struct {
	mcp.ResultBase
	contract.EventPollResult
}

func TestServerSendMessageAndEventsPoll(t *testing.T) {
	fake := startFakeIRC(t)
	svc, err := irc.NewService(irc.Config{
		Addr:           fake.addr(),
		Nick:           "hbot",
		ReconnectFreq:  200 * time.Millisecond,
		SendAckTimeout: 80 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	srv, err := irc.NewServer(svc)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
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
	if err := mcp.AddSendingCustomMethod[*listParams, *listResult](client, contract.MethodEventsList); err != nil {
		t.Fatal(err)
	}
	if err := mcp.AddSendingCustomMethod[*pollParams, *pollResult](client, contract.MethodEventsPoll); err != nil {
		t.Fatal(err)
	}
	cs, err := client.Connect(ctx, &mcp.IOTransport{Reader: c2, Writer: c2}, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer func() { _ = cs.Close() }()

	alice := dialPeer(t, fake.addr(), "alice")
	defer alice.close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := svc.Send(ctx, "alice", "hello irc"); err == nil {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !fake.waitInbox("alice", "hello irc", 3*time.Second) {
		t.Fatal("alice did not receive hello irc")
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "send_message",
		Arguments: map[string]any{"nick": "alice", "text": "from tool"},
	})
	if err != nil || res.IsError {
		t.Fatalf("CallTool send_message failed: res=%+v err=%v", res, err)
	}
	if !fake.waitInbox("alice", "from tool", 3*time.Second) {
		t.Fatal("alice did not receive tool reply")
	}

	lr, err := mcp.CallCustomMethod[*listParams, *listResult](ctx, cs, contract.MethodEventsList, &listParams{})
	if err != nil || len(lr.Events) != 1 || lr.Events[0].Name != irc.EventMessage {
		t.Fatalf("unexpected events/list: %+v err=%v", lr, err)
	}

	alice.privmsg("hbot", "ping bot")
	pr, err := mcp.CallCustomMethod[*pollParams, *pollResult](ctx, cs, contract.MethodEventsPoll, &pollParams{
		EventPollParams: contract.EventPollParams{EventName: irc.EventMessage, WaitSeconds: 2},
	})
	if err != nil || len(pr.Events) != 1 || !strings.Contains(string(pr.Events[0].Data), `"from_nick":"alice"`) {
		t.Fatalf("unexpected poll result: %+v err=%v", pr, err)
	}
	if !strings.Contains(string(pr.Events[0].Data), `"ping bot"`) {
		t.Fatalf("payload missing text: %s", pr.Events[0].Data)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ServeStream: %v", err)
	}
}

func TestReconnectReceivesAfterDrop(t *testing.T) {
	fake := startFakeIRC(t)
	svc, err := irc.NewService(irc.Config{
		Addr:           fake.addr(),
		Nick:           "hbot",
		ReconnectFreq:  150 * time.Millisecond,
		SendAckTimeout: 80 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	go svc.Run(ctx)

	alice := dialPeer(t, fake.addr(), "alice")
	defer alice.close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := svc.Send(ctx, "alice", "before"); err == nil {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	fake.drop("hbot")

	deadline = time.Now().Add(4 * time.Second)
	var sendErr error
	for time.Now().Before(deadline) {
		_, sendErr = svc.Send(ctx, "alice", "after-reconnect")
		if sendErr == nil && fake.waitInbox("alice", "after-reconnect", 200*time.Millisecond) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("did not recover after drop: %v", sendErr)
}

func TestCursorSurvivesRestart(t *testing.T) {
	fake := startFakeIRC(t)
	alice := dialPeer(t, fake.addr(), "alice")
	defer alice.close()

	cfg := irc.Config{
		Addr:           fake.addr(),
		Nick:           "hbot",
		ReconnectFreq:  150 * time.Millisecond,
		SendAckTimeout: 80 * time.Millisecond,
	}

	first, err := irc.NewService(cfg)
	if err != nil {
		t.Fatalf("NewService first: %v", err)
	}
	ctx1, cancel1 := context.WithTimeout(context.Background(), 8*time.Second)
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		first.Run(ctx1)
	}()
	waitConnected(t, ctx1, first)

	alice.privmsg("hbot", "before restart")
	cursor, payload := waitSingleEvent(t, ctx1, first, "")
	if !strings.Contains(payload, "before restart") {
		cancel1()
		<-done1
		t.Fatalf("unexpected first event payload: %s", payload)
	}
	cancel1()
	<-done1

	// fakeIRC 的 @time 标签精确到毫秒，稍作等待确保重启后的消息时间戳严格大于 cursor。
	time.Sleep(5 * time.Millisecond)

	restarted, err := irc.NewService(cfg)
	if err != nil {
		t.Fatalf("NewService restarted: %v", err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 8*time.Second)
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		restarted.Run(ctx2)
	}()
	defer func() {
		cancel2()
		<-done2
	}()
	waitConnected(t, ctx2, restarted)

	alice.privmsg("hbot", "after restart")
	_, payload2 := waitSingleEvent(t, ctx2, restarted, cursor)
	if !strings.Contains(payload2, "after restart") {
		t.Fatalf("restart dropped or returned wrong message: %s", payload2)
	}
}

func waitSingleEvent(t *testing.T, ctx context.Context, svc *irc.Service, cursor string) (nextCursor, payload string) {
	t.Helper()
	for {
		page := svc.Events(cursor, 10)
		if len(page.Events) > 0 {
			if len(page.Events) != 1 {
				t.Fatalf("expected 1 event, got %d: %+v", len(page.Events), page.Events)
			}
			return page.Next, string(page.Events[0].Data)
		}
		select {
		case <-page.Wait:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for event after cursor %q: %v", cursor, ctx.Err())
		}
	}
}
