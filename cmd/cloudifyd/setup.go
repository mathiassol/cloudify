package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"charm.land/huh/v2"
	"charm.land/huh/v2/spinner"
	"github.com/spf13/cobra"

	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/cloudflare"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/daemon"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/hardware"
	"github.com/mathiassol/cloudify/internal/ids"
)

const (
	bold  = "\033[1m"
	dim   = "\033[2m"
	acc   = "\033[38;5;105m"
	reset = "\033[0m"
)

func setupCmd() *cobra.Command {
	var cfgPath, dataDir string
	var noStart bool
	var ni nonInteractive
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "First-time setup of this server (interactive unless --owner is given)",
		Example: `  cloudifyd setup                                   # interactive wizard
  cloudifyd setup --owner admin:'long password' --cf-token "$TOKEN" --domain example.dev --subdomain console
  cloudifyd setup --owner admin:'long password' --listen 0.0.0.0:7080   # LAN only, no Cloudflare`,
		RunE: func(cmd *cobra.Command, _ []string) error {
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
	cfg := core.Config{NodeID: ids.New(), DataDir: dataDir, PeerListen: ":7443", Listen: ni.listen}
	cfg.Defaults()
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
		fmt.Println("✓ cloudifyd started")
	}
	return nil
}

func theme() huh.Theme { return huh.ThemeFunc(huh.ThemeCharm) }

