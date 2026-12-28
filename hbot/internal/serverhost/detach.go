//go:build !windows

package serverhost

import "syscall"

func detachSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

func requestServiceExit(error) {}
