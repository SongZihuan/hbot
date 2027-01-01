package main

import (
	"fmt"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/spf13/cobra"
)

func newServerInitCmd(flags *serverFlags) *cobra.Command {
	var forceInit bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize server home directory and default config.yaml",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			path, err := config.Init(flags.homeDir, flags.configPath, forceInit)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "initialized %s\n", path)
			return err
		},
	}
	cmd.Flags().BoolVar(&forceInit, "force", false, "Overwrite existing config.yaml")
	return cmd
}
