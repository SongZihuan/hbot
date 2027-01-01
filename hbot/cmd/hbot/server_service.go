package main

import (
	"fmt"

	"github.com/SongZihuan/hbot/hbot/internal/server/app"
	"github.com/spf13/cobra"
)

// newServerServiceCmd 创建 `hbot server service` 命令组，管理用户级系统服务。
func newServerServiceCmd(flags *serverFlags) *cobra.Command {
	svcCmd := &cobra.Command{
		Use:   "service",
		Short: "管理用户级系统服务（macOS launchd / Linux systemd）",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	for _, action := range []string{"install", "uninstall", "start", "stop", "restart", "status"} {
		svcCmd.AddCommand(newServerServiceActionCmd(flags, action))
	}
	return svcCmd
}

// serviceActionShort 返回用户级系统服务动作子命令的中文简介。
func serviceActionShort(action string) string {
	switch action {
	case "install":
		return "安装用户级 hbot-server 服务"
	case "uninstall":
		return "卸载用户级 hbot-server 服务"
	case "start":
		return "启动用户级 hbot-server 服务"
	case "stop":
		return "停止用户级 hbot-server 服务"
	case "restart":
		return "重启用户级 hbot-server 服务"
	case "status":
		return "查看用户级 hbot-server 服务状态"
	default:
		return action + " 用户级 hbot-server 服务"
	}
}

// newServerServiceActionCmd 创建单个系统服务动作子命令（如 install、start、status）。
func newServerServiceActionCmd(flags *serverFlags, action string) *cobra.Command {
	return &cobra.Command{
		Use:   action,
		Short: serviceActionShort(action),
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := app.ResolveHome(flags.homeDir)
			if err != nil {
				return err
			}
			out, err := app.ControlService(dir, flags.configPath, action)
			if err != nil {
				return err
			}
			if out != "" {
				_, err = fmt.Fprintln(c.OutOrStdout(), out)
			}
			return err
		},
	}
}
