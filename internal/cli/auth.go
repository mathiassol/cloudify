package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func normalizeURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid server URL %q", s)
	}
	return u.Scheme + "://" + u.Host, nil
}

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}

func loginCmd() *cobra.Command {
	var name, token string
	var noBrowser bool
	cmd := &cobra.Command{
		Use:   "login <console-url>",
		Short: "Sign in to a Cloudify cluster (approve in the browser)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			base, err := normalizeURL(args[0])
			if err != nil {
				return err
			}
			if name == "" {
				u, _ := url.Parse(base)
				name = u.Host
			}
			c := newClient(base, "")
			if token == "" {
				host, _ := os.Hostname()
				var start struct {
					DeviceCode      string `json:"deviceCode"`
					UserCode        string `json:"userCode"`
					VerificationURL string `json:"verificationUrl"`
					Interval        int    `json:"interval"`
				}
				if err := c.Do(cmd.Context(), "POST", "/auth/device/start", map[string]string{"clientName": "cloudify CLI on " + host}, &start); err != nil {
					return err
				}
				fmt.Fprintf(os.Stderr, "\n  Approve this sign-in in your browser:\n\n    %s\n\n  Code: %s\n\n", start.VerificationURL, start.UserCode)
				if !noBrowser {
					openBrowser(start.VerificationURL)
				}
				interval := time.Duration(max(start.Interval, 1)) * time.Second
				deadline := time.Now().Add(10 * time.Minute)
				for {
					if time.Now().After(deadline) {
						return errors.New("login timed out")
					}
					select {
					case <-cmd.Context().Done():
						return cmd.Context().Err()
					case <-time.After(interval):
					}
					var res struct {
						Token string `json:"token"`
						User  struct {
							Username string `json:"username"`
						} `json:"user"`
					}
					err := c.Do(cmd.Context(), "POST", "/auth/device/poll", map[string]string{"deviceCode": start.DeviceCode}, &res)
					var ae *APIError
					if errors.As(err, &ae) && ae.Code == "authorization_pending" {
						continue
					}
					if err != nil {
						return err
					}
					if res.Token == "" {
						continue // still pending (servers before v0.1.3 answer 202 without a token)
					}
					token = res.Token
					break
				}
			}
			c.Token = token
			var me struct {
				User struct {
					Username string `json:"username"`
				} `json:"user"`
			}
			if err := c.Do(context.Background(), "GET", "/auth/me", nil, &me); err != nil {
				return fmt.Errorf("token check failed: %w", err)
			}
			cfg, err := LoadConfig()
			if err != nil {
				return err
			}
			cfg.Servers[name] = &Server{URL: base, Token: token, User: me.User.Username}
			cfg.Current = name
			if err := cfg.Save(); err != nil {
				return err
			}
			return outputCustom(map[string]string{"server": name, "url": base, "user": me.User.Username}, func() {
				fmt.Printf("Signed in to %s as %s.\n", base, me.User.Username)
			})
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "name for this server (default: host)")
	cmd.Flags().StringVar(&token, "token", "", "use an existing access token instead of browser approval")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "do not open a browser")
	return cmd
}

func logoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Forget the current server's token",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := LoadConfig()
			if err != nil {
				return err
			}
			name := flagServer
			if name == "" {
				name = cfg.Current
			}
			delete(cfg.Servers, name)
			if cfg.Current == name {
				cfg.Current = ""
			}
			return cfg.Save()
		},
	}
}

func whoamiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "Show the signed-in user and permissions",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var me struct {
				User struct {
					Username string `json:"username"`
					Owner    bool   `json:"owner"`
				} `json:"user"`
				Grants []struct{ Action, Resource string } `json:"grants"`
			}
			if err := c.Do(cmd.Context(), "GET", "/auth/me", nil, &me); err != nil {
				return err
			}
			return output(me, func() {
				role := "member"
				if me.User.Owner {
					role = "owner (all permissions)"
				}
				fmt.Printf("%s @ %s — %s\n", me.User.Username, c.Base, role)
				for _, g := range me.Grants {
					fmt.Printf("  %s on %s\n", g.Action, g.Resource)
				}
			})
		},
	}
}

func contextCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "context", Short: "List or switch saved servers"}
	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List saved servers",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := LoadConfig()
			if err != nil {
				return err
			}
			names := make([]string, 0, len(cfg.Servers))
			for n := range cfg.Servers {
				names = append(names, n)
			}
			sort.Strings(names)
			return output(cfg.Servers, func() {
				w := table("", "NAME", "URL", "USER")
				for _, n := range names {
					cur := ""
					if n == cfg.Current {
						cur = "*"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", cur, n, cfg.Servers[n].URL, cfg.Servers[n].User)
				}
				w.Flush()
			})
		},
	}, &cobra.Command{
		Use: "use <name>", Short: "Switch the current server", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := LoadConfig()
			if err != nil {
				return err
			}
			if _, ok := cfg.Servers[args[0]]; !ok {
				return fmt.Errorf("unknown server %q", args[0])
			}
			cfg.Current = args[0]
			return cfg.Save()
		},
	})
	return cmd
}
