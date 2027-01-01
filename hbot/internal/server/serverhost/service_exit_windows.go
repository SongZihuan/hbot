//go:build windows

package serverhost

import "os"

// requestServiceExit 在 Windows 平台上按 err 是否为空显式结束服务进程。
func requestServiceExit(err error) {
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}
