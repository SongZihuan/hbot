package eventlog

import (
	"encoding/json"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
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

// redactValue 用反射递归脱敏任意载荷中的字符串与 []byte。
//
// 不走 JSON 往返，避免大整数被收成 float64，也避免嵌套 []byte 被编成 base64。
func redactValue(v any, secrets []string) any {
	return redactReflect(reflect.ValueOf(v), secrets, make(map[uintptr]struct{}))
}

// redactReflect 按反射种类脱敏；指针与循环引用用 seen 断开。
func redactReflect(v reflect.Value, secrets []string, seen map[uintptr]struct{}) any {
	if !v.IsValid() {
		return nil
	}
	for v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		if v.Kind() == reflect.Pointer {
			ptr := v.Pointer()
			if _, ok := seen[ptr]; ok {
				return nil
			}
			seen[ptr] = struct{}{}
		}
		v = v.Elem()
	}
	if v.Type() == reflect.TypeOf(time.Time{}) {
		return v.Interface()
	}
	switch v.Kind() {
	case reflect.String:
		return Redact(v.String(), secrets)
	case reflect.Slice, reflect.Array:
		return redactSlice(v, secrets, seen)
	case reflect.Map:
		return redactMap(v, secrets, seen)
	case reflect.Struct:
		return redactStruct(v, secrets, seen)
	default:
		if v.CanInterface() {
			return v.Interface()
		}
		return nil
	}
}

// redactSlice 把 []byte 当文本脱敏，其余元素逐项递归。
func redactSlice(v reflect.Value, secrets []string, seen map[uintptr]struct{}) any {
	if v.Kind() == reflect.Slice && v.IsNil() {
		return nil
	}
	if v.Type().Elem().Kind() == reflect.Uint8 {
		if v.Kind() == reflect.Array {
			buf := make([]byte, v.Len())
			reflect.Copy(reflect.ValueOf(buf), v)
			return Redact(string(buf), secrets)
		}
		return Redact(string(v.Bytes()), secrets)
	}
	out := make([]any, v.Len())
	for i := 0; i < v.Len(); i++ {
		out[i] = redactReflect(v.Index(i), secrets, seen)
	}
	return out
}

// redactMap 复制并脱敏 map 的键和值；非字符串键先编码成 JSON 文本再作为对象键。
func redactMap(v reflect.Value, secrets []string, seen map[uintptr]struct{}) any {
	if v.IsNil() {
		return nil
	}
	out := make(map[string]any, v.Len())
	iter := v.MapRange()
	for iter.Next() {
		key := iter.Key()
		name := ""
		if key.Kind() == reflect.String {
			name = Redact(key.String(), secrets)
		} else if key.CanInterface() {
			name = strings.TrimSpace(strings.ReplaceAll(strings.Trim(jsonKey(key.Interface()), `"`), `\"`, `"`))
		}
		out[name] = redactReflect(iter.Value(), secrets, seen)
	}
	return out
}

// jsonKey 把非字符串 map 键编码成稳定文本，失败时退回空串。
func jsonKey(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw)
}

// redactStruct 把导出字段收成 map，字段名优先使用 json tag。
func redactStruct(v reflect.Value, secrets []string, seen map[uintptr]struct{}) any {
	t := v.Type()
	out := make(map[string]any, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.PkgPath != "" {
			continue
		}
		name := field.Name
		if tag := field.Tag.Get("json"); tag != "" {
			if tag == "-" {
				continue
			}
			if comma := strings.IndexByte(tag, ','); comma >= 0 {
				tag = tag[:comma]
			}
			if tag != "" {
				name = tag
			}
		}
		out[name] = redactReflect(v.Field(i), secrets, seen)
	}
	return out
}
