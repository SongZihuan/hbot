//go:build windows

package host

import "os"

func requestServiceExit(err error) {
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}
