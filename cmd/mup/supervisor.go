package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/zph/mup/pkg/supervisor"
)

// supervisorCmd hosts the embedded process supervisor daemon and control CLI.
// LOCAL-056
var supervisorCmd = &cobra.Command{
	Use:    "_supervisor",
	Short:  "Internal embedded process supervisor",
	Hidden: true,
}

var (
	supervisorServeConfig string
	supervisorCtlConfig   string
	supervisorCtlSocket   string
	supervisorCtlServer   string
)

var supervisorServeCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the embedded supervisor daemon for a cluster",
	RunE: func(cmd *cobra.Command, args []string) error {
		if supervisorServeConfig == "" {
			return fmt.Errorf("--config is required")
		}
		return supervisor.Serve(supervisorServeConfig)
	},
}

var supervisorCtlCmd = &cobra.Command{
	Use:   "ctl <command> [targets...]",
	Short: "Control a running embedded supervisor daemon",
	Args:  cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var client *supervisor.ControlClient
		switch {
		case supervisorCtlSocket != "":
			client = supervisor.NewUnixControlClient(supervisorCtlSocket)
		case supervisorCtlConfig != "":
			sockPath := supervisor.SocketPath(filepath.Dir(supervisorCtlConfig))
			if _, err := os.Stat(sockPath); err == nil {
				client = supervisor.NewUnixControlClient(sockPath)
			} else if supervisorCtlServer != "" {
				client = supervisor.NewHTTPControlClient(supervisorCtlServer)
			} else {
				client = supervisor.NewUnixControlClient(sockPath)
			}
		case supervisorCtlServer != "":
			client = supervisor.NewHTTPControlClient(supervisorCtlServer)
		default:
			return fmt.Errorf("one of --socket, --config, or --server is required")
		}
		return supervisor.RunControlCommand(context.Background(), client, args, os.Stdout)
	},
}

func init() {
	supervisorServeCmd.Flags().StringVarP(&supervisorServeConfig, "config", "c", "", "Path to supervisor.ini")
	supervisorCtlCmd.Flags().StringVarP(&supervisorCtlConfig, "config", "c", "", "Path to supervisor.ini")
	supervisorCtlCmd.Flags().StringVar(&supervisorCtlSocket, "socket", "", "Path to supervisor.sock")
	supervisorCtlCmd.Flags().StringVarP(&supervisorCtlServer, "server", "s", "", "HTTP server URL (fallback)")
	supervisorCmd.AddCommand(supervisorServeCmd)
	supervisorCmd.AddCommand(supervisorCtlCmd)
	rootCmd.AddCommand(supervisorCmd)
}
