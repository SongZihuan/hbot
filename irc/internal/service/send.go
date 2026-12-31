package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ergochat/irc-go/ircevent"
	"github.com/ergochat/irc-go/ircmsg"
)

// sendWaiter 把一次进行中的 [Service.Send] 与针对目标 nick 的服务器错误关联起来。
type sendWaiter struct {
	// nick 是本次发送的目标，按 IRC 惯例大小写不敏感匹配。
	nick string
	// ch 缓冲 1 条失败，避免数字回复回调堵住 IRC 读循环。
	ch chan error
}

// sendReject 是一条已关联到发送确认窗口的服务器拒绝。
type sendReject struct {
	// code 是 IRC 数字，例如 401 或 412。
	code string
	// text 是交给工具调用方的可读错误。
	text string
}

// Error 返回带数字名的发送失败说明。
func (e *sendReject) Error() string { return e.text }

// sendErrorNumerics 是 PRIVMSG 失败时服务器可能回给发送方的数字。
var sendErrorNumerics = []string{
	ircevent.ERR_NOSUCHNICK,
	ircevent.ERR_NOSUCHCHANNEL,
	ircevent.ERR_CANNOTSENDTOCHAN,
	ircevent.ERR_TOOMANYTARGETS,
	ircevent.ERR_NORECIPIENT,
	ircevent.ERR_NOTEXTTOSEND,
	ircevent.ERR_NOTOPLEVEL,
	ircevent.ERR_WILDTOPLEVEL,
}

// Send 向 nick 发送文本；多行或超长文本会拆成多条 PRIVMSG。
//
// 每写出一条后，会在 [Config.SendAckTimeout] 内等待针对该目标的失败数字回复。
// 窗口内没有错误则视为该行已被服务器接受；IRC 对成功 PRIVMSG 通常不回确认。
// 空行仍会发出以保留段落间隔；若服务器用 412 拒绝空正文，该行不视为整次发送失败。
func (s *Service) Send(ctx context.Context, nick, text string) (SentMessage, error) {
	nick = strings.TrimSpace(nick)
	if nick == "" || strings.TrimSpace(text) == "" {
		return SentMessage{}, errors.New("nick and text are required")
	}
	conn, err := s.waitConn(ctx)
	if err != nil {
		return SentMessage{}, err
	}
	lines := splitMessage(text)
	waiter := s.addSendWaiter(nick)
	defer s.removeSendWaiter(waiter)

	sent := 0
	for _, line := range lines {
		if err := conn.Privmsg(nick, line); err != nil {
			return SentMessage{}, formatSendError(nick, sent, len(lines), fmt.Errorf("irc privmsg: %w", err))
		}
		sent++
		if err := s.awaitSendAck(ctx, waiter); err != nil {
			if line == "" && isSendReject(err, ircevent.ERR_NOTEXTTOSEND) {
				continue
			}
			return SentMessage{}, formatSendError(nick, sent, len(lines), err)
		}
	}
	return SentMessage{Nick: nick, Lines: sent}, nil
}

// registerSendErrorCallbacks 订阅发送失败数字回复，供 [Service.Send] 在确认窗口内收取。
func (s *Service) registerSendErrorCallbacks(conn *ircevent.Connection) {
	for _, code := range sendErrorNumerics {
		conn.AddCallback(code, s.handleSendNumeric)
	}
}

// addSendWaiter 登记一次进行中的发送，必须在写出 PRIVMSG 之前调用以免漏掉快速 401。
func (s *Service) addSendWaiter(nick string) *sendWaiter {
	w := &sendWaiter{nick: nick, ch: make(chan error, 1)}
	s.mu.Lock()
	s.pending = append(s.pending, w)
	s.mu.Unlock()
	return w
}

// removeSendWaiter 取消登记，避免后续无关错误误伤已经结束的 Send。
func (s *Service) removeSendWaiter(w *sendWaiter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.pending[:0]
	for _, cur := range s.pending {
		if cur != w {
			out = append(out, cur)
		}
	}
	s.pending = out
}