func runSetup(ctx context.Context, cfgPath, dataDir string, start bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := os.Stat(cfgPath); err == nil {
		return fmt.Errorf("%s already exists — this server is already set up (delete it to start over)", cfgPath)
	}
	fmt.Printf("\n%s  Cloudify setup%s\n\n", bold, reset)

	// 1. Hardware summary.
	var hw hardware.Info
	_ = spinner.New().Title("Looking at this server…").Action(func() { hw = hardware.Detect(ctx) }).Run()
	fmt.Printf("  %s%s%s · %s · %d cores / %d threads · %.1f GB RAM\n", bold, hw.Hostname, reset, hw.OS, hw.CPU.Cores, hw.CPU.Threads, float64(hw.MemoryMB)/1024)
	fmt.Printf("  %s%s%s\n", dim, hw.CPU.Model, reset)
	fmt.Printf("  Pods: containers %s · sandbox %s · VMs %s\n\n", yes(hw.Runtimes.Container), yes(hw.Runtimes.Sandbox), yes(hw.Runtimes.VM))

	// 2. Cloudflare token.
	fmt.Printf("%sCloudflare%s — Cloudify publishes the console and your apps through your Cloudflare account.\n", bold, reset)
	fmt.Printf("Create an API token at %shttps://dash.cloudflare.com/profile/api-tokens%s → \"Create Custom Token\" with:\n", acc, reset)
	for _, s := range cloudflare.RequiredScopes {
		fmt.Printf("    • %s\n", s)
	}
	fmt.Println()
	var token string
	var cf *cloudflare.Client
	var zones []cloudflare.Zone
	for {
		token = ""
		if err := huh.NewForm(huh.NewGroup(huh.NewInput().Title("Cloudflare API token").EchoMode(huh.EchoModePassword).
			Validate(func(s string) error {
				if len(strings.TrimSpace(s)) < 20 {
					return errors.New("that does not look like an API token")
				}
				return nil
			}).Value(&token))).WithTheme(theme()).Run(); err != nil {
			return err
		}
		cf = cloudflare.New(token)
		var verr error
		_ = spinner.New().Title("Checking the token…").Action(func() {
			if verr = cf.Verify(ctx); verr == nil {
				zones, verr = cf.Zones(ctx)
			}
		}).Run()
		if verr == nil && len(zones) == 0 {
			verr = errors.New("the token works but can't see any zones — check Zone:Read on all zones")
		}
		if verr == nil {
			fmt.Printf("  %s✓%s Token accepted · %d domain(s) available\n\n", acc, reset, len(zones))
			break
		}
		fmt.Printf("  ✗ %v\n\n", verr)
	}

	// 3. Prepare the node while the user watches.
	cfg := core.Config{NodeID: ids.New(), DataDir: dataDir, PeerListen: ":7443"}
	cfg.Defaults()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	var node *daemon.Node
	steps := []struct {
		title string
		fn    func() error
	}{
		{"Creating node identity and cluster keys", func() error {
			var err error
			node, err = daemon.Build(cfg, log)
			if err != nil {
				return err
			}
			return node.Core.Init()
		}},
		{"Checking container runtime", func() error {
			if !hw.Runtimes.Container {
				return errors.New("containerd/runc not found — re-run the installer")
			}
			return exec.Command("systemctl", "is-active", "--quiet", "containerd").Run()
		}},
		{"Storing the Cloudflare token (encrypted)", func() error {
			e := node.Core.Module("edge").(*edge.Module)
			_, err := e.SaveToken(ctx, token)
			return err
		}},
	}
	for _, s := range steps {
		var err error
		_ = spinner.New().Title(s.title + "…").Action(func() { err = s.fn() }).Run()
		if err != nil {
			return fmt.Errorf("%s: %w", s.title, err)
		}
		fmt.Printf("  %s✓%s %s\n", acc, reset, s.title)
	}
	fmt.Println()

	// 4. Management domain + subdomain.
	sort.Slice(zones, func(i, j int) bool { return zones[i].Name < zones[j].Name })
	var zone string
	opts := []huh.Option[string]{}
	for _, z := range zones {
		opts = append(opts, huh.NewOption(z.Name, z.Name))
	}
	sub := "console"
	if err := huh.NewForm(
		huh.NewGroup(huh.NewSelect[string]().Title("Which domain should host the management console?").Options(opts...).Value(&zone)),
		huh.NewGroup(huh.NewInput().Title("Subdomain for the console").DescriptionFunc(func() string {
			return "The console will be at https://" + strings.Trim(sub, ".") + "." + zone
		}, &sub).Validate(func(s string) error {
			s = strings.ToLower(strings.TrimSpace(s))
			if s == "" || strings.ContainsAny(s, " /:_") {
				return errors.New("use letters, digits, dashes and dots")
			}
			return nil
		}).Value(&sub)),
	).WithTheme(theme()).Run(); err != nil {
		return err
	}
	host := strings.ToLower(strings.Trim(strings.TrimSpace(sub), ".")) + "." + zone

	// 5. Owner account.
	var user, pass, pass2 string
	if err := huh.NewForm(huh.NewGroup(
		huh.NewNote().Title("Owner account").Description("You'll sign in with this at https://"+host+" and set up two-factor authentication right after."),
		huh.NewInput().Title("Username").Validate(func(s string) error {
			if !auth.ValidUsername(strings.ToLower(strings.TrimSpace(s))) {
				return errors.New("2-32 chars: lowercase letters, digits, . _ -")
			}
			return nil
		}).Value(&user),
		huh.NewInput().Title("Password").EchoMode(huh.EchoModePassword).Validate(func(s string) error { return auth.ValidatePassword(s) }).Value(&pass),
		huh.NewInput().Title("Repeat password").EchoMode(huh.EchoModePassword).Validate(func(s string) error {
			if s != pass {
				return errors.New("passwords do not match")
			}
			return nil
		}).Value(&pass2),
	)).WithTheme(theme()).Run(); err != nil {
		return err
	}

	// 6. Configure everything.
	e := node.Core.Module("edge").(*edge.Module)
	e.NoTunnel = true // the service starts cloudflared
	final := []struct {
		title string
		fn    func() error
	}{
		{"Creating your owner account", func() error {
			_, err := node.Auth.CreateUser(auth.CreateUserInput{Username: user, Password: pass, Owner: true})
			return err
		}},
		{"Creating the Cloudflare tunnel and DNS for " + host, func() error { return e.Configure(ctx, host) }},
		{"Saving configuration", func() error {
			_ = node.Core.Store.Put("settings", "cluster", map[string]any{"name": hw.Hostname})
			node.Core.Store.Close()
			return cfg.Save(cfgPath)
		}},
	}
	if start {
		final = append(final, struct {
			title string
			fn    func() error
		}{"Starting Cloudify", func() error {
			return exec.Command("systemctl", "enable", "--now", "cloudifyd").Run()
		}})
	}
	for _, s := range final {
		var err error
		_ = spinner.New().Title(s.title + "…").Action(func() { err = s.fn() }).Run()
		if err != nil {
			return fmt.Errorf("%s: %w", s.title, err)
		}
		fmt.Printf("  %s✓%s %s\n", acc, reset, s.title)
	}
	if start {
		var up bool
		_ = spinner.New().Title("Waiting for https://" + host + " to come online…").Action(func() { up = waitOnline(host, 3*time.Minute) }).Run()
		if !up {
			fmt.Printf("\n  The console is still propagating; it should be reachable within a few minutes.\n")
		}
	}
	fmt.Printf("\n%s  Cloudify is ready.%s\n\n  Open %shttps://%s%s and sign in as %s%s%s.\n", bold, reset, acc, host, reset, bold, user, reset)
	fmt.Printf("  %sAdd more servers from the console (Nodes → Add server).%s\n\n", dim, reset)
	return nil
}

func yes(b bool) string {
	if b {
		return acc + "✓" + reset
	}
	return dim + "—" + reset
}

func waitOnline(host string, timeout time.Duration) bool {
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{}}}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := c.Get("https://" + host + "/api/v1/cluster")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 401 || resp.StatusCode == 200 {
				return true
			}
		}
		time.Sleep(3 * time.Second)
	}
	return false
}
