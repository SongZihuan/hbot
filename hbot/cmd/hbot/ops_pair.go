package main

import (
	"fmt"

	clientapp "github.com/SongZihuan/hbot/hbot/internal/client/app"
	"github.com/spf13/cobra"
)

// newOpsPairCmd 创建 `hbot ops pair` 子命令，用一次性配对码兑换管理员令牌并写入 client.yaml。
func newOpsPairCmd(flags *opsFlags) *cobra.Command {
	var pairCode, pairLabel string
	cmd := &cobra.Command{
		Use:   "pair",
		Short: "Exchange a one-time pairing code for an Ops admin token and save client.yaml",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			res, err := clientapp.Pair(c.Context(), flags.options(), pairCode, pairLabel)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "paired with %s (token %s saved to %s)\n", res.URL, res.TokenID, res.ConfigPath)
			return err
		},
	}
	cmd.Flags().StringVar(&pairCode, "code", "", "One-time pairing code printed by `hbot server pair`")
	cmd.Flags().StringVar(&pairLabel, "label", "", "Optional label for this client token")
	return cmd
}
