package service

import (
	"testing"
	"time"

	"github.com/ergochat/irc-go/ircmsg"
)

func TestCursorSurvivesRestart(t *testing.T) {
	cfg := Config{Addr: "127.0.0.1:6667", Nick: "hbot"}
	first, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	first.handlePrivmsg(ircmsg.MakeMessage(
		map[string]string{"msgid": "m1", "time": time.Now().UTC().Format(time.RFC3339Nano)},
		"alice!u@fake", "PRIVMSG", "hbot", "before restart",
	))
	page := first.Events("", 10)
	if len(page.Events) != 1 {
		t.Fatalf("expected one event, got %+v", page)
	}

	time.Sleep(2 * time.Millisecond)
	restarted, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	restarted.handlePrivmsg(ircmsg.MakeMessage(
		map[string]string{"msgid": "m2", "time": time.Now().UTC().Format(time.RFC3339Nano)},
		"alice!u@fake", "PRIVMSG", "hbot", "after restart",
	))
	next := restarted.Events(page.Next, 10)
	if len(next.Events) != 1 || next.Events[0].EventID != "irc-m2" {
		t.Fatalf("restart dropped later message: %+v", next)
	}
}
