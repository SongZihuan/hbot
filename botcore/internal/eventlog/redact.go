package eventlog

import (
	"encoding/json"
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
// secrets 中短于 8 字节的值会被忽略，避免误伤普通短词。
// 除原文外，还会替换 encoding/json 转义后的密钥形态，避免 JSON 文本漏网。
// 替换按形态长度从长到短进行。
func Redact(s string, secrets []string) string {
	if s == "" {
		return s
	}
	for _, form := range secretForms(secrets) {
		s = strings.ReplaceAll(s, form, Redacted)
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

// secretForms 展开已知密钥的原文与 JSON 转义形态，并按长度降序排列。
func secretForms(secrets []string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, secret := range uniqueSecrets(secrets) {
		for _, form := range []string{secret, jsonEscapeContent(secret)} {
			if form == "" {
				continue
			}
			if _, ok := seen[form]; ok {
				continue
			}
			seen[form] = struct{}{}
			out = append(out, form)
		}
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// jsonEscapeContent 返回密钥经 JSON 字符串编码后去掉首尾引号的形态。
func jsonEscapeContent(secret string) string {
	raw, err := json.Marshal(secret)
	if err != nil || len(raw) < 2 {
		return secret
	}
	return string(raw[1 : len(raw)-1])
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

// redactValue 递归脱敏任意载荷中的字符串。
//
// 对 []string、结构体等 slog.Any 常见类型，先转成 JSON 再还原为可遍历的通用值。
func redactValue(v any, secrets []string) any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return Redact(x, secrets)
	case []byte:
		return Redact(string(x), secrets)
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
		return v
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return Redact(string(raw), secrets)
	}
	return redactDecoded(decoded, secrets)
}

// redactDecoded 遍历 JSON 还原后的通用值并脱敏其中的字符串。
func redactDecoded(v any, secrets []string) any {
	switch x := v.(type) {
	case string:
		return Redact(x, secrets)
	case []any:
		for i, item := range x {
			x[i] = redactDecoded(item, secrets)
		}
		return x
	case map[string]any:
		for k, item := range x {
			x[k] = redactDecoded(item, secrets)
		}
		return x
	default:
		return v
	}
}
