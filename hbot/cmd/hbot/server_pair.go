package main

import (
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/hbot/internal/server/app"
	"github.com/spf13/cobra"
)

// newServerPairCmd 创建 `hbot server pair` 子命令，经本机控制套接字签发一次性配对码。
func newServerPairCmd(flags *serverFlags) *cobra.Command {
	var pairLabel string
	var pairRevokeOld bool
	cmd := &cobra.Command{
		Use:   "pair",
		Short: "经本机控制套接字签发一次性配对码",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			dir, err := app.ResolveHome(flags.homeDir)
			if err != nil {
				return err
			}
			res, err := app.Pair(c.Context(), dir, opsapi.PairIssueRequest{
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
	cmd.Flags().StringVar(&pairLabel, "label", "", "配对后客户端令牌的可选标签")
	cmd.Flags().BoolVar(&pairRevokeOld, "revoke-old", false, "兑换该配对码时吊销已有管理员令牌")
	return cmd
}
