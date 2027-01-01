package serverhost

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

// readLogTail 读取 `<home>/server.log` 的末尾 lines 行并写入 out。
//
// 当 lines 小于等于 0 时默认为 50 行；当 out 为 nil 时输出到标准输出。
func readLogTail(home string, lines int, out io.Writer) error {
	if lines <= 0 {
		lines = 50
	}
	if out == nil {
		out = os.Stdout
	}
	path := LogPath(home)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("serverhost: log file not found: %s", path)
	}
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	_, err = out.Write(lastNLines(data, lines))
	return err
}

// lastNLines 返回 data 末尾最多 n 行的字节切片视图。
func lastNLines(data []byte, n int) []byte {
	if n <= 0 || len(data) == 0 {
		return nil
	}
	trimmed := bytes.TrimRight(data, "\n")
	count := 0
	for i := len(trimmed) - 1; i >= 0; i-- {
		if trimmed[i] == '\n' {
			count++
			if count == n {
				return data[i+1:]
			}
		}
	}
	return data
}
