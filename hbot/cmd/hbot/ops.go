package main

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/SongZihuan/hbot/hbot/internal/app"
	"github.com/spf13/cobra"
)

func newOpsCmd(homeOverride, configOverride *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ops",
		Short: "Offline operations and bot state management",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}

	botCmd := &cobra.Command{Use: "bot", Short: "Manage configured bots"}
	botCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List configured bots",
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := app.Validate(*homeOverride, *configOverride)
			if err != nil {
				return err
			}
			for _, b := range cfg.Bots {
				fmt.Printf("%s\t%s/%s\n", b.ID, b.LLM.Provider, b.LLM.Model)
			}
			return nil
		},
	})

	vaultCmd := &cobra.Command{Use: "vault", Short: "Manage isolated credentials in vault"}
	vaultCmd.AddCommand(
		&cobra.Command{
			Use:   "set <bot_id> <scope>",
			Short: "Store a credential read from stdin (never passed as CLI arg)",
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				data, err := io.ReadAll(bufio.NewReader(cmd.InOrStdin()))
				if err != nil {
					return err
				}
				secret := strings.TrimSpace(string(data))
				if secret == "" {
					return fmt.Errorf("empty secret on stdin")
				}
				if err := app.VaultSet(*homeOverride, *configOverride, args[0], args[1], secret); err != nil {
					return err
				}
				fmt.Printf("stored credential %s/%s\n", args[0], args[1])
				return nil
			},
		},
		&cobra.Command{
			Use:   "list <bot_id>",
			Short: "List stored credential scopes (names only)",
			Args:  cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				scopes, err := app.VaultList(*homeOverride, *configOverride, args[0])
				if err != nil {
					return err
				}
				for _, s := range scopes {
					fmt.Println(s)
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "delete <bot_id> <scope>",
			Short: "Delete a stored credential",
			Args:  cobra.ExactArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				return app.VaultDelete(*homeOverride, *configOverride, args[0], args[1])
			},
		},
	)

	migrateCmd := &cobra.Command{Use: "migrate", Short: "Export or import bot light state bundles"}
	migrateCmd.AddCommand(
		&cobra.Command{
			Use:   "export <bot_id> <out.tar.gz>",
			Short: "Export a bot light state bundle",
			Args:  cobra.ExactArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				return app.ExportBundle(*homeOverride, *configOverride, args[0], args[1])
			},
		},
		&cobra.Command{
			Use:   "import <bot_id> <in.tar.gz>",
			Short: "Import a bot light state bundle",
			Args:  cobra.ExactArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				return app.ImportBundle(*homeOverride, *configOverride, args[0], args[1])
			},
		},
	)

	hookCmd := &cobra.Command{Use: "hook", Short: "Inspect or remove persisted bot lifecycle hooks"}
	hookCmd.AddCommand(
		&cobra.Command{
			Use:   "list <bot_id>",
			Short: "List mounted lifecycle hooks for a bot",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				hooks, err := app.HookList(cmd.Context(), *homeOverride, *configOverride, args[0])
				if err != nil {
					return err
				}
				for _, h := range hooks {
					fmt.Printf("%s\t%s\t%s\torder=%d\n", h.ID, h.Slot, h.Tool, h.Order)
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "delete <bot_id> <hook_id>",
			Short: "Remove a mounted lifecycle hook for a bot",
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := app.HookDelete(cmd.Context(), *homeOverride, *configOverride, args[0], args[1]); err != nil {
					return err
				}
				fmt.Printf("deleted hook %s for %s\n", args[1], args[0])
				return nil
			},
		},
	)

	cmd.AddCommand(botCmd, hookCmd, vaultCmd, migrateCmd)
	return cmd
}
