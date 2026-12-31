package chat

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSendAndTailHistory(t *testing.T) {
	fake := startFake(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	var out bytes.Buffer
	opt := Options{
		Addr: fake.addr(),
		User: "alice",
		To:   "hbot",
		Out:  &out,
	}
	if err := Send(ctx, opt, "hello bot"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !fake.saw("hbot", "hello bot") {
		t.Fatal("bot did not receive hello bot")
	}

	out.Reset()
	if err := Tail(ctx, opt); err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if !strings.Contains(out.String(), "hello bot") {
		t.Fatalf("tail missing history: %q", out.String())
	}

	out.Reset()
	opt.JSON = true
	if err := Tail(ctx, opt); err != nil {
		t.Fatalf("Tail json: %v", err)
	}
	if !strings.Contains(out.String(), `"text":"hello bot"`) {
		t.Fatalf("json tail missing text: %q", out.String())
	}
	if strings.Contains(out.String(), "password") {
		t.Fatal("output leaked password field")
	}
}

func TestWaitCollectsDelayedReplyLines(t *testing.T) {
	fake := startFake(t)
	fake.replyDelay = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	var out bytes.Buffer
	opt := Options{
		Addr: fake.addr(), User: "alice", To: "hbot",
		Wait: 6 * time.Second, Out: &out,
	}
	start := time.Now()
	if err := Send(ctx, opt, "hello bot"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	elapsed := time.Since(start)
	got := out.String()
	if !strings.Contains(got, "reply-one") || !strings.Contains(got, "reply-two") {
		t.Fatalf("wait missed delayed reply lines: %q", got)
	}
	if elapsed >= 5*time.Second {
		t.Fatalf("wait blocked for full duration: %s", elapsed)
	}
}

func TestTailSincePaginatesShortPages(t *testing.T) {
	fake := startFake(t)
	fake.pageLimit = 2
	fake.seed("alice", "hbot", "one", "m1")
	fake.seed("hbot", "alice", "two", "m2")
	fake.seed("alice", "hbot", "three", "m3")
	fake.seed("hbot", "alice", "four", "m4")
	fake.seed("alice", "hbot", "five", "m5")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var out bytes.Buffer
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Since: "msgid=m1", Out: &out}
	if err := Tail(ctx, opt); err != nil {
		t.Fatalf("Tail: %v", err)
	}
	got := out.String()
	for _, want := range []string{"two", "three", "four", "five"} {
		if !strings.Contains(got, want) {
			t.Fatalf("paginated tail missing %q: %q", want, got)
		}
	}
}

func TestTailSinceNormalizesRFC3339Timestamps(t *testing.T) {
	cases := []string{
		"2026-01-01T00:00:00Z",
		"2026-01-01T08:00:00+08:00",
		"2026-01-01T00:00:00.123456789Z",
		"2026-01-01T00:00:00.000Z",
		"timestamp=2026-01-01T00:00:00Z",
		"timestamp=2026-01-01T08:00:00+08:00",
	}
	for _, since := range cases {
		t.Run(since, func(t *testing.T) {
			fake := startFake(t)
			fake.seedAt("alice", "hbot", "old", "m0", "2025-12-31T23:59:59.000Z")
			fake.seedAt("hbot", "alice", "new-one", "m1", "2026-01-01T00:00:01.000Z")
			fake.seedAt("alice", "hbot", "new-two", "m2", "2026-01-01T00:00:02.000Z")

			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			var out bytes.Buffer
			opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Since: since, Out: &out}
			if err := Tail(ctx, opt); err != nil {
				t.Fatalf("Tail --since %q: %v", since, err)
			}
			got := out.String()
			if strings.Contains(got, "old") {
				t.Fatalf("timestamp since included earlier message: %q", got)
			}
			for _, want := range []string{"new-one", "new-two"} {
				if !strings.Contains(got, want) {
					t.Fatalf("timestamp since missing %q: %q", want, got)
				}
			}
			sel := fake.firstSelector()
			if !canonicalChatHistoryTimestamp(sel) {
				t.Fatalf("server saw non-canonical selector %q", sel)
			}
		})
	}
}

func TestTailSinceMsgIDUnchanged(t *testing.T) {
	fake := startFake(t)
	fake.seedAt("alice", "hbot", "one", "m1", "2026-01-01T00:00:00.000Z")
	fake.seedAt("hbot", "alice", "two", "m2", "2026-01-01T00:00:01.000Z")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var out bytes.Buffer
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Since: "m1", Out: &out}
	if err := Tail(ctx, opt); err != nil {
		t.Fatalf("Tail --since msgid: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "one") || !strings.Contains(got, "two") {
		t.Fatalf("msgid since mismatch: %q", got)
	}
	if sel := fake.firstSelector(); sel != "msgid=m1" {
		t.Fatalf("msgid selector rewritten: %q", sel)
	}
}

func TestTailChatHistoryFailIncludesServerReason(t *testing.T) {
	fake := startFake(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Since: "timestamp=not-a-time", Out: &bytes.Buffer{}}
	err := Tail(ctx, opt)
	if err == nil {
		t.Fatal("expected chathistory failure")
	}
	got := err.Error()
	if !strings.Contains(got, "INVALID_PARAMS") || !strings.Contains(got, "Invalid timestamp") {
		t.Fatalf("FAIL reason missing from error: %v", err)
	}
}

func TestTailSinceTimestampPaginatesWithoutMsgID(t *testing.T) {
	fake := startFake(t)
	fake.pageLimit = 2
	fake.timeOnly = true
	fake.seedAt("alice", "hbot", "one", "", "2026-01-01T00:00:01Z")
	fake.seedAt("hbot", "alice", "two", "", "2026-01-01T00:00:02Z")
	fake.seedAt("alice", "hbot", "three", "", "2026-01-01T00:00:03Z")
	fake.seedAt("hbot", "alice", "four", "", "2026-01-01T00:00:04Z")
	fake.seedAt("alice", "hbot", "five", "", "2026-01-01T00:00:05Z")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var out bytes.Buffer
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Since: "2026-01-01T00:00:00Z", Out: &out}
	if err := Tail(ctx, opt); err != nil {
		t.Fatalf("Tail: %v", err)
	}
	got := out.String()
	for _, want := range []string{"one", "two", "three", "four", "five"} {
		if !strings.Contains(got, want) {
			t.Fatalf("timestamp pagination missing %q: %q", want, got)
		}
	}
}

