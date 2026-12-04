package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/daemon"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/fsutil"
	"github.com/mathiassol/cloudify/internal/ids"
)

func setupCmd() *cobra.Command {
	var cfgPath, dataDir string
	var noStart bool
	var ni nonInteractive
	var restoreFile, passFile string
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "First-time setup of this server (interactive unless --owner is given)",
		Example: `  cloudifyd setup                                   # interactive wizard
  cloudifyd setup --owner admin:'long password' --cf-token "$TOKEN" --domain example.dev --subdomain console
  cloudifyd setup --owner admin:'long password' --listen 0.0.0.0:7080   # LAN only, no Cloudflare
  cloudifyd setup --restore cloudify-recovery.cfy                       # rebuild a lost cluster`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if restoreFile != "" {
				return restoreFromFile(cmd.Context(), cfgPath, dataDir, ni.listen, !noStart, restoreFile, passFile)
			}
			if ni.owner != "" {
				return runSetupNonInteractive(cmd.Context(), cfgPath, dataDir, !noStart, ni)
			}
			return runSetup(cmd.Context(), cfgPath, dataDir, !noStart)
		},
	}
	cmd.Flags().StringVar(&cfgPath, "config", core.DefaultConfigPath, "config file to write")
	cmd.Flags().StringVar(&dataDir, "data", "/var/lib/cloudify", "data directory")
	cmd.Flags().BoolVar(&noStart, "no-start", false, "do not enable/start the systemd service")
	cmd.Flags().StringVar(&ni.owner, "owner", "", "non-interactive: owner username:password")
	cmd.Flags().StringVar(&ni.cfToken, "cf-token", "", "non-interactive: Cloudflare API token")
	cmd.Flags().StringVar(&ni.domain, "domain", "", "non-interactive: management zone, e.g. example.dev")
	cmd.Flags().StringVar(&ni.sub, "subdomain", "console", "non-interactive: console subdomain")
	cmd.Flags().StringVar(&ni.listen, "listen", "", "HTTP listen address (default 127.0.0.1:7080; use 0.0.0.0:7080 for LAN access without Cloudflare)")
	cmd.Flags().StringVar(&ni.tokenFile, "token-file", "", "write an owner access token (24h) to this file, for automation")
	cmd.Flags().StringVar(&restoreFile, "restore", "", "rebuild a lost cluster from a recovery file (cloudify system recovery-file)")
	cmd.Flags().StringVar(&passFile, "passphrase-file", "", "with --restore: file holding the recovery file's passphrase")
	return cmd
}

type nonInteractive struct{ owner, cfToken, domain, sub, listen, tokenFile string }

func runSetupNonInteractive(ctx context.Context, cfgPath, dataDir string, start bool, ni nonInteractive) error {
	if _, err := os.Stat(cfgPath); err == nil {
		return fmt.Errorf("%s already exists — this server is already set up", cfgPath)
	}
	user, pass, ok := strings.Cut(ni.owner, ":")
	if !ok {
		return errors.New("--owner must be username:password")
	}
	if moved := setAsideIncomplete(dataDir); moved != "" {
		fmt.Println("! moved an incomplete earlier setup to " + moved)
	}
	cfg := core.Config{NodeID: ids.New(), DataDir: dataDir, PeerListen: ":7443", Listen: ni.listen}
	cfg.Defaults()
	cfg.UpdateKeys = append(cfg.UpdateKeys, extraKeysFromEnv()...)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	node, err := daemon.Build(cfg, log)
	if err != nil {
		return err
	}
	if err := node.Core.Init(); err != nil {
		return err
	}
	owner, err := node.Auth.CreateUser(auth.CreateUserInput{Username: user, Password: pass, Owner: true})
	if err != nil {
		return err
	}
	fmt.Println("✓ owner account created")
	host, _ := os.Hostname()
	_ = node.Core.Store.Put("settings", "cluster", map[string]any{"name": host})
	if ni.cfToken != "" {
		e := node.Core.Module("edge").(*edge.Module)
		e.NoTunnel = true
		if _, err := e.SaveToken(ctx, ni.cfToken); err != nil {
			return err
		}
		if ni.domain == "" {
			return errors.New("--domain is required with --cf-token")
		}
		consoleHost := strings.Trim(ni.sub, ".") + "." + ni.domain
		if err := e.Configure(ctx, consoleHost); err != nil {
			return err
		}
		fmt.Println("✓ Cloudflare tunnel and DNS configured for https://" + consoleHost)
	}
	if ni.tokenFile != "" {
		_, tok, err := node.Auth.CreatePAT(owner.ID, "setup token", 24*time.Hour, nil)
		if err != nil {
			return err
		}
		if err := os.WriteFile(ni.tokenFile, []byte(tok), 0o600); err != nil {
			return err
		}
	}
	node.Core.Store.Close()
	if err := cfg.Save(cfgPath); err != nil {
		return err
	}
	fmt.Println("✓ configuration saved")
	if start {
		if err := exec.Command("systemctl", "enable", "--now", "cloudifyd").Run(); err != nil {
			return fmt.Errorf("start service: %w", err)
		}
		fsutil.SyncAll() // the enable symlink must survive a crash right after setup
		fmt.Println("✓ cloudifyd started")
	}
	return nil
}

// setAsideIncomplete moves state left by an interrupted setup out of the way
// (no config was written, so nothing uses it) and returns where it went.
func setAsideIncomplete(dataDir string) string {
	if _, err := os.Stat(filepath.Join(dataDir, "state.db")); err != nil {
		return ""
	}
	dst := dataDir + ".incomplete-" + time.Now().Format("20060102-150405")
	if err := os.Rename(dataDir, dst); err != nil {
		return ""
	}
	_ = os.MkdirAll(dataDir, 0o700)
	// Keep installed versions: they belong to the installer, not the setup.
	if _, err := os.Stat(filepath.Join(dst, "versions")); err == nil {
		_ = os.Rename(filepath.Join(dst, "versions"), filepath.Join(dataDir, "versions"))
	}
	return dst
}
