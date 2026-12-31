package eventlog

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// secretPatterns 匹配常见密钥外形；已知密钥值仍优先按字面量替换。
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{10,}`),
	regexp.MustCompile(`sk-[A-Za-z0-9_\-]{20,}`),
	regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._\-+=/]+`),
	regexp.MustCompile(`ghp_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	regexp.MustCompile(`\d{8,}:[A-Za-z0-9_-]{30,}`),
	regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]+`),
}

// Redact 把已知密钥值和常见密钥格式替换成 [Redacted]。
//
// secrets 中短于 8 字节的值会被忽略，避免误伤普通短词。替换按密钥长度从长到短进行。
func Redact(s string, secrets []string) string {
	if s == "" {
		return s
	}
	ordered := uniqueSecrets(secrets)
	for _, secret := range ordered {
		s = strings.ReplaceAll(s, secret, Redacted)
	}
	for _, pat := range secretPatterns {
		s = pat.ReplaceAllString(s, Redacted)
	}
	return s
}

// uniqueSecrets 去重并按长度降序排列可用密钥，保证长密钥先被整段替换。
func uniqueSecrets(secrets []string) []string {
	seen := make(map[string]struct{}, len(secrets))
	out := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if len(secret) < minSecretLen {
			continue
		}
		if _, ok := seen[secret]; ok {
			continue
		}
		seen[secret] = struct{}{}
		out = append(out, secret)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// Truncate 把超过 [MaxPayloadBytes] 的文本截到合法 UTF-8 边界。
//
// 返回值：
//   - out：可写入日志的文本。
//   - orig：截断前的原始字节长度。
//   - cut：是否发生了截断。
func Truncate(s string) (out string, orig int, cut bool) {
	orig = len(s)
	if orig <= MaxPayloadBytes {
		return s, orig, false
	}
	out = s[:MaxPayloadBytes]
	for len(out) > 0 && !utf8.ValidString(out) {
		out = out[:len(out)-1]
	}
	return out, orig, true
}

// redactValue 递归脱敏 slog 属性值中的字符串。
func redactValue(v any, secrets []string) any {
	switch x := v.(type) {
	case string:
		return Redact(x, secrets)
	case []byte:
		return Redact(string(x), secrets)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = redactValue(item, secrets)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = redactValue(item, secrets)
		}
		return out
	default:
		return v
	}
}
