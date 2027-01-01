package eventlog

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"time"
)

// handlerOptions 配置 JSON 事件 Handler。
type handlerOptions struct {
	// botID 写入每条记录的 bot_id。
	botID string
	// writer 接收已经编码好的 JSON 行。
	writer io.Writer
	// secrets 是写入前要替换的已知密钥值。
	secrets []string
	// secretsFunc 在写入每条事件时动态获取当前密钥值。
	secretsFunc func() []string
	// attrs 是 WithAttrs 累积的公共属性。
	attrs []slog.Attr
}

// jsonHandler 把 slog 记录编码成单行 JSON，字段名保持稳定以便外部工具分析。
type jsonHandler struct {
	opts handlerOptions
}

// newJSONHandler 构造并发安全的 JSON 事件 Handler。
func newJSONHandler(opts handlerOptions) *jsonHandler {
	return &jsonHandler{opts: opts}
}

// Enabled 始终接收事件记录；运行事件日志不按 slog 级别过滤。
func (h *jsonHandler) Enabled(context.Context, slog.Level) bool { return true }

// Handle 编码一条记录并写入底层 Writer。
func (h *jsonHandler) Handle(_ context.Context, rec slog.Record) error {
	payload := make(map[string]any, 8+len(h.opts.attrs)+rec.NumAttrs())
	ts := rec.Time
	if ts.IsZero() {
		ts = time.Now()
	}
	payload[FieldTime] = ts.UTC().Format(time.RFC3339Nano)
	payload[FieldBotID] = h.opts.botID
	payload[FieldEvent] = rec.Message
	for _, attr := range h.opts.attrs {
		h.putAttr(payload, attr)
	}
	rec.Attrs(func(attr slog.Attr) bool {
		h.putAttr(payload, attr)
		return true
	})
	truncateResult(payload)
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	line := Redact(string(raw), h.currentSecrets())
	if !json.Valid([]byte(line)) {
		return errInvalidRedactedJSON
	}
	_, err = h.opts.writer.Write(append([]byte(line), '\n'))
	return err
}

// currentSecrets 返回静态密钥与动态回调密钥合并后的切片，供单条事件脱敏使用。
func (h *jsonHandler) currentSecrets() []string {
	if h.opts.secretsFunc == nil {
		return h.opts.secrets
	}
	dynamic := h.opts.secretsFunc()
	if len(dynamic) == 0 {
		return h.opts.secrets
	}
	if len(h.opts.secrets) == 0 {
		return dynamic
	}
	merged := make([]string, 0, len(h.opts.secrets)+len(dynamic))
	merged = append(merged, h.opts.secrets...)
	return append(merged, dynamic...)
}

// errInvalidRedactedJSON 表示脱敏后的事件行不再是合法 JSON，调用方应丢弃该行。
var errInvalidRedactedJSON = errString("eventlog: redacted line is not valid JSON")

// errString 是不分配额外状态的错误字符串。
type errString string

// Error 返回错误文本。
func (e errString) Error() string { return string(e) }

// truncateResult 在序列化前截断工具结果字段，并记录原始字节长度。
func truncateResult(payload map[string]any) {
	text, ok := resultText(payload[FieldResult])
	if !ok {
		return
	}
	out, orig, cut := Truncate(text)
	if !cut {
		return
	}
	payload[FieldResult] = out
	payload[FieldResultBytes] = orig
	payload[FieldTruncated] = true
}

// resultText 把工具结果收成可截断文本；无法识别的类型保持原样。
func resultText(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case []byte:
		return string(x), true
	case json.RawMessage:
		return string(x), true
	default:
		return "", false
	}
}

// WithAttrs 返回带附加属性的 Handler 副本。
func (h *jsonHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := h.opts
	next.attrs = append(append([]slog.Attr{}, h.opts.attrs...), attrs...)
	return &jsonHandler{opts: next}
}

// WithGroup 对事件日志无分组语义，返回自身以保持接口完整。
func (h *jsonHandler) WithGroup(string) slog.Handler { return h }

// putAttr 把一条 slog 属性按原样写入 payload，脱敏留到整行序列化之后。
func (h *jsonHandler) putAttr(payload map[string]any, attr slog.Attr) {
	if attr.Key == "" {
		return
	}
	payload[attr.Key] = attrValue(attr.Value)
}

// attrValue 把 slog.Value 转成可 JSON 编码的 Go 值。
func attrValue(v slog.Value) any {
	v = v.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return v.String()
	case slog.KindBool:
		return v.Bool()
	case slog.KindInt64:
		return v.Int64()
	case slog.KindUint64:
		return v.Uint64()
	case slog.KindFloat64:
		return v.Float64()
	case slog.KindDuration:
		return v.Duration().Milliseconds()
	case slog.KindTime:
		return v.Time().UTC().Format(time.RFC3339Nano)
	case slog.KindGroup:
		group := v.Group()
		out := make(map[string]any, len(group))
		for _, attr := range group {
			out[attr.Key] = attrValue(attr.Value)
		}
		return out
	default:
		return v.Any()
	}
}
