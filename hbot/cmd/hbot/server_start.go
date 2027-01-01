package main

import (
	"github.com/SongZihuan/hbot/hbot/internal/server/host"
	"github.com/spf13/cobra"
)

func newServerStartCmd(flags *serverFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Start the hbot server in the foreground",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := host.ResolveHome(flags.homeDir)
			if err != nil {
				return err
			}
			return host.RunForeground(c.Context(), dir, flags.configPath)
		},
	}
}
