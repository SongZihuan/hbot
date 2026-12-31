package service

import (
	"strings"
	"unicode/utf8"
)

// maxPrivmsgBytes 是单条 PRIVMSG 正文的保守上限，给命令、目标和前缀留出余量。
const maxPrivmsgBytes = 400

// splitMessage 按 IRC 行长把文本拆成多条可发送的 PRIVMSG 正文。
//
// 先按换行切开，再把超长行按 UTF-8 边界截到 [maxPrivmsgBytes]。空文本返回 nil。
func splitMessage(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		out = append(out, splitLongLine(line)...)
	}
	return out
}

// splitLongLine 把单行按字节上限切开；空行保留为一条空消息，避免丢掉段落间隔。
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
