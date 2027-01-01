package main

import (
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsproto"
	"github.com/SongZihuan/hbot/hbot/internal/server/serverhost"
	"github.com/spf13/cobra"
)

// newServerPairCmd 创建 `hbot server pair` 子命令，经本机控制套接字签发一次性配对码。
func newServerPairCmd(flags *serverFlags) *cobra.Command {
	var pairLabel string
	var pairRevokeOld bool
	cmd := &cobra.Command{
		Use:   "pair",
		Short: "Issue a one-time pairing code via local control socket",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := serverhost.ResolveHome(flags.homeDir)
			if err != nil {
				return err
			}
			res, err := serverhost.Pair(c.Context(), dir, opsproto.PairIssueRequest{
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
