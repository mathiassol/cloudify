package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/daemon"
	"github.com/mathiassol/cloudify/internal/updater"
	"github.com/mathiassol/cloudify/internal/version"
)

// selftestCmd is run by the updater against a copy of the state database
// before switching to this binary.
func selftestCmd() *cobra.Command {
	var db, node string
	cmd := &cobra.Command{
		Use:    "selftest",
		Short:  "Verify this binary can open and initialise a copy of the node state",
		Hidden: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			tmp, err := os.MkdirTemp("", "cloudify-selftest-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(tmp)
			if db != "" {
				b, err := os.ReadFile(db)
				if err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(tmp, "state.db"), b, 0o600); err != nil {
					return err
				}
			}
			if node == "" {
				node = "selftest"
			}
			cfg := core.Config{NodeID: node, DataDir: tmp, Listen: "", PeerListen: ""}
			n, err := daemon.Build(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				return fmt.Errorf("build: %w", err)
			}
			if err := n.Core.Init(); err != nil {
				return fmt.Errorf("init: %w", err)
			}
			if _, err := n.Core.Store.ListRaw("nodes"); err != nil {
				return fmt.Errorf("read state: %w", err)
			}
			n.Core.Store.Close()
			b, _ := json.Marshal(map[string]any{"version": version.Version, "ok": true})
			fmt.Println(string(b))
			return nil
		},
	}
	cmd.Flags().StringVar(&db, "db", "", "state database copy")
	cmd.Flags().StringVar(&node, "node", "", "node id")
	return cmd
}

func updateCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "update", Short: "Low-level update helpers (use the console or 'cloudify system update')", Hidden: true}
	var cfgPath string
	guard := &cobra.Command{
		Use:   "guard",
		Short: "Roll back if the new version never became healthy (run by systemd timer)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := core.LoadConfig(cfgPath)
			if err != nil {
				return err
			}
			return updater.RunGuard(cfg.DataDir)
		},
	}
	guard.Flags().StringVar(&cfgPath, "config", core.DefaultConfigPath, "config file")
	cmd.AddCommand(guard)
	return cmd
}
