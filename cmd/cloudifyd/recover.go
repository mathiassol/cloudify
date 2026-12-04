package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mathiassol/cloudify/internal/backup"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/daemon"
	"github.com/mathiassol/cloudify/internal/fsutil"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/recovery"
)

// recoverCmd rebuilds a lost cluster on this (fresh) server from the daily
// recovery file stored at a backup destination.
func recoverCmd() *cobra.Command {
	var cfgPath, dataDir, listen string
	var noStart bool
	var src backup.Source
	cmd := &cobra.Command{
		Use:   "recover",
		Short: "Rebuild a lost cluster on this fresh server from a backup destination",
		Long: `Rebuild a cluster whose servers are all gone. Cloudify stores a recovery file
(the cluster's keys, users, settings, pods and backup plans) at every backup
destination once a day. Point this command at the destination and give its
recovery key; this server becomes the first server of the rebuilt cluster.
Then restore pod data with: cloudify backups restore <pod>`,
		Example: `  cloudifyd recover --type s3 --endpoint https://s3.eu-central-003.backblazeb2.com \
      --bucket my-backups --access-key KEY --secret-key - --recovery-key -
  cloudifyd recover --type local --path /mnt/backups/cloudify --recovery-key -
  cloudifyd recover --type sftp --host u123.your-storagebox.de --port 23 --user u123 --ssh-key ~/.ssh/id_ed25519 --recovery-key -`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			in := bufio.NewReader(os.Stdin)
			var err error
			if src.SecretKey, err = readSecretFlag(in, src.SecretKey, "Secret key"); err != nil {
				return err
			}
			if src.Password, err = readSecretFlag(in, src.Password, "Recovery key"); err != nil {
				return err
			}
			if src.Name == "" {
				src.Name = "recover"
			}
			fmt.Println("… fetching the newest recovery file")
			data, at, err := backup.FetchClusterState(cmd.Context(), dataDir, src)
			if err != nil {
				return err
			}
			fmt.Printf("✓ recovery file from %s (%s ago)\n", at.Local().Format("2006-01-02 15:04"), time.Since(at).Round(time.Minute))
			b, err := recovery.Open(data, src.Password)
			if err != nil {
				return err
			}
			return restoreCluster(cmd.Context(), cfgPath, dataDir, listen, !noStart, b)
		},
	}
	f := cmd.Flags()
	f.StringVar(&cfgPath, "config", core.DefaultConfigPath, "config file to write")
	f.StringVar(&dataDir, "data", "/var/lib/cloudify", "data directory")
	f.StringVar(&listen, "listen", "", "HTTP listen address (default 127.0.0.1:7080)")
	f.BoolVar(&noStart, "no-start", false, "do not enable/start the systemd service")
	f.StringVar(&src.Type, "type", "", "s3 | sftp | local")
	f.StringVar(&src.Endpoint, "endpoint", "", "S3 endpoint URL")
	f.StringVar(&src.Bucket, "bucket", "", "S3 bucket")
	f.StringVar(&src.Region, "region", "", "S3 region")
	f.StringVar(&src.AccessKey, "access-key", "", "S3 access key id")
	f.StringVar(&src.SecretKey, "secret-key", "", "S3 secret key (- to type it)")
	f.StringVar(&src.Host, "host", "", "SFTP host")
	f.IntVar(&src.Port, "port", 0, "SFTP port")
	f.StringVar(&src.User, "user", "", "SFTP user")
	f.StringVar(&src.SSHKeyFile, "ssh-key", "", "SFTP: private key file the account accepts")
	f.StringVar(&src.Path, "path", "", "folder (S3 prefix, SFTP folder or local folder)")
	f.StringVar(&src.Password, "recovery-key", "", "the destination's recovery key (- to type it)")
	_ = cmd.MarkFlagRequired("type")
	return cmd
}