func TestSendSplitsLongAndMultilineText(t *testing.T) {
	fake := startFake(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Out: &bytes.Buffer{}}
	long := strings.Repeat("a", 450)
	if err := Send(ctx, opt, "first\n\n"+long); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !fake.saw("hbot", "first") || !fake.saw("hbot", strings.Repeat("a", 400)) {
		t.Fatal("long or multiline text was not split into PRIVMSG lines")
	}
	if fake.count("hbot", "") < 1 {
		t.Fatal("blank line was not sent")
	}
}

func TestTailKeepsBlankLinesWithSameTimestamp(t *testing.T) {
	fake := startFake(t)
	fake.timeOnly = true
	fake.seed("hbot", "alice", "", "")
	fake.seed("hbot", "alice", "", "")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var out bytes.Buffer
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Out: &out}
	if err := Tail(ctx, opt); err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if strings.Count(out.String(), "<hbot> \n") != 2 {
		t.Fatalf("same-timestamp blank lines collapsed: %q", out.String())
	}
}

func TestWaitPrintsBlankReplyLine(t *testing.T) {
	fake := startFake(t)
	fake.replyBlank = true
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var out bytes.Buffer
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Wait: 3 * time.Second, Out: &out}
	if err := Send(ctx, opt, "hello bot"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !strings.Contains(out.String(), "before") || !strings.Contains(out.String(), "<hbot> \n") || !strings.Contains(out.String(), "after") {
		t.Fatalf("blank reply line missing: %q", out.String())
	}
}

