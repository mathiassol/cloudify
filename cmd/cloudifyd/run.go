package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/daemon"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/updater"
	"github.com/mathiassol/cloudify/internal/version"
)

func runCmd() *cobra.Command {
	var cfgPath, dataDir, listen, seedOwner, tokenFile string
	var dev bool
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the node daemon",
		RunE: func(cmd *cobra.Command, _ []string) error {
			log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
			var cfg core.Config
			if dev {
				var err error
				cfg, err = devConfig(dataDir, listen)
				if err != nil {
					return err
				}
			} else {
				var err error
				cfg, err = core.LoadConfig(cfgPath)
				if err != nil {
					return fmt.Errorf("load config %s: %w (run 'cloudifyd setup' first)", cfgPath, err)
				}
			}
			if version.TestFault == "crash" {
				return errors.New("test fault: crash on start")
			}
			if err := updater.PrepareStart(cfg.DataDir, version.Version); err != nil {
				log.Error("restoring pre-update state failed", "err", err)
			}
			n, err := daemon.Build(cfg, log)
			if err != nil {
				return err
			}
			if err := n.Core.Init(); err != nil {
				return err
			}
			if seedOwner != "" && !n.Auth.HasUsers() {
				user, pass, ok := strings.Cut(seedOwner, ":")
				if !ok {
					return errors.New("--seed-owner must be user:password")
				}
				if _, err := n.Auth.CreateUser(auth.CreateUserInput{Username: user, Password: pass, Owner: true}); err != nil {
					return fmt.Errorf("seed owner: %w", err)
				}
				log.Info("seeded owner account", "username", user)
			}
			if tokenFile != "" && dev {
				if err := writeDevToken(n, tokenFile); err != nil {
					return err
				}
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := n.Core.Start(ctx); err != nil {
				return err
			}
			log.Info("cloudifyd running", "node", cfg.NodeName, "id", cfg.NodeID, "dev", cfg.Dev)
			<-ctx.Done()
			shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			n.Core.Stop(shutdown)
			return n.Core.Store.Close()
		},
	}
	cmd.Flags().StringVar(&cfgPath, "config", core.DefaultConfigPath, "config file")
	cmd.Flags().BoolVar(&dev, "dev", false, "development mode: no Cloudflare, plain HTTP")
	cmd.Flags().StringVar(&dataDir, "data", "./devdata", "data dir (dev mode)")
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:7080", "listen address (dev mode)")
	cmd.Flags().StringVar(&seedOwner, "seed-owner", "", "create owner user:password if no users exist")
	cmd.Flags().StringVar(&tokenFile, "dev-token-file", "", "dev mode: write an owner access token to this file")
	return cmd
}

// writeDevToken mints an owner PAT for local testing.
func writeDevToken(n *daemon.Node, path string) error {
	owner, err := n.Auth.Owner()
	if err != nil {
		return err
	}
	_, tok, err := n.Auth.CreatePAT(owner.ID, "dev token", 24*time.Hour, nil)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(tok), 0o600)
}

// devConfig loads or creates a config inside the dev data dir.
func devConfig(dataDir, listen string) (core.Config, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return core.Config{}, err
	}
	path := filepath.Join(abs, "cloudifyd.json")
	cfg, err := core.LoadConfig(path)
	if err != nil {
		cfg = core.Config{NodeID: ids.New(), DataDir: abs}
		cfg.Defaults()
		if err := cfg.Save(path); err != nil {
			return cfg, err
		}
	}
	cfg.Dev, cfg.Listen, cfg.DataDir, cfg.PeerListen = true, listen, abs, ""
	return cfg, nil
}
