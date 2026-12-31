package eventlog

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// errClosed 表示 Writer 已关闭，后续写入不得重新打开文件。
var errClosed = errors.New("eventlog: closed")

// logFile 是按天日志文件需要的最小接口，便于在短写时回滚。
type logFile interface {
	io.WriteCloser
	Seek(offset int64, whence int) (int64, error)
	Truncate(size int64) error
}

// dailyOptions 配置按天切换的文件 Writer。
type dailyOptions struct {
	// dir 是 events/ 目录路径。
	dir string
	// retainDays 是保留天数；负数表示永久保留。
	retainDays int
	// now 返回当前时间，测试可注入固定时钟。
	now func() time.Time
}

// dailyWriter 按本地日历日把字节追加到 YYYY-MM-DD.jsonl，并在启动与跨日时清理过期文件。
type dailyWriter struct {
	// dir 是事件目录。
	dir string
	// retainDays 是保留天数；负数表示不清理。
	retainDays int
	// now 返回当前时间。
	now func() time.Time

	// mu 串行化跨日切换、写入与关闭。
	mu sync.Mutex
	// day 是当前打开文件对应的日历日。
	day string
	// file 是当前追加写入的文件句柄。
	file logFile
	// closed 标记 Writer 已关闭；关闭后 Write 直接失败，避免重新打开文件。
	closed bool
}

// openDaily 创建事件目录，并在启动时清理过期 JSONL。
func openDaily(opts dailyOptions) (*dailyWriter, error) {
	if err := os.MkdirAll(opts.dir, 0o700); err != nil {
		return nil, fmt.Errorf("eventlog: create dir: %w", err)
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	w := &dailyWriter{dir: opts.dir, retainDays: opts.retainDays, now: opts.now}
	if err := w.cleanupLocked(); err != nil {
		return nil, err
	}
	return w, nil
}

// Write 在需要时切换到当天文件后追加 p。
//
// 关闭后的写入返回 [errClosed]，不会重新打开文件。短写或失败时回滚到写入前的文件末尾，避免留下半行 JSON。
func (w *dailyWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, errClosed
	}
	if err := w.rotateLocked(); err != nil {
		return 0, err
	}
	return writeFull(w.file, p)
}

// Close 关闭当前日志文件，并拒绝后续写入重新打开。
func (w *dailyWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	w.day = ""
	return err
}

// writeFull 把 p 完整追加到文件末尾；失败时截断回写入前的长度。
func writeFull(f logFile, p []byte) (int, error) {
	off, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	n, err := f.Write(p)
	if err == nil && n == len(p) {
		return n, nil
	}
	if truncErr := f.Truncate(off); truncErr != nil && err == nil {
		err = truncErr
	}
	if err == nil {
		err = io.ErrShortWrite
	}
	return n, err
}

// rotateLocked 在日历日变化时关闭旧文件、打开新文件并清理过期日志。
func (w *dailyWriter) rotateLocked() error {
	if w.closed {
		return errClosed
	}
	day := w.now().Format("2006-01-02")
	if w.file != nil && w.day == day {
		return nil
	}
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	path := filepath.Join(w.dir, day+".jsonl")
	// 不用 O_APPEND：Windows 上该标志会去掉 FILE_WRITE_DATA，导致 Truncate 无法回滚短写。
	// 追加位置由 writeFull 在写入前 Seek 到文件末尾保证。
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("eventlog: open %s: %w", path, err)
	}
	w.file = f
	w.day = day
	return w.cleanupLocked()
}

// cleanupLocked 删除早于保留窗口的 YYYY-MM-DD.jsonl；retainDays < 0 时跳过。
//
// 保留窗口含当天：retainDays=30 时，日期 <= 今天减 30 天的文件会被删除。
func (w *dailyWriter) cleanupLocked() error {
	if w.retainDays < 0 {
		return nil
	}
	cutoff := dateOnly(w.now()).AddDate(0, 0, -w.retainDays)
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return fmt.Errorf("eventlog: list dir: %w", err)
	}
	for _, entry := range entries {
		w.removeExpired(entry.Name(), cutoff)
	}
	return nil
}

// removeExpired 在文件名是过期日切 JSONL 时删除它；无法解析的名字保持不动。
func (w *dailyWriter) removeExpired(name string, cutoff time.Time) {
	if !strings.HasSuffix(name, ".jsonl") {
		return
	}
	day, err := time.ParseInLocation("2006-01-02", strings.TrimSuffix(name, ".jsonl"), w.now().Location())
	if err != nil {
		return
	}
	if day.After(cutoff) {
		return
	}
	_ = os.Remove(filepath.Join(w.dir, name))
}

// dateOnly 去掉时分秒，便于按日历日比较保留窗口。
func dateOnly(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}
