package main

import (
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/app"
	"github.com/SongZihuan/hbot/hbot/internal/server/host"
	"github.com/spf13/cobra"
)

func newServerCmd() *cobra.Command {
	var homeDir string
	var configPath string

	cmd := &cobra.Command{
		Use:   "server",
		Short: "Manage hbot server and OS user service",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	cmd.PersistentFlags().StringVar(&homeDir, "home", "", "HBot home directory (default ~/.hbot)")
	cmd.PersistentFlags().StringVar(&configPath, "config", "", "Path to config.yaml")

	var forceInit bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize server home directory and default config.yaml",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			path, err := app.Init(homeDir, configPath, forceInit)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "initialized %s\n", path)
			return err
		},
	}
	initCmd.Flags().BoolVar(&forceInit, "force", false, "Overwrite existing config.yaml")

	startCmd := &cobra.Command{
		Use:   "start",
		Short: "Start the hbot server in the foreground",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := host.ResolveHome(homeDir)
			if err != nil {
				return err
			}
			return host.RunForeground(c.Context(), dir, configPath)
		},
	}

	var pairLabel string
	var pairRevokeOld bool
	pairCmd := &cobra.Command{
		Use:   "pair",
		Short: "Issue a one-time pairing code via local control socket",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := host.ResolveHome(homeDir)
			if err != nil {
				return err
			}
			res, err := host.Pair(c.Context(), dir, host.PairRequest{
				Label:     pairLabel,
				RevokeOld: pairRevokeOld,
			})
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "pairing code (in-memory only, expires %s):\n%s\n", res.ExpiresAt.UTC().Format(time.RFC3339), res.Code)
			return err
		},
	}
	pairCmd.Flags().StringVar(&pairLabel, "label", "", "Optional label for the paired client token")
	pairCmd.Flags().BoolVar(&pairRevokeOld, "revoke-old", false, "Revoke existing admin tokens when this code is redeemed")

	svcCmd := &cobra.Command{
		Use:   "service",
		Short: "Manage user-level OS service (macOS launchd / Linux systemd)",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	for _, action := range []string{"install", "uninstall", "start", "stop", "restart", "status"} {
		action := action
		svcCmd.AddCommand(&cobra.Command{
			Use:   action,
			Short: action + " user-level hbot-server service",
			Args:  cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				dir, err := host.ResolveHome(homeDir)
				if err != nil {
					return err
				}
				out, err := host.ControlService(dir, configPath, action)
				if err != nil {
					return err
				}
				if out != "" {
					_, err = fmt.Fprintln(c.OutOrStdout(), out)
				}
				return err
			},
		})
	}

	cmd.AddCommand(initCmd, startCmd, pairCmd, svcCmd)
	return cmd
}
