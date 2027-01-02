package irc_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/irc"
)

func TestSendReturnsErrorWhenNickMissing(t *testing.T) {
	cases := []struct {
		name     string
		target   string
		text     string
		wantCode string
		wantName string
	}{
		{
			name:     "missing nick",
			target:   "ghost",
			text:     "lost reminder",
			wantCode: "401",
			wantName: "ERR_NOSUCHNICK",
		},
		{
			name:     "missing channel",
			target:   "#missing",
			text:     "channel message",
			wantCode: "403",
			wantName: "ERR_NOSUCHCHANNEL",
		},
		{
			name:     "cannot send to channel",
			target:   "#nowhere",
			text:     "channel message",
			wantCode: "404",
			wantName: "ERR_CANNOTSENDTOCHAN",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := startFakeIRC(t)
			svc, ctx, cancel := startSendTestService(t, fake)
			defer cancel()

			waitConnected(t, ctx, svc)

			_, err := svc.Send(ctx, tc.target, tc.text)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantCode) || !strings.Contains(err.Error(), tc.wantName) {
				t.Fatalf("expected %s %s, got %v", tc.wantCode, tc.wantName, err)
			}
		})
	}
}

func startSendTestService(t *testing.T, fake *fakeIRC) (*irc.Service, context.Context, context.CancelFunc) {
	t.Helper()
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
	go svc.Run(ctx)
	return svc, ctx, cancel
}

func waitConnected(t *testing.T, ctx context.Context, svc *irc.Service) {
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
