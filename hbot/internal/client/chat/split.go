package chat

import (
	"strings"
	"unicode/utf8"
)

const maxPrivmsgBytes = 400

// splitOutgoing 把待发送文本拆成多条 PRIVMSG 正文。
//
// IRC 一行不能携带换行，单条正文也有长度上限。空行保留，用来维持段落间隔。
func splitOutgoing(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var out []string
	for _, line := range strings.Split(text, "\n") {
		out = append(out, splitLongLine(line)...)
	}
	return out
}

func splitLongLine(line string) []string {
	if line == "" {
		return []string{""}
	}
	var out []string
	for len(line) > maxPrivmsgBytes {
		n := maxPrivmsgBytes
		for n > 0 && !utf8.RuneStart(line[n]) {
			n--
		}
		if n == 0 {
			n = maxPrivmsgBytes
		}
		out = append(out, line[:n])
		line = line[n:]
	}
	return append(out, line)
}