// awaitSendAck 等待针对本次发送的服务器错误、确认窗口结束或 ctx 取消。
//
// 返回值：
//   - nil：窗口内没有收到针对该目标的失败数字回复，按 IRC 惯例视为发送成功。
//   - 非 nil：服务器拒绝投递，或等待被取消。
func (s *Service) awaitSendAck(ctx context.Context, w *sendWaiter) error {
	timer := time.NewTimer(s.cfg.SendAckTimeout)
	defer timer.Stop()
	select {
	case err := <-w.ch:
		return err
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// handleSendNumeric 把发送失败数字回复交给正在等待同一目标的 [sendWaiter]。
//
// 411/412 通常不带目标。仅当当前只有一次进行中的发送时才交给它，避免误伤并发发送。
func (s *Service) handleSendNumeric(msg ircmsg.Message) {
	fail := parseSendNumeric(msg)
	s.mu.Lock()
	defer s.mu.Unlock()
	if fail.target == "" {
		if fail.err != nil && len(s.pending) == 1 {
			s.deliverSendFail(s.pending[0], fail.err)
		}
		return
	}
	for _, w := range s.pending {
		if strings.EqualFold(w.nick, fail.target) {
			s.deliverSendFail(w, fail.err)
		}
	}
}

// deliverSendFail 非阻塞地把失败交给等待中的 Send；缓冲已满时丢弃重复错误。
func (s *Service) deliverSendFail(w *sendWaiter, err error) {
	select {
	case w.ch <- err:
	default:
	}
}

// sendNumeric 是一条已解析的发送失败数字回复。
type sendNumeric struct {
	// target 是 401/403/404 等回复里的目标 nick 或频道；411/412 通常为空。
	target string
	// err 是交给 [Service.Send] 的可读失败原因。
	err error
}

// parseSendNumeric 从 401/403/404 等回复里取出目标和可读错误。
func parseSendNumeric(msg ircmsg.Message) sendNumeric {
	code := msg.Command
	reason := numericReason(msg)
	err := &sendReject{code: code, text: fmt.Sprintf("%s %s: %s", code, numericName(code), reason)}
	switch code {
	case ircevent.ERR_NORECIPIENT, ircevent.ERR_NOTEXTTOSEND:
		return sendNumeric{err: err}
	}
	if len(msg.Params) < 2 {
		return sendNumeric{}
	}
	return sendNumeric{target: msg.Params[1], err: err}
}

// isSendReject 判断 err 是否为指定 IRC 数字的发送拒绝。
func isSendReject(err error, code string) bool {
	var rej *sendReject
	return errors.As(err, &rej) && rej.code == code
}

// numericReason 取数字回复的最后一个人读参数；缺失时退回整条命令名。
func numericReason(msg ircmsg.Message) string {
	if n := len(msg.Params); n > 0 {
		return msg.Params[n-1]
	}
	return msg.Command
}

// numericName 返回常见发送失败数字的协议名，便于工具错误直接给模型看。
func numericName(code string) string {
	switch code {
	case ircevent.ERR_NOSUCHNICK:
		return "ERR_NOSUCHNICK"
	case ircevent.ERR_NOSUCHCHANNEL:
		return "ERR_NOSUCHCHANNEL"
	case ircevent.ERR_CANNOTSENDTOCHAN:
		return "ERR_CANNOTSENDTOCHAN"
	case ircevent.ERR_TOOMANYTARGETS:
		return "ERR_TOOMANYTARGETS"
	case ircevent.ERR_NORECIPIENT:
		return "ERR_NORECIPIENT"
	case ircevent.ERR_NOTEXTTOSEND:
		return "ERR_NOTEXTTOSEND"
	case ircevent.ERR_NOTOPLEVEL:
		return "ERR_NOTOPLEVEL"
	case ircevent.ERR_WILDTOPLEVEL:
		return "ERR_WILDTOPLEVEL"
	default:
		return "ERR_SEND"
	}
}

// formatSendError 在发送失败时附上目标和已写出的行数，便于多行消息只发出一部分时排查。
func formatSendError(nick string, sent, total int, err error) error {
	if sent == 0 {
		return fmt.Errorf("irc send to %s: %w", nick, err)
	}
	return fmt.Errorf("irc send to %s: %w (sent %d of %d lines)", nick, err, sent, total)
}
