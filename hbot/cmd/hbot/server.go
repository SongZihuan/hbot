package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/app"
	"github.com/SongZihuan/hbot/hbot/internal/server/host"
	"github.com/spf13/cobra"
)

func newServerCmd(homeOverride, configOverride *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "server",
		Short: "Manage hbot background server daemon and OS user service",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}

	var forceInit bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize server home directory and default config.yaml",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			path, err := app.Init(*homeOverride, *configOverride, forceInit)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "initialized %s\n", path)
			return err
		},
	}
	initCmd.Flags().BoolVar(&forceInit, "force", false, "Overwrite existing config.yaml")

	var foreground bool
	startCmd := &cobra.Command{
		Use:   "start",
		Short: "Start the hbot server (detached background daemon by default)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := host.ResolveHome(*homeOverride)
			if err != nil {
				return err
			}
			if foreground {
				return host.RunForeground(c.Context(), dir, *configOverride)
			}
			if err := host.Spawn(c.Context(), dir, *configOverride); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "started %s (logs: %s)\n", dir, host.LogPath(dir))
			return err
		},
	}
	startCmd.Flags().BoolVar(&foreground, "foreground", false, "Run server in the foreground")

	stopCmd := &cobra.Command{
		Use:   "stop",
		Short: "Gracefully stop the running hbot server via control socket",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := host.ResolveHome(*homeOverride)
			if err != nil {
				return err
			}
			if err := host.Halt(c.Context(), dir); err != nil {
				return err
			}
			_, err = fmt.Fprintln(c.OutOrStdout(), "stopped")
			return err
		},
	}

	restartCmd := &cobra.Command{
		Use:   "restart",
		Short: "Restart the background hbot server",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := host.ResolveHome(*homeOverride)
			if err != nil {
				return err
			}
			if st, err := host.Probe(c.Context(), dir); err == nil && (st.State == "running" || st.State == "starting") {
				if err := host.Halt(c.Context(), dir); err != nil {
					return err
				}
			}
			if err := host.Spawn(c.Context(), dir, *configOverride); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "restarted %s (logs: %s)\n", dir, host.LogPath(dir))
			return err
		},
	}

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Show server status from control socket",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := host.ResolveHome(*homeOverride)
			if err != nil {
				return err
			}
			st, err := host.Probe(c.Context(), dir)
			if err != nil {
				return err
			}
			return json.NewEncoder(c.OutOrStdout()).Encode(st)
		},
	}

	var pairLabel string
	var pairRevokeOld bool
	pairCmd := &cobra.Command{
		Use:   "pair",
		Short: "Issue a one-time pairing code via local control socket",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := host.ResolveHome(*homeOverride)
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

	validateCmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate server configuration offline",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cfg, err := app.Validate(*homeOverride, *configOverride)
			if err != nil {
				return err
			}
			if len(cfg.BotErrors) > 0 {
				ids := make([]string, 0, len(cfg.BotErrors))
				for id := range cfg.BotErrors {
					ids = append(ids, id)
				}
				sort.Strings(ids)
				for _, id := range ids {
					_, _ = fmt.Fprintf(c.ErrOrStderr(), "bot %s: %s\n", id, cfg.BotErrors[id])
				}
				return fmt.Errorf("config invalid (%d bot error(s))", len(cfg.BotErrors))
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "config valid (%d bot(s))\n", len(cfg.Bots))
			return err
		},
	}

	var logLines int
	var logFollow bool
	logsCmd := &cobra.Command{
		Use:   "logs",
		Short: "View server daemon logs",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := host.ResolveHome(*homeOverride)
			if err != nil {
				return err
			}
			return host.TailLogs(c.Context(), dir, logLines, logFollow, c.OutOrStdout())
		},
	}
	logsCmd.Flags().IntVarP(&logLines, "lines", "n", 50, "Number of trailing log lines to show")
	logsCmd.Flags().BoolVarP(&logFollow, "follow", "f", false, "Follow appended log output")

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
				dir, err := host.ResolveHome(*homeOverride)
				if err != nil {
					return err
				}
				out, err := host.ControlService(dir, *configOverride, action)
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

	cmd.AddCommand(initCmd, startCmd, stopCmd, restartCmd, statusCmd, pairCmd, validateCmd, logsCmd, svcCmd)
	return cmd
}