func TestNoHistoryFollowKeepsRepeatedText(t *testing.T) {
	fake := startFake(t)
	fake.noHistory = true
	fake.liveOnWelcome = "same"
	fake.repeatLive = 2

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: &bytes.Buffer{}}
	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(out.String(), "same") >= 2 {
			cancel()
			if err := <-done; err != nil && !strings.Contains(err.Error(), "context canceled") {
				t.Fatalf("Tail follow: %v", err)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	err := <-done
	t.Fatalf("follow dropped repeated text: out=%q err=%v", out.String(), err)
}

func TestNoHistoryServerSendWaitAndTail(t *testing.T) {
	fake := startFake(t)
	fake.noHistory = true
	fake.replyDelay = 200 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	var out, errOut bytes.Buffer
	opt := Options{
		Addr: fake.addr(), User: "alice", To: "hbot",
		Wait: 4 * time.Second, Out: &out, Err: &errOut,
	}
	if err := Send(ctx, opt, "hello bot"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !strings.Contains(out.String(), "reply-one") || !strings.Contains(out.String(), "reply-two") {
		t.Fatalf("wait missed replies on base IRC: %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	opt.Wait = 0
	if err := Tail(ctx, opt); err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("plain tail printed history without chathistory: %q", out.String())
	}
	if !strings.Contains(errOut.String(), "does not support reading history") {
		t.Fatalf("missing history notice: %q", errOut.String())
	}

	out.Reset()
	errOut.Reset()
	opt.JSON = true
	if err := Tail(ctx, opt); err != nil {
		t.Fatalf("Tail json: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("json tail printed stdout without chathistory: %q", out.String())
	}
	if !strings.Contains(errOut.String(), "does not support reading history") {
		t.Fatalf("json mode missing history notice: %q", errOut.String())
	}
}

func TestNoHistoryFollowStreamsLiveMessages(t *testing.T) {
	fake := startFake(t)
	fake.noHistory = true
	fake.liveOnWelcome = "live-only"

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	errOut := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out, Err: errOut}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(out.String(), "live-only") {
			cancel()
			if err := <-done; err != nil && !strings.Contains(err.Error(), "context canceled") {
				t.Fatalf("Tail follow: %v", err)
			}
			if !strings.Contains(errOut.String(), "does not support reading history") {
				t.Fatalf("follow missing history notice: %q", errOut.String())
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	err := <-done
	t.Fatalf("follow missed live message: out=%q err=%v", out.String(), err)
}

func TestTailFollowKeepsLiveMessageDuringHistory(t *testing.T) {
	fake := startFake(t)
	fake.seed("alice", "hbot", "old", "old1")
	fake.liveDuringHistory = "live-now"

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out := &lockedBuffer{}
	opt := Options{Addr: fake.addr(), User: "alice", To: "hbot", Follow: true, Out: out}

	done := make(chan error, 1)
	go func() { done <- Tail(ctx, opt) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got := out.String()
		if strings.Contains(got, "old") && strings.Contains(got, "live-now") {
			cancel()
			if err := <-done; err != nil && !strings.Contains(err.Error(), "context canceled") {
				t.Fatalf("Tail follow: %v", err)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	err := <-done
	t.Fatalf("follow missed history or live message: out=%q err=%v", out.String(), err)
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type fakeIRC struct {
	ln                net.Listener
	addrHint          string
	mu                sync.Mutex
	clients           map[string]net.Conn
	hist              []histLine
	pageLimit         int
	replyDelay        time.Duration
	liveDuringHistory string
	liveOnWelcome     string
	repeatLive        int
	replyBlank        bool
	noHistory         bool
	timeOnly          bool
	firstHistory      string
	historyReplies    int
	dropHistoryAfter  int
	historyDelay      time.Duration
}

type histLine struct {
	from, target, text, msgid, stamp string
}

var chatHistoryTimestampRE = regexp.MustCompile(`^timestamp=\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)

func canonicalChatHistoryTimestamp(sel string) bool {
	return chatHistoryTimestampRE.MatchString(sel)
}

func startFake(t *testing.T) *fakeIRC {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeIRC{ln: ln, addrHint: ln.Addr().String(), clients: make(map[string]net.Conn)}
	go s.serve()
	t.Cleanup(s.shutdown)
	return s
}

func (s *fakeIRC) addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		return s.ln.Addr().String()
	}
	return s.addrHint
}

func (s *fakeIRC) serve() {
	s.mu.Lock()
	ln := s.ln
	s.mu.Unlock()
	if ln == nil {
		return
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *fakeIRC) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	buf := make([]byte, 0, 1024)
	tmp := make([]byte, 512)
	nick := ""
	user := false
	sawCap := false
	capDone := false
	welcomed := false
	write := func(line string) { _, _ = fmt.Fprintf(conn, "%s\r\n", line) }
	maybeWelcome := func() {
		if welcomed || nick == "" || !user || (sawCap && !capDone) {
			return
		}
		welcomed = true
		s.mu.Lock()
		s.clients[strings.ToLower(nick)] = conn
		s.mu.Unlock()
		write(":fake.local 001 " + nick + " :Welcome")
		write(":fake.local 376 " + nick + " :End of MOTD")
		if text := s.liveOnWelcome; text != "" {
			n := s.repeatLive
			if n < 1 {
				n = 1
			}
			go func() {
				time.Sleep(150 * time.Millisecond)
				for i := 0; i < n; i++ {
					write(":hbot!u@fake PRIVMSG " + nick + " :" + text)
				}
			}()
		}
	}
	for {
		n, err := conn.Read(tmp)
		if err != nil {
			return
		}
		buf = append(buf, tmp[:n]...)
		for {
			i := bytes.IndexByte(buf, '\n')
			if i < 0 {
				break
			}
			line := strings.TrimRight(string(buf[:i]), "\r")
			buf = buf[i+1:]
			cmd, rest := splitCmd(line)
			switch strings.ToUpper(cmd) {
			case "CAP":
				sawCap = true
				sub, _ := splitCmd(rest)
				switch strings.ToUpper(sub) {
				case "LS":
					if s.noHistory {
						write(":fake.local CAP * LS :")
					} else {
						write(":fake.local CAP * LS :server-time message-tags batch draft/chathistory")
					}
				case "REQ":
					asked := strings.TrimPrefix(rest, sub+" ")
					if s.noHistory {
						write(":fake.local CAP * NAK :" + asked)
					} else {
						write(":fake.local CAP * ACK :" + asked)
					}
				case "END":
					capDone = true
					maybeWelcome()
				}
			case "NICK":
				nick = strings.TrimSpace(rest)
			case "USER":
				user = true
				maybeWelcome()
			case "PING":
				write("PONG " + rest)
			case "PRIVMSG":
				target, text := splitCmd(rest)
				text = strings.TrimPrefix(text, ":")
				s.record(nick, target, text)
				s.maybeReply(nick, target, text)
			case "CHATHISTORY":
				if !s.noHistory {
					s.replay(conn, nick, rest)
				}
			case "QUIT":
				return
			}
		}
	}
}

func (s *fakeIRC) seed(from, target, text, msgid string) {
	s.seedAt(from, target, text, msgid, "")
}

func (s *fakeIRC) seedAt(from, target, text, msgid, stamp string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if stamp == "" {
		stamp = time.Date(2026, 1, 1, 0, 0, len(s.hist), 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
	}
	s.hist = append(s.hist, histLine{from: from, target: target, text: text, msgid: msgid, stamp: stamp})
}

func (s *fakeIRC) firstSelector() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	fields := strings.Fields(s.firstHistory)
	if len(fields) >= 3 {
		return fields[2]
	}
	return s.firstHistory
}

func (s *fakeIRC) maybeReply(from, target, text string) {
	if strings.EqualFold(target, "hbot") && s.replyBlank {
		go func() {
			s.record("hbot", from, "before")
			s.record("hbot", from, "")
			s.record("hbot", from, "after")
		}()
		return
	}
	if !strings.EqualFold(target, "hbot") || s.replyDelay <= 0 {
		return
	}
	delay := s.replyDelay
	go func() {
		s.record("hbot", from, "reply-one")
		time.Sleep(delay)
		s.record("hbot", from, "reply-two")
	}()
}

func (s *fakeIRC) record(from, target, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := fmt.Sprintf("%d", time.Now().UnixNano())
	stamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	s.hist = append(s.hist, histLine{from: from, target: target, text: text, msgid: id, stamp: stamp})
	if conn := s.clients[strings.ToLower(target)]; conn != nil {
		if s.noHistory {
			_, _ = fmt.Fprintf(conn, ":%s!u@fake PRIVMSG %s :%s\r\n", from, target, text)
			return
		}
		_, _ = fmt.Fprintf(conn, "@msgid=%s;time=%s :%s!u@fake PRIVMSG %s :%s\r\n", id, stamp, from, target, text)
	}
}

func (s *fakeIRC) replay(conn net.Conn, nick, rest string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.historyDelay > 0 {
		delay := s.historyDelay
		s.mu.Unlock()
		time.Sleep(delay)
		s.mu.Lock()
	}
	s.historyReplies++
	drop := s.dropHistoryAfter > 0 && s.historyReplies >= s.dropHistoryAfter
	if drop {
		s.dropHistoryAfter = 0
	}
	if s.firstHistory == "" {
		s.firstHistory = rest
	}
	if cmd, sel, bad := invalidHistoryTimestamp(rest); bad {
		_, _ = fmt.Fprintf(conn, ":fake.local FAIL CHATHISTORY INVALID_PARAMS %s %s :Invalid timestamp\r\n", cmd, sel)
		return
	}
	if s.liveDuringHistory != "" {
		now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		_, _ = fmt.Fprintf(conn, "@msgid=live1;time=%s :hbot!u@fake PRIVMSG %s :%s\r\n", now, nick, s.liveDuringHistory)
	}
	items := s.page(nick, rest)
	_, _ = fmt.Fprintf(conn, ":fake.local BATCH +h1 chathistory %s\r\n", nick)
	for _, item := range items {
		stamp := item.stamp
		if stamp == "" {
			stamp = "2026-01-01T00:00:00.000Z"
		}
		if s.timeOnly {
			_, _ = fmt.Fprintf(conn, "@batch=h1;time=%s :%s!u@fake PRIVMSG %s :%s\r\n", stamp, item.from, item.target, item.text)
			continue
		}
		_, _ = fmt.Fprintf(conn, "@batch=h1;msgid=%s;time=%s :%s!u@fake PRIVMSG %s :%s\r\n", item.msgid, stamp, item.from, item.target, item.text)
	}
	_, _ = fmt.Fprintf(conn, ":fake.local BATCH -h1\r\n")
	if drop {
		_ = conn.Close()
	}
}

func invalidHistoryTimestamp(rest string) (cmd, sel string, bad bool) {
	fields := strings.Fields(rest)
	if len(fields) < 3 {
		return "", "", false
	}
	cmd, sel = fields[0], fields[2]
	if sel == "*" || strings.HasPrefix(sel, "msgid=") {
		return cmd, sel, false
	}
	if strings.HasPrefix(sel, "timestamp=") && !canonicalChatHistoryTimestamp(sel) {
		return cmd, sel, true
	}
	return cmd, sel, false
}

func (s *fakeIRC) page(nick, rest string) []histLine {
	var related []histLine
	for _, item := range s.hist {
		if strings.EqualFold(item.from, nick) || strings.EqualFold(item.target, nick) {
			related = append(related, item)
		}
	}
	fields := strings.Fields(rest)
	start := 0
	if len(fields) >= 3 && strings.EqualFold(fields[0], "AFTER") {
		sel := fields[2]
		switch {
		case strings.HasPrefix(sel, "msgid="):
			ref := strings.TrimPrefix(sel, "msgid=")
			for i, item := range related {
				if item.msgid == ref {
					start = i + 1
					break
				}
			}
		case strings.HasPrefix(sel, "timestamp="):
			cut, err := time.Parse("2006-01-02T15:04:05.000Z", strings.TrimPrefix(sel, "timestamp="))
			if err == nil {
				start = len(related)
				for i, item := range related {
					ts, parseErr := time.Parse(time.RFC3339Nano, item.stamp)
					if parseErr != nil {
						continue
					}
					if ts.After(cut) {
						start = i
						break
					}
				}
			}
		}
	}
	if start > len(related) {
		start = len(related)
	}
	out := related[start:]
	limit := s.pageLimit
	if limit <= 0 && len(fields) > 0 {
		if n, err := parseLimit(fields[len(fields)-1]); err == nil {
			limit = n
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func parseLimit(raw string) (int, error) {
	var n int
	_, err := fmt.Sscanf(raw, "%d", &n)
	return n, err
}

func (s *fakeIRC) count(nick, text string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, item := range s.hist {
		if strings.EqualFold(item.target, nick) && item.text == text {
			n++
		}
	}
	return n
}

func (s *fakeIRC) saw(nick, text string) bool {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		for _, item := range s.hist {
			if strings.EqualFold(item.target, nick) && strings.Contains(item.text, text) {
				s.mu.Unlock()
				return true
			}
		}
		s.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func splitCmd(line string) (cmd, rest string) {
	line = strings.TrimSpace(line)
	if i := strings.IndexByte(line, ' '); i >= 0 {
		return line[:i], strings.TrimSpace(line[i+1:])
	}
	return line, ""
}

func (s *fakeIRC) shutdown() {
	s.mu.Lock()
	ln := s.ln
	s.ln = nil
	clients := s.clients
	s.clients = make(map[string]net.Conn)
	s.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range clients {
		_ = c.Close()
	}
}

func (s *fakeIRC) listen(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ln = ln
	s.addrHint = addr
	s.mu.Unlock()
	go s.serve()
	return nil
}

func (s *fakeIRC) deliverLive(from, target, text, msgid string) {
	s.deliverLiveAt(from, target, text, msgid, "")
}

func (s *fakeIRC) deliverLiveAt(from, target, text, msgid, stamp string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if stamp == "" {
		stamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	s.hist = append(s.hist, histLine{from: from, target: target, text: text, msgid: msgid, stamp: stamp})
	conn := s.clients[strings.ToLower(target)]
	if conn == nil {
		return
	}
	switch {
	case s.noHistory:
		_, _ = fmt.Fprintf(conn, ":%s!u@fake PRIVMSG %s :%s\r\n", from, target, text)
	case msgid == "":
		_, _ = fmt.Fprintf(conn, "@time=%s :%s!u@fake PRIVMSG %s :%s\r\n", stamp, from, target, text)
	default:
		_, _ = fmt.Fprintf(conn, "@msgid=%s;time=%s :%s!u@fake PRIVMSG %s :%s\r\n", msgid, stamp, from, target, text)
	}
}
