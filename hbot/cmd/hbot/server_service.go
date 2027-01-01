package main

import (
	"fmt"

	"github.com/SongZihuan/hbot/hbot/internal/server/serverhost"
	"github.com/spf13/cobra"
)

// newServerServiceCmd 创建 `hbot server service` 命令组，管理用户级系统服务。
func newServerServiceCmd(flags *serverFlags) *cobra.Command {
	svcCmd := &cobra.Command{
		Use:   "service",
		Short: "Manage user-level OS service (macOS launchd / Linux systemd)",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	for _, action := range []string{"install", "uninstall", "start", "stop", "restart", "status"} {
		svcCmd.AddCommand(newServerServiceActionCmd(flags, action))
	}
	return svcCmd
}

// newServerServiceActionCmd 创建单个系统服务动作子命令（如 install、start、status）。
func newServerServiceActionCmd(flags *serverFlags, action string) *cobra.Command {
	return &cobra.Command{
		Use:   action,
		Short: action + " user-level hbot-server service",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := serverhost.ResolveHome(flags.homeDir)
			if err != nil {
				return err
			}
			out, err := serverhost.ControlService(dir, flags.configPath, action)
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
