package telegram_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/contract"
	"github.com/SongZihuan/hbot/telegram"
	"github.com/go-telegram/bot/models"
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestServerSendMessageAndEventsPoll(t *testing.T) {
	var mu sync.Mutex
	var sentText string
	var sentChat any

	hc := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			var body string
			switch {
			case strings.HasSuffix(r.URL.Path, "/getMe"):
				body = `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"hbot","username":"hbot_test"}}`
			case strings.HasSuffix(r.URL.Path, "/getUpdates"):
				select {
				case <-time.After(15 * time.Millisecond):
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				body = `{"ok":true,"result":[]}`
			case strings.HasSuffix(r.URL.Path, "/sendMessage"):
				if err := r.ParseMultipartForm(1 << 20); err == nil && r.FormValue("text") != "" {
					mu.Lock()
					sentText = r.FormValue("text")
					sentChat = r.FormValue("chat_id")
					mu.Unlock()
				} else {
					var payload map[string]any
					_ = json.NewDecoder(r.Body).Decode(&payload)
					mu.Lock()
					sentText, _ = payload["text"].(string)
					sentChat = payload["chat_id"]
					mu.Unlock()
				}
				body = `{"ok":true,"result":{"message_id":77,"chat":{"id":42,"type":"private"},"text":"ok"}}`
			default:
				body = `{"ok":true,"result":true}`
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		}),
	}

	svc, err := telegram.NewService(telegram.Config{
		BotToken:       "123:test-token",
		AllowedChatIDs: []int64{42},
		APIBaseURL:     "https://telegram.test",
		HTTPClient:     hc,
		PollTimeout:    time.Second,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	srv, err := telegram.NewServer(svc)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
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

	// 1. Call send_message tool.
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "send_message",
		Arguments: map[string]any{"chat_id": 42, "text": "hello tg"},
	})
	if err != nil || res.IsError {
		t.Fatalf("CallTool send_message failed: res=%+v err=%v", res, err)
	}
	mu.Lock()
	gotText := sentText
	gotChat := sentChat
	mu.Unlock()
	if gotText != "hello tg" || (gotChat != "42" && gotChat != float64(42)) {
		t.Fatalf("unexpected telegram API payload: chat=%v (%T) text=%q", gotChat, gotChat, gotText)
	}

	// 2. Discover events/list.
	lr, err := mcp.CallCustomMethod[*listParams, *listResult](ctx, cs, contract.MethodEventsList, &listParams{})
	if err != nil || len(lr.Events) != 1 || lr.Events[0].Name != telegram.EventMessageReceived {
		t.Fatalf("unexpected events/list: %+v err=%v", lr, err)
	}

	// 3. Push one blocked chat (99) and one allowed chat (42).
	svc.HandleUpdate(&models.Update{ID: 1, Message: &models.Message{ID: 1, Chat: models.Chat{ID: 99}, Text: "blocked"}})
	svc.HandleUpdate(&models.Update{ID: 2, Message: &models.Message{ID: 2, Chat: models.Chat{ID: 42}, Text: "allowed"}})

	pr, err := mcp.CallCustomMethod[*pollParams, *pollResult](ctx, cs, contract.MethodEventsPoll, &pollParams{
		EventPollParams: contract.EventPollParams{EventName: telegram.EventMessageReceived, WaitSeconds: 1},
	})
	if err != nil || len(pr.Events) != 1 || !strings.Contains(string(pr.Events[0].Data), `"allowed"`) {
		t.Fatalf("unexpected poll result: %+v err=%v", pr, err)
	}

	// 4. Re-polling with cursor returns empty immediately.
	pr2, err := mcp.CallCustomMethod[*pollParams, *pollResult](ctx, cs, contract.MethodEventsPoll, &pollParams{
		EventPollParams: contract.EventPollParams{EventName: telegram.EventMessageReceived, Cursor: pr.NextCursor, WaitSeconds: 0},
	})
	if err != nil || len(pr2.Events) != 0 {
		t.Fatalf("expected empty re-poll, got %+v err=%v", pr2, err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ServeStream: %v", err)
	}
}

func TestServerCursorSurvivesRestart(t *testing.T) {
	newSvc := func() *telegram.Service {
		t.Helper()
		hc := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				body := `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"hbot","username":"hbot_test"}}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    r,
				}, nil
			}),
		}
		s, err := telegram.NewService(telegram.Config{
			BotToken:       "123:test-token",
			AllowedChatIDs: []int64{42},
			APIBaseURL:     "https://telegram.test",
			HTTPClient:     hc,
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		return s
	}

	s1 := newSvc()
	s1.HandleUpdate(&models.Update{ID: 100, Message: &models.Message{ID: 1, Chat: models.Chat{ID: 42}, Text: "before restart"}})
	evs1, next1, _, _ := s1.Events("", 10)
	if len(evs1) != 1 || next1 != "100" {
		t.Fatalf("expected cursor 100 from update.ID, got evs=%+v next=%q", evs1, next1)
	}

	// Simulate restart: brand new Server instance polled with persisted cursor "100".
	s2 := newSvc()
	s2.HandleUpdate(&models.Update{ID: 101, Message: &models.Message{ID: 2, Chat: models.Chat{ID: 42}, Text: "after restart"}})
	evs2, next2, _, _ := s2.Events(next1, 10)
	if len(evs2) != 1 || next2 != "101" || !strings.Contains(string(evs2[0].Data), `"after restart"`) {
		t.Fatalf("expected update 101 after restart without dropping messages, got evs=%+v next=%q", evs2, next2)
	}
}