func readSecretFlag(in *bufio.Reader, v, prompt string) (string, error) {
	if v != "-" {
		return v, nil
	}
	fmt.Fprintf(os.Stderr, "%s: ", prompt)
	if term.IsTerminal(int(os.Stdin.Fd())) {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return strings.TrimSpace(string(b)), err
	}
	s, err := in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

// restoreFromFile is setup --restore.
func restoreFromFile(ctx context.Context, cfgPath, dataDir, listen string, start bool, file, passFile string) error {
	var data []byte
	var err error
	if file == "-" {
		data, err = io.ReadAll(io.LimitReader(os.Stdin, 2<<30))
	} else {
		data, err = os.ReadFile(file)
	}
	if err != nil {
		return err
	}
	var pass string
	switch {
	case passFile != "":
		b, err := os.ReadFile(passFile)
		if err != nil {
			return err
		}
		pass = strings.TrimRight(string(b), "\r\n")
	case term.IsTerminal(int(os.Stdin.Fd())):
		fmt.Fprint(os.Stderr, "Passphrase of the recovery file: ")
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		pass = string(b)
	default:
		return errors.New("give the passphrase with --passphrase-file (stdin is not a terminal)")
	}
	b, err := recovery.Open(data, pass)
	if err != nil {
		return err
	}
	return restoreCluster(ctx, cfgPath, dataDir, listen, start, b)
}

// restoreCluster sets this server up as the first server of the rebuilt cluster.
func restoreCluster(ctx context.Context, cfgPath, dataDir, listen string, start bool, b *recovery.Bundle) error {
	if _, err := os.Stat(cfgPath); err == nil {
		return fmt.Errorf("%s already exists: this server is already set up; restore onto a fresh server", cfgPath)
	}
	if moved := setAsideIncomplete(dataDir); moved != "" {
		fmt.Println("! moved an incomplete earlier setup to " + moved)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	if err := recovery.WriteKeys(b, dataDir); err != nil {
		return err
	}
	fmt.Printf("✓ cluster keys restored (cluster %q, recovery file from %s)\n", b.ClusterName, b.CreatedAt.Local().Format("2006-01-02 15:04"))
	cfg := core.Config{NodeID: ids.New(), DataDir: dataDir, PeerListen: ":7443", Listen: listen}
	cfg.Defaults()
	cfg.UpdateKeys = append(cfg.UpdateKeys, extraKeysFromEnv()...)
	node, err := daemon.Build(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		return err
	}
	if err := node.Core.Init(); err != nil {
		return err
	}
	res, err := recovery.ImportState(node.Core.Store, b)
	if err != nil {
		return err
	}
	node.Core.Store.Close()
	fmt.Printf("✓ restored %d records: %d users, %d pods\n", res.Docs, res.Users, len(res.Pods))
	if err := cfg.Save(cfgPath); err != nil {
		return err
	}
	fmt.Println("✓ configuration saved")
	if start {
		if err := exec.Command("systemctl", "enable", "--now", "cloudifyd").Run(); err != nil {
			return fmt.Errorf("start service: %w", err)
		}
		fsutil.SyncAll()
		fmt.Println("✓ cloudifyd started")
	}
	fmt.Println()
	fmt.Println("Your accounts, passwords, access tokens and settings work as before.")
	if len(b.Servers) > 0 {
		names := make([]string, 0, len(b.Servers))
		for _, s := range b.Servers {
			names = append(names, s.Name)
		}
		sort.Strings(names)
		fmt.Printf("The old servers (%s) are not part of the rebuilt cluster.\n", strings.Join(names, ", "))
	}
	if len(res.Pods) > 0 {
		sort.Strings(res.Pods)
		fmt.Printf("Pods to bring back (%d): %s\n", len(res.Pods), strings.Join(res.Pods, ", "))
		fmt.Println("Restore each from its backup (it lands on this server):")
		fmt.Println("  cloudify backups restore <pod>")
		fmt.Println("Add more servers as usual (cloudify nodes add).")
	}
	return nil
}
