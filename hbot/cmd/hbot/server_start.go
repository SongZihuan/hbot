package main

import (
	"github.com/SongZihuan/hbot/hbot/internal/server/serverhost"
	"github.com/spf13/cobra"
)

// newServerStartCmd 创建 `hbot server start` 子命令，在前台启动宿主服务。
func newServerStartCmd(flags *serverFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Start the hbot server in the foreground",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := serverhost.ResolveHome(flags.homeDir)
			if err != nil {
				return err
			}
			return serverhost.RunForeground(c.Context(), dir, flags.configPath)
		},
	}
}
