package main

import "github.com/spf13/cobra"

// serverFlags 保存 `server` 命令树的持久标志。
type serverFlags struct {
	// homeDir 是宿主根目录覆写路径（默认 `~/.hbot`）。
	homeDir string
	// configPath 是宿主 `config.yaml` 文件路径覆写。
	configPath string
}

// newServerCmd 组装 hbot server 及其子命令。
func newServerCmd() *cobra.Command {
	flags := &serverFlags{}
	cmd := &cobra.Command{
		Use:   "server",
		Short: "管理 hbot 服务端与操作系统用户服务",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	cmd.PersistentFlags().StringVar(&flags.homeDir, "home", "", "HBot 主目录路径（默认 ~/.hbot）")
	cmd.PersistentFlags().StringVar(&flags.configPath, "config", "", "服务端配置文件 config.yaml 路径")

	cmd.AddCommand(
		newServerInitCmd(flags),
		newServerStartCmd(flags),
		newServerPairCmd(flags),
		newServerServiceCmd(flags),
	)
	return cmd
}
