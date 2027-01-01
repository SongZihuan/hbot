package serverhost

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

// readLogTail prints the last lines of <home>/server.log.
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
