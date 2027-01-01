package eventlog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"time"
)

// warnInterval 限制写入失败告警频率，避免磁盘故障时刷屏普通日志。
const warnInterval = time.Minute

// Options 配置一次事件日志打开。
type Options struct {
	// BotID 写入每条事件的 bot_id；必填。
	BotID string
	// DataDir 是该 Bot 的轻状态包目录；事件文件写到 DataDir/events/。
	DataDir string
	// RetainDays 是保留天数。0 表示默认 30 天；负数表示永久保留。
	RetainDays int
	// Secrets 是写入前要替换的已知密钥值。
	Secrets []string
	// SecretsFunc 可选，在写入每条事件时动态返回当前已知密钥值；与 [Options.Secrets] 合并参与脱敏。
	SecretsFunc func() []string
	// Warn 接收写入失败告警；为空时使用 slog.Default。
	Warn *slog.Logger
	// Now 可选，测试注入时钟；为空时使用 time.Now。
	Now func() time.Time
}

// Logger 把运行事件写成按天切分的 JSONL。
//
// Emit 与 Close 可并发调用。写入失败只告警，不向调用方返回错误，避免影响 Bot 主流程。
type Logger struct {
	// botID 写入每条事件。
	botID string
	// warn 是普通文本日志器，只用于写入失败告警。
	warn *slog.Logger
	// writer 是按天切换的底层 Writer；测试可替换为失败 Writer。
	writer io.Writer
	// handler 把事件编码为 JSON 行。
	handler slog.Handler
	// now 返回当前时间。
	now func() time.Time
	// daily 持有真实文件 Writer，Close 时释放句柄。
	daily *dailyWriter

	// mu 保护 closed 与 lastWarn，避免并发关闭和告警互相覆盖。
	mu sync.Mutex
	// closed 标记日志器已关闭；关闭后的 Emit 直接丢弃。
	closed bool
	// lastWarn 是最近一次写入失败告警时间。
	lastWarn time.Time
}

// Open 在 DataDir/events 下准备按天 JSONL Writer。
//
// RetainDays 为 0 时使用 [DefaultRetainDays]。打开失败返回错误，由调用方决定是否降级。
func Open(opts Options) (*Logger, error) {
	if opts.BotID == "" || opts.DataDir == "" {
		return nil, fmt.Errorf("eventlog: bot id and data dir are required")
	}
	if opts.RetainDays == 0 {
		opts.RetainDays = DefaultRetainDays
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Warn == nil {
		opts.Warn = slog.Default()
	}
	daily, err := openDaily(dailyOptions{
		dir:        filepath.Join(opts.DataDir, DirName),
		retainDays: opts.RetainDays,
		now:        opts.Now,
	})
	if err != nil {
		return nil, err
	}
	lg := &Logger{
		botID:  opts.BotID,
		warn:   opts.Warn,
		writer: daily,
		now:    opts.Now,
		daily:  daily,
	}
	lg.handler = newJSONHandler(handlerOptions{
		botID:       opts.BotID,
		writer:      lg,
		secrets:     opts.Secrets,
		secretsFunc: opts.SecretsFunc,
	})
	return lg, nil
}

// Emit 写入一条事件。event 成为 JSON 的 event 字段，attrs 成为其余字段。
func (l *Logger) Emit(event string, attrs ...slog.Attr) {
	if l == nil || l.handler == nil || l.isClosed() {
		return
	}
	rec := slog.NewRecord(l.now(), slog.LevelInfo, event, 0)
	rec.AddAttrs(attrs...)
	_ = l.handler.Handle(context.Background(), rec)
}

// Write 把已编码的 JSON 行交给底层 Writer；失败时告警并吞掉错误。
func (l *Logger) Write(p []byte) (int, error) {
	if l == nil || l.writer == nil || l.isClosed() {
		return len(p), nil
	}
	n, err := l.writer.Write(p)
	if err != nil {
		if !errors.Is(err, errClosed) {
			l.warnWrite(err)
		}
		return len(p), nil
	}
	return n, nil
}

// Close 关闭当前日志文件。重复调用是安全的。
func (l *Logger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	if l.daily == nil {
		return nil
	}
	return l.daily.Close()
}

// isClosed 报告日志器是否已经关闭。
func (l *Logger) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

// warnWrite 按 [warnInterval] 节流写入失败告警。
func (l *Logger) warnWrite(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if !l.lastWarn.IsZero() && now.Sub(l.lastWarn) < warnInterval {
		return
	}
	l.lastWarn = now
	l.warn.Warn("event log write failed", "bot_id", l.botID, "err", err)
}
