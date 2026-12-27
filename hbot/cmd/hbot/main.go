package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/SongZihuan/hbot/hbot/internal/app"
	"github.com/spf13/cobra"
)

func main() {
	if err := newRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	var homeDir string
	var configPath string

	root := &cobra.Command{
		Use:   "hbot",
		Short: "Minimal open-source digital employee runtime and control plane",
	}
	root.PersistentFlags().StringVar(&homeDir, "home", "", "HBot home directory (default ~/.hbot)")
	root.PersistentFlags().StringVar(&configPath, "config", "", "Path to config.yaml")

	var forceInit bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize ~/.hbot/ and default config.yaml",
		RunE: func(_ *cobra.Command, _ []string) error {
			path, err := app.Init(homeDir, configPath, forceInit)
			if err != nil {
				return err
			}
			fmt.Printf("initialized %s\n", path)
			return nil
		},
	}
	initCmd.Flags().BoolVar(&forceInit, "force", false, "Overwrite existing config.yaml")

	validateCmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate configuration offline",
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := app.Validate(homeDir, configPath)
			if err != nil {
				return err
			}
			fmt.Printf("config valid (%d bot(s))\n", len(cfg.Bots))
			return nil
		},
	}

	startCmd := &cobra.Command{
		Use:   "start",
		Short: "Start all configured bots",
		RunE: func(_ *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return app.Run(ctx, homeDir, configPath)
		},
	}

	botCmd := &cobra.Command{Use: "bot", Short: "Manage configured bots"}
	botCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List configured bots",
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := app.Validate(homeDir, configPath)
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
				if err := app.VaultSet(homeDir, configPath, args[0], args[1], secret); err != nil {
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
				scopes, err := app.VaultList(homeDir, configPath, args[0])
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
				return app.VaultDelete(homeDir, configPath, args[0], args[1])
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
				return app.ExportBundle(homeDir, configPath, args[0], args[1])
			},
		},
		&cobra.Command{
			Use:   "import <bot_id> <in.tar.gz>",
			Short: "Import a bot light state bundle",
			Args:  cobra.ExactArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				return app.ImportBundle(homeDir, configPath, args[0], args[1])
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
				hooks, err := app.HookList(cmd.Context(), homeDir, configPath, args[0])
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
				if err := app.HookDelete(cmd.Context(), homeDir, configPath, args[0], args[1]); err != nil {
					return err
				}
				fmt.Printf("deleted hook %s for %s\n", args[1], args[0])
				return nil
			},
		},
	)

	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print hbot version",
		Run: func(_ *cobra.Command, _ []string) {
			fmt.Println("hbot " + app.Version)
		},
	}

	root.AddCommand(initCmd, validateCmd, startCmd, botCmd, hookCmd, vaultCmd, migrateCmd, versionCmd)
	return root
}
