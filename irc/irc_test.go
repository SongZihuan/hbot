package irc

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/contract"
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
	svc, err := NewService(Config{
		Addr:           fake.addr(),
		Nick:           "hbot",
		ReconnectFreq:  200 * time.Millisecond,
		SendAckTimeout: 80 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	srv, err := NewServer(svc)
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
	if err != nil || len(lr.Events) != 1 || lr.Events[0].Name != EventMessage {
		t.Fatalf("unexpected events/list: %+v err=%v", lr, err)
	}

	alice.privmsg("hbot", "ping bot")
	pr, err := mcp.CallCustomMethod[*pollParams, *pollResult](ctx, cs, contract.MethodEventsPoll, &pollParams{
		EventPollParams: contract.EventPollParams{EventName: EventMessage, WaitSeconds: 2},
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
