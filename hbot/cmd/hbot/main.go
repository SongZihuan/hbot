package main

import (
	"fmt"
	"os"

	"github.com/SongZihuan/hbot/hbot/internal/server/app"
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

	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print hbot version",
		Run: func(_ *cobra.Command, _ []string) {
			fmt.Println("hbot " + app.Version)
		},
	}

	root.AddCommand(newServerCmd(&homeDir, &configPath), newOpsCmd(&homeDir, &configPath), newChatCmd(), versionCmd)
	return root
}
