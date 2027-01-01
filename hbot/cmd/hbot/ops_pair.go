package main

import (
	"fmt"
	"strings"

	clientcfg "github.com/SongZihuan/hbot/hbot/internal/client/config"
	clientops "github.com/SongZihuan/hbot/hbot/internal/client/ops"
	"github.com/spf13/cobra"
)

func newOpsPairCmd(flags *opsFlags) *cobra.Command {
	var pairCode, pairLabel string
	cmd := &cobra.Command{
		Use:   "pair",
		Short: "Exchange a one-time pairing code for an Ops admin token and save client.yaml",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			path, urlStr, _, err := clientcfg.ResolveOps(flags.clientConfig, flags.opsURL, flags.opsToken)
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
			cfg, err := clientcfg.Load(path)
			if err != nil {
				return err
			}
			cfg.OpsURL, cfg.OpsToken = urlStr, res.Token
			if err := clientcfg.Save(path, cfg); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "paired with %s (token %s saved to %s)\n", urlStr, res.TokenID, path)
			return err
		},
	}
	cmd.Flags().StringVar(&pairCode, "code", "", "One-time pairing code printed by `hbot server pair`")
	cmd.Flags().StringVar(&pairLabel, "label", "", "Optional label for this client token")
	return cmd
}
