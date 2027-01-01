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
		Short: "Manage hbot server and OS user service",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	cmd.PersistentFlags().StringVar(&flags.homeDir, "home", "", "HBot home directory (default ~/.hbot)")
	cmd.PersistentFlags().StringVar(&flags.configPath, "config", "", "Path to config.yaml")

	cmd.AddCommand(
		newServerInitCmd(flags),
		newServerStartCmd(flags),
		newServerPairCmd(flags),
		newServerServiceCmd(flags),
	)
	return cmd
}
