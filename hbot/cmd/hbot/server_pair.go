package main

import (
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/host"
	"github.com/spf13/cobra"
)

func newServerPairCmd(flags *serverFlags) *cobra.Command {
	var pairLabel string
	var pairRevokeOld bool
	cmd := &cobra.Command{
		Use:   "pair",
		Short: "Issue a one-time pairing code via local control socket",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := host.ResolveHome(flags.homeDir)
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
	cmd.Flags().StringVar(&pairLabel, "label", "", "Optional label for the paired client token")
	cmd.Flags().BoolVar(&pairRevokeOld, "revoke-old", false, "Revoke existing admin tokens when this code is redeemed")
	return cmd
}
