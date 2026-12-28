package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	clientcfg "github.com/SongZihuan/hbot/hbot/internal/client/config"
	clientops "github.com/SongZihuan/hbot/hbot/internal/client/ops"
	"github.com/SongZihuan/hbot/hbot/internal/server/app"
	"github.com/spf13/cobra"
)

func newOpsCmd(homeOverride, configOverride *string) *cobra.Command {
	var opsURLFlag, opsTokenFlag, clientConfigFlag string
	var forceLocal bool

	resolveRemote := func() (*clientops.Client, bool, error) {
		if forceLocal {
			return nil, false, nil
		}
		_, urlStr, tok, err := clientcfg.ResolveOps(clientConfigFlag, opsURLFlag, opsTokenFlag)
		if err != nil {
			return nil, false, err
		}
		if urlStr == "" {
			return nil, false, nil
		}
		cli, err := clientops.New(urlStr, tok, 0)
		if err != nil {
			return nil, false, err
		}
		return cli, true, nil
	}

	requireRemote := func() (*clientops.Client, error) {
		_, urlStr, tok, err := clientcfg.ResolveOps(clientConfigFlag, opsURLFlag, opsTokenFlag)
		if err != nil {
			return nil, err
		}
		if urlStr == "" {
			return nil, fmt.Errorf("remote ops URL not configured (run `hbot ops pair` or pass --url)")
		}
		return clientops.New(urlStr, tok, 0)
	}

	cmd := &cobra.Command{
		Use:   "ops",
		Short: "Local offline or remote HTTP operations and bot state management",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	cmd.PersistentFlags().StringVar(&opsURLFlag, "url", "", "Remote Ops server URL (overrides HBOT_OPS_URL / client.yaml)")
	cmd.PersistentFlags().StringVar(&opsTokenFlag, "token", "", "Remote Ops admin token (overrides HBOT_OPS_TOKEN / client.yaml)")
	cmd.PersistentFlags().StringVar(&clientConfigFlag, "client-config", "", "Path to client.yaml (default ~/.hbot/client.yaml)")
	cmd.PersistentFlags().BoolVar(&forceLocal, "local", false, "Force local offline file mode even if client.yaml is configured")

	var pairCode, pairLabel string
	pairCmd := &cobra.Command{
		Use:   "pair",
		Short: "Exchange a one-time pairing code for an Ops admin token and save client.yaml",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			path, urlStr, _, err := clientcfg.ResolveOps(clientConfigFlag, opsURLFlag, opsTokenFlag)
			if err != nil {
				return err
			}
			if strings.TrimSpace(urlStr) == "" {
				return fmt.Errorf("--url is required for pairing")
			}
			if strings.TrimSpace(pairCode) == "" {
				return fmt.Errorf("--code is required for pairing")
			}
			cli, err := clientops.New(urlStr, "", 0)
			if err != nil {
				return err
			}
			res, err := cli.RedeemPair(c.Context(), pairCode, pairLabel)
			if err != nil {
				return err
			}
			if err := clientcfg.Save(path, clientcfg.Config{OpsURL: urlStr, OpsToken: res.Token}); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "paired with %s (token %s saved to %s)\n", urlStr, res.TokenID, path)
			return err
		},
	}
	pairCmd.Flags().StringVar(&pairCode, "code", "", "One-time pairing code printed by `hbot server pair`")
	pairCmd.Flags().StringVar(&pairLabel, "label", "", "Optional label for this client token")

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Query remote server status via Ops API",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			st, err := cli.Status(c.Context())
			if err != nil {
				return err
			}
			return json.NewEncoder(c.OutOrStdout()).Encode(st)
		},
	}

	var logLines int
	logsCmd := &cobra.Command{
		Use:   "logs",
		Short: "View trailing logs from remote server via Ops API",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			return cli.Logs(c.Context(), logLines, c.OutOrStdout())
		},
	}
	logsCmd.Flags().IntVarP(&logLines, "lines", "n", 50, "Number of trailing log lines to show")

	botCmd := &cobra.Command{Use: "bot", Short: "Manage configured bots"}
	botCmd.AddCommand(
		&cobra.Command{
			Use:   "list",
			Short: "List configured bots (and live status when remote)",
			RunE: func(c *cobra.Command, _ []string) error {
				cli, remote, err := resolveRemote()
				if err != nil {
					return err
				}
				if remote {
					list, err := cli.ListBots(c.Context())
					if err != nil {
						return err
					}
					for _, b := range list {
						_, _ = fmt.Fprintf(c.OutOrStdout(), "%s\t%s\t%s/%s\n", b.ID, b.State, b.Provider, b.Model)
					}
					return nil
				}
				cfg, err := app.Validate(*homeOverride, *configOverride)
				if err != nil {
					return err
				}
				for _, b := range cfg.Bots {
					_, _ = fmt.Fprintf(c.OutOrStdout(), "%s\t%s/%s\n", b.ID, b.LLM.Provider, b.LLM.Model)
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "start <bot_id>",
			Short: "Start a single bot on the remote server",
			Args:  cobra.ExactArgs(1),
			RunE: func(c *cobra.Command, args []string) error {
				cli, err := requireRemote()
				if err != nil {
					return err
				}
				if err := cli.StartBot(c.Context(), args[0]); err != nil {
					return err
				}
				_, err = fmt.Fprintf(c.OutOrStdout(), "started bot %s\n", args[0])
				return err
			},
		},
		&cobra.Command{
			Use:   "stop <bot_id>",
			Short: "Stop a single bot on the remote server",
			Args:  cobra.ExactArgs(1),
			RunE: func(c *cobra.Command, args []string) error {
				cli, err := requireRemote()
				if err != nil {
					return err
				}
				if err := cli.StopBot(c.Context(), args[0]); err != nil {
					return err
				}
				_, err = fmt.Fprintf(c.OutOrStdout(), "stopped bot %s\n", args[0])
				return err
			},
		},
		&cobra.Command{
			Use:   "restart <bot_id>",
			Short: "Restart a single bot on the remote server (reloads secrets)",
			Args:  cobra.ExactArgs(1),
			RunE: func(c *cobra.Command, args []string) error {
				cli, err := requireRemote()
				if err != nil {
					return err
				}
				if err := cli.RestartBot(c.Context(), args[0]); err != nil {
					return err
				}
				_, err = fmt.Fprintf(c.OutOrStdout(), "restarted bot %s\n", args[0])
				return err
			},
		},
	)

	secretCmd := &cobra.Command{Use: "secret", Short: "Manage isolated credentials in secret store"}
	secretCmd.AddCommand(
		&cobra.Command{
			Use:   "set <bot_id> <scope>",
			Short: "Store a credential read from stdin (sealed with X25519 when remote)",
			Args:  cobra.ExactArgs(2),
			RunE: func(c *cobra.Command, args []string) error {
				data, err := io.ReadAll(bufio.NewReader(c.InOrStdin()))
				if err != nil {
					return err
				}
				val := strings.TrimSpace(string(data))
				if val == "" {
					return fmt.Errorf("empty secret on stdin")
				}
				cli, remote, err := resolveRemote()
				if err != nil {
					return err
				}
				if remote {
					if err := cli.SetSecret(c.Context(), args[0], args[1], val); err != nil {
						return err
					}
					_, err = fmt.Fprintf(c.OutOrStdout(), "stored remote secret %s/%s\n", args[0], args[1])
					return err
				}
				if err := app.SecretSet(*homeOverride, *configOverride, args[0], args[1], val); err != nil {
					return err
				}
				_, err = fmt.Fprintf(c.OutOrStdout(), "stored secret %s/%s\n", args[0], args[1])
				return err
			},
		},
		&cobra.Command{
			Use:   "list <bot_id>",
			Short: "List stored credential scopes (names only)",
			Args:  cobra.ExactArgs(1),
			RunE: func(c *cobra.Command, args []string) error {
				cli, remote, err := resolveRemote()
				if err != nil {
					return err
				}
				var scopes []string
				if remote {
					scopes, err = cli.ListSecrets(c.Context(), args[0])
				} else {
					scopes, err = app.SecretList(*homeOverride, *configOverride, args[0])
				}
				if err != nil {
					return err
				}
				for _, s := range scopes {
					_, _ = fmt.Fprintln(c.OutOrStdout(), s)
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "delete <bot_id> <scope>",
			Short: "Delete a stored credential",
			Args:  cobra.ExactArgs(2),
			RunE: func(c *cobra.Command, args []string) error {
				cli, remote, err := resolveRemote()
				if err != nil {
					return err
				}
				if remote {
					return cli.DeleteSecret(c.Context(), args[0], args[1])
				}
				return app.SecretDelete(*homeOverride, *configOverride, args[0], args[1])
			},
		},
	)

	migrateCmd := &cobra.Command{Use: "migrate", Short: "Export or import bot light state bundles"}
	migrateCmd.AddCommand(
		&cobra.Command{
			Use:   "export <bot_id> <out.tar.gz>",
			Short: "Export a bot light state bundle",
			Args:  cobra.ExactArgs(2),
			RunE: func(c *cobra.Command, args []string) error {
				cli, remote, err := resolveRemote()
				if err != nil {
					return err
				}
				if remote {
					return cli.ExportBundle(c.Context(), args[0], args[1])
				}
				return app.ExportBundle(*homeOverride, *configOverride, args[0], args[1])
			},
		},
		&cobra.Command{
			Use:   "import <bot_id> <in.tar.gz>",
			Short: "Import a bot light state bundle",
			Args:  cobra.ExactArgs(2),
			RunE: func(c *cobra.Command, args []string) error {
				cli, remote, err := resolveRemote()
				if err != nil {
					return err
				}
				if remote {
					return cli.ImportBundle(c.Context(), args[0], args[1])
				}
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
			RunE: func(c *cobra.Command, args []string) error {
				cli, remote, err := resolveRemote()
				if err != nil {
					return err
				}
				if remote {
					hooks, err := cli.ListHooks(c.Context(), args[0])
					if err != nil {
						return err
					}
					for _, h := range hooks {
						_, _ = fmt.Fprintf(c.OutOrStdout(), "%s\t%s\t%s\torder=%d\n", h.ID, h.Slot, h.Tool, h.Order)
					}
					return nil
				}
				hooks, err := app.HookList(c.Context(), *homeOverride, *configOverride, args[0])
				if err != nil {
					return err
				}
				for _, h := range hooks {
					_, _ = fmt.Fprintf(c.OutOrStdout(), "%s\t%s\t%s\torder=%d\n", h.ID, h.Slot, h.Tool, h.Order)
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "delete <bot_id> <hook_id>",
			Short: "Remove a mounted lifecycle hook for a bot",
			Args:  cobra.ExactArgs(2),
			RunE: func(c *cobra.Command, args []string) error {
				cli, remote, err := resolveRemote()
				if err != nil {
					return err
				}
				if remote {
					if err := cli.DeleteHook(c.Context(), args[0], args[1]); err != nil {
						return err
					}
				} else {
					if err := app.HookDelete(c.Context(), *homeOverride, *configOverride, args[0], args[1]); err != nil {
						return err
					}
				}
				_, err = fmt.Fprintf(c.OutOrStdout(), "deleted hook %s for %s\n", args[1], args[0])
				return err
			},
		},
	)

	tokenCmd := &cobra.Command{Use: "token", Short: "Manage remote Ops admin tokens"}
	tokenCmd.AddCommand(
		&cobra.Command{
			Use:   "list",
			Short: "List Ops admin token metadata",
			Args:  cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				cli, err := requireRemote()
				if err != nil {
					return err
				}
				toks, err := cli.ListTokens(c.Context())
				if err != nil {
					return err
				}
				for _, t := range toks {
					_, _ = fmt.Fprintf(c.OutOrStdout(), "%s\t%s\trevoked=%t\t%s\n", t.ID, t.Label, t.Revoked, t.CreatedAt.Format("2006-01-02T15:04:05Z"))
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "issue [label]",
			Short: "Issue a new Ops admin token",
			Args:  cobra.MaximumNArgs(1),
			RunE: func(c *cobra.Command, args []string) error {
				cli, err := requireRemote()
				if err != nil {
					return err
				}
				label := ""
				if len(args) > 0 {
					label = args[0]
				}
				issued, err := cli.IssueToken(c.Context(), label)
				if err != nil {
					return err
				}
				return json.NewEncoder(c.OutOrStdout()).Encode(issued)
			},
		},
		&cobra.Command{
			Use:   "revoke <token_id>",
			Short: "Revoke an Ops admin token by ID",
			Args:  cobra.ExactArgs(1),
			RunE: func(c *cobra.Command, args []string) error {
				cli, err := requireRemote()
				if err != nil {
					return err
				}
				if err := cli.RevokeToken(c.Context(), args[0]); err != nil {
					return err
				}
				_, err = fmt.Fprintf(c.OutOrStdout(), "revoked token %s\n", args[0])
				return err
			},
		},
	)

	cmd.AddCommand(pairCmd, statusCmd, logsCmd, botCmd, hookCmd, secretCmd, migrateCmd, tokenCmd)
	return cmd
}
