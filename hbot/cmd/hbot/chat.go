package main

import (
	"fmt"
	"strings"
	"time"

	chatcli "github.com/SongZihuan/hbot/hbot/internal/client/chat"
	clientcfg "github.com/SongZihuan/hbot/hbot/internal/client/config"
	"github.com/spf13/cobra"
)

func newChatCmd() *cobra.Command {
	var user, to, addr, password, clientConfig, since, waitRaw string
	var tls, jsonOut, follow bool

	cmd := &cobra.Command{
		Use:   "chat",
		Short: "Talk to a running bot over the IRC development channel",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	cmd.PersistentFlags().StringVar(&user, "user", "", "IRC nickname used by this client")
	cmd.PersistentFlags().StringVar(&to, "to", "", "Bot IRC nickname (default from client.yaml or hbot)")
	cmd.PersistentFlags().StringVar(&addr, "addr", "", "IRC server address (overrides client.yaml)")
	cmd.PersistentFlags().StringVar(&password, "password", "", "IRC server or SASL password (overrides client.yaml)")
	cmd.PersistentFlags().BoolVar(&tls, "tls", false, "Connect with TLS")
	cmd.PersistentFlags().BoolVar(&jsonOut, "json", false, "Print one JSON object per line")
	cmd.PersistentFlags().StringVar(&clientConfig, "client-config", "", "Path to client.yaml (default ~/.hbot/client.yaml)")

	resolve := func(c *cobra.Command) (chatcli.Options, error) {
		path, err := clientcfg.ResolvePath(clientConfig)
		if err != nil {
			return chatcli.Options{}, err
		}
		cfg, err := clientcfg.Load(path)
		if err != nil {
			return chatcli.Options{}, err
		}
		opt := chatcli.Options{
			Addr: firstNonEmpty(addr, cfg.IRC.Addr, "127.0.0.1:6667"), Password: firstNonEmpty(password, cfg.IRC.Password),
			User: strings.TrimSpace(user), To: firstNonEmpty(to, cfg.IRC.Nick, "hbot"),
			TLS: cfg.IRC.TLS, JSON: jsonOut, Out: c.OutOrStdout(), Err: c.ErrOrStderr(),
		}
		if c.Flags().Changed("tls") {
			opt.TLS = tls
		}
		return opt, nil
	}

	sendCmd := &cobra.Command{
		Use: "send [flags] <text>", Short: "Send a private message to the bot", Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			opt, err := resolve(c)
			if err != nil {
				return err
			}
			if strings.TrimSpace(waitRaw) != "" {
				d, err := time.ParseDuration(waitRaw)
				if err != nil {
					return fmt.Errorf("invalid --wait: %w", err)
				}
				opt.Wait = d
			}
			return chatcli.Send(c.Context(), opt, args[0])
		},
	}
	sendCmd.Flags().StringVar(&waitRaw, "wait", "", "Wait up to this duration for a bot reply")

	tailCmd := &cobra.Command{
		Use: "tail", Short: "Read IRC history with the bot and optionally follow new messages", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			opt, err := resolve(c)
			if err != nil {
				return err
			}
			opt.Follow, opt.Since = follow, since
			return chatcli.Tail(c.Context(), opt)
		},
	}
	tailCmd.Flags().BoolVar(&follow, "follow", false, "Keep receiving messages after history")
	tailCmd.Flags().StringVar(&since, "since", "", "History start as RFC3339 time or msgid")
	cmd.AddCommand(sendCmd, tailCmd)
	return cmd
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
