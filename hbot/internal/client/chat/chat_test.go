package chat

import (
	"bytes"
	"context"
	"fmt"
	"net"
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

type fakeIRC struct {
	ln      net.Listener
	mu      sync.Mutex
	clients map[string]net.Conn
	hist    []histLine
}

type histLine struct {
	from, target, text, msgid string
}

func startFake(t *testing.T) *fakeIRC {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeIRC{ln: ln, clients: make(map[string]net.Conn)}
	go s.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *fakeIRC) addr() string { return s.ln.Addr().String() }

func (s *fakeIRC) serve() {
	for {
		conn, err := s.ln.Accept()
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
					write(":fake.local CAP * LS :server-time message-tags batch draft/chathistory")
				case "REQ":
					write(":fake.local CAP * ACK :" + strings.TrimPrefix(rest, sub+" "))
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
			case "CHATHISTORY":
				s.replay(conn, nick)
			case "QUIT":
				return
			}
		}
	}
}

func (s *fakeIRC) record(from, target, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := fmt.Sprintf("%d", time.Now().UnixNano())
	s.hist = append(s.hist, histLine{from: from, target: target, text: text, msgid: id})
	if conn := s.clients[strings.ToLower(target)]; conn != nil {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		_, _ = fmt.Fprintf(conn, "@msgid=%s;time=%s :%s!u@fake PRIVMSG %s :%s\r\n", id, now, from, target, text)
	}
}

func (s *fakeIRC) replay(conn net.Conn, nick string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = fmt.Fprintf(conn, ":fake.local BATCH +h1 chathistory %s\r\n", nick)
	for _, item := range s.hist {
		if strings.EqualFold(item.from, nick) || strings.EqualFold(item.target, nick) {
			_, _ = fmt.Fprintf(conn, "@batch=h1;msgid=%s :%s!u@fake PRIVMSG %s :%s\r\n", item.msgid, item.from, item.target, item.text)
		}
	}
	_, _ = fmt.Fprintf(conn, ":fake.local BATCH -h1\r\n")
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
