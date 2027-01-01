//go:build !windows

package serverhost

// requestServiceExit 在非 Windows 平台上为空操作，由进程主流程自然返回退出码。
func requestServiceExit(error) {}
