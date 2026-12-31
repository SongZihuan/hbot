package irc

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeIRC struct {
	ln      net.Listener
	mu      sync.Mutex
	clients map[string]net.Conn
	inbox   map[string][]string
	// silentSendErrors 为 true 时，对不存在的目标既不投递也不回 401/404，用来模拟确认窗口内无错误。
	silentSendErrors bool
}

func startFakeIRC(t *testing.T) *fakeIRC {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeIRC{
		ln:      ln,
		clients: make(map[string]net.Conn),
		inbox:   make(map[string][]string),
	}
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
	rd := bufio.NewReader(conn)
	nick := ""
	user := false
	capDone := false
	sawCap := false
	welcomed := false
	write := func(line string) {
		_, _ = fmt.Fprintf(conn, "%s\r\n", line)
	}
	maybeWelcome := func() {
		if welcomed || nick == "" || !user {
			return
		}
		if sawCap && !capDone {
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
		line, err := rd.ReadString('\n')
		if err != nil {
			s.mu.Lock()
			if nick != "" && s.clients[strings.ToLower(nick)] == conn {
				delete(s.clients, strings.ToLower(nick))
			}
			s.mu.Unlock()
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd, rest := splitCmd(line)
		switch strings.ToUpper(cmd) {
		case "CAP":
			sawCap = true
			sub, _ := splitCmd(rest)
			switch strings.ToUpper(sub) {
			case "LS":
				write(":fake.local CAP * LS :server-time message-tags batch")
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
			if text == "" {
				if !s.silentSendErrors {
					write(":fake.local 412 " + nick + " :No text to send")
				}
				continue
			}
			if s.deliver(nick, target, text) {
				continue
			}
			if s.silentSendErrors {
				continue
			}
			if strings.HasPrefix(target, "#") || strings.HasPrefix(target, "&") {
				if strings.EqualFold(target, "#missing") {
					write(":fake.local 403 " + nick + " " + target + " :No such channel")
					continue
				}
				write(":fake.local 404 " + nick + " " + target + " :Cannot send to channel")
				continue
			}
			write(":fake.local 401 " + nick + " " + target + " :No such nick/channel")
		case "QUIT":
			return
		}
	}
}

func (s *fakeIRC) deliver(from, target, text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.ToLower(target)
	s.inbox[key] = append(s.inbox[key], from+":"+text)
	conn := s.clients[key]
	if conn == nil {
		return false
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	msgid := fmt.Sprintf("%d", time.Now().UnixNano())
	_, _ = fmt.Fprintf(conn, "@msgid=%s;time=%s :%s!u@fake PRIVMSG %s :%s\r\n", msgid, now, from, target, text)
	return true
}

func (s *fakeIRC) waitInbox(nick, want string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		for _, got := range s.inbox[strings.ToLower(nick)] {
			if strings.Contains(got, want) {
				s.mu.Unlock()
				return true
			}
		}
		s.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func (s *fakeIRC) drop(nick string) {
	s.mu.Lock()
	conn := s.clients[strings.ToLower(nick)]
	s.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func splitCmd(line string) (cmd, rest string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", ""
	}
	if i := strings.IndexByte(line, ' '); i >= 0 {
		return line[:i], strings.TrimSpace(line[i+1:])
	}
	return line, ""
}

type ircPeer struct {
	conn net.Conn
	nick string
}

func dialPeer(t *testing.T, addr, nick string) *ircPeer {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	p := &ircPeer{conn: conn, nick: nick}
	_, _ = fmt.Fprintf(conn, "NICK %s\r\nUSER %s 0 * :%s\r\n", nick, nick, nick)
	rd := bufio.NewReader(conn)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		line, err := rd.ReadString('\n')
		if err != nil {
			continue
		}
		if strings.Contains(line, " 001 ") {
			_ = conn.SetReadDeadline(time.Time{})
			go p.drain(rd)
			return p
		}
	}
	t.Fatalf("peer %s did not register", nick)
	return p
}

func (p *ircPeer) drain(rd *bufio.Reader) {
	for {
		if _, err := rd.ReadString('\n'); err != nil {
			return
		}
	}
}

func (p *ircPeer) privmsg(target, text string) {
	_, _ = fmt.Fprintf(p.conn, "PRIVMSG %s :%s\r\n", target, text)
}

func (p *ircPeer) close() { _ = p.conn.Close() }
