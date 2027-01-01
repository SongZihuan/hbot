package main

import (
	"encoding/json"

	"github.com/spf13/cobra"
)

func newOpsStatusCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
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
}

func newOpsLogsCmd(requireRemote opsClientFactory) *cobra.Command {
	var logLines int
	cmd := &cobra.Command{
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
	cmd.Flags().IntVarP(&logLines, "lines", "n", 50, "Number of trailing log lines to show")
	return cmd
}
