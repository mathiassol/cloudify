package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mathiassol/cloudify/internal/update"
	"github.com/mathiassol/cloudify/internal/version"
)

type downtime struct {
	Rolling        bool   `json:"rolling"`
	ConsoleSeconds int    `json:"consoleSeconds"`
	Console        string `json:"console"`
	Pods           string `json:"pods"`
	Connections    string `json:"connections"`
	Summary        string `json:"summary"`
}

type releaseView struct {
	Version     string    `json:"version"`
	PublishedAt time.Time `json:"publishedAt"`
	Priority    string    `json:"priority"`
	Security    bool      `json:"security"`
	Summary     string    `json:"summary"`
	Notes       string    `json:"notes"`
	Impact      struct {
		Pods           string `json:"pods"`
		StateMigration bool   `json:"stateMigration"`
		Notes          string `json:"notes"`
	} `json:"impact"`
	Downtime downtime `json:"downtime"`
}

type overview struct {
	Current         string        `json:"current"`
	CheckedAt       time.Time     `json:"checkedAt"`
	CheckError      string        `json:"checkError"`
	Latest          *releaseView  `json:"latest"`
	Available       []releaseView `json:"available"`
	UpdateAvailable bool          `json:"updateAvailable"`
	Urgency         string        `json:"urgency"`
	Security        bool          `json:"security"`
	Nodes           []struct {
		ID, Name, Version, Previous, Phase string
		Online, Managed                    bool
		Installed                          []string
	} `json:"nodes"`
	Plan     *planView `json:"plan"`
	LastPlan *planView `json:"lastPlan"`
	History  []struct {
		NodeName, From, To, Result, Reason string
		Finished                           time.Time
	} `json:"history"`
	RollbackEstimate downtime `json:"rollbackEstimate"`
}

type planView struct {
	ID       string   `json:"id"`
	Target   string   `json:"target"`
	Rollback bool     `json:"rollback"`
	Status   string   `json:"status"`
	Message  string   `json:"message"`
	Downtime downtime `json:"downtime"`
	Progress []struct {
		Node, State, From, To, Message string
	} `json:"progress"`
}

func systemCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "system", Aliases: []string{"sys"}, Short: "Cloudify version, updates and rollbacks"}
	cmd.AddCommand(sysStatus(), sysCheck(), sysReleases(), sysUpdate(), sysRollback(), sysCancel(), sysRecoveryFile(), sysRotateKeys())
	return cmd
}

func fetchOverview(cmd *cobra.Command, c *Client, path, method string) (*overview, error) {
	var o overview
	if err := c.Do(cmd.Context(), method, path, nil, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

func printOverview(o *overview) {
	fmt.Printf("Cloudify %s\n\n", o.Current)
	w := table("SERVER", "VERSION", "PREVIOUS", "STATE")
	for _, n := range o.Nodes {
		st := "online"
		if !n.Online {
			st = "offline"
		}
		if n.Phase == "probation" {
			st += ", health-checking update"
		}
		if !n.Managed {
			st += ", manual install"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", n.Name, n.Version, dash(n.Previous), st)
	}
	w.Flush()
	if o.Plan != nil {
		printPlan(o.Plan)
	}
	fmt.Println()
	if !o.UpdateAvailable {
		fmt.Println("Up to date.")
		if o.CheckError != "" {
			fmt.Printf("(last check failed: %s)\n", o.CheckError)
		}
		return
	}
	l := o.Available[0]
	tag := strings.ToUpper(l.Priority)
	if l.Security {
		tag = "SECURITY " + tag
	}
	fmt.Printf("Update available: %s  [%s]\n  %s\n\n", l.Version, tag, l.Summary)
	fmt.Printf("  Downtime: %s\n  Console: %s\n  Pods:    %s\n", l.Downtime.Summary, l.Downtime.Console, l.Downtime.Pods)
	if l.Downtime.Connections != "" {
		fmt.Printf("  Network: %s\n", l.Downtime.Connections)
	}
	if l.Impact.StateMigration {
		fmt.Println("  Data:    migrates stored data (backed up first; restored automatically on rollback)")
	}
	fmt.Printf("\nInstall with: cloudify system update %s\n", l.Version)
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func printPlan(p *planView) {
	what := "Updating to " + p.Target
	if p.Rollback {
		what = "Rolling back to previous versions"
	}
	fmt.Printf("\n%s — %s %s\n", what, p.Status, p.Message)
	for _, pr := range p.Progress {
		fmt.Printf("  %-14s %-12s %s\n", pr.Node, pr.State, pr.Message)
	}
}

func sysStatus() *cobra.Command {
	return &cobra.Command{
		Use: "status", Short: "Show versions, available updates and running updates",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			o, err := fetchOverview(cmd, c, "/system/update", "GET")
			if err != nil {
				return err
			}
			return output(o, func() { printOverview(o) })
		},
	}
}

func sysCheck() *cobra.Command {
	return &cobra.Command{
		Use: "check", Short: "Check for new releases now",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			o, err := fetchOverview(cmd, c, "/system/check", "POST")
			if err != nil {
				return err
			}
			return output(o, func() { printOverview(o) })
		},
	}
}

func sysReleases() *cobra.Command {
	return &cobra.Command{
		Use: "releases", Short: "List every available version (for upgrades and downgrades)",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Releases []releaseView `json:"releases"`
			}
			if err := c.Do(cmd.Context(), "GET", "/system/releases", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("VERSION", "PUBLISHED", "PRIORITY", "PODS", "SUMMARY")
				for _, r := range res.Releases {
					pr := r.Priority
					if r.Security {
						pr += " (security)"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Version, r.PublishedAt.Local().Format("2006-01-02"), pr, r.Impact.Pods, truncate(r.Summary, 60))
				}
				w.Flush()
			})
		},
	}
}

func watchPlan(cmd *cobra.Command, c *Client) error {
	last := ""
	for {
		o, err := fetchOverview(cmd, c, "/system/update", "GET")
		if err != nil {
			// The server we talk to may be restarting into the new version.
			fmt.Fprintln(os.Stderr, "  (waiting for the server to come back…)")
			time.Sleep(3 * time.Second)
			continue
		}
		p := o.Plan
		if p == nil {
			p = o.LastPlan
		}
		if p == nil {
			return nil
		}
		b, _ := json.Marshal(p.Progress)
		if s := p.Status + string(b); s != last {
			last = s
			for _, pr := range p.Progress {
				fmt.Printf("%s  %-14s %-12s %s\n", time.Now().Format("15:04:05"), pr.Node, pr.State, pr.Message)
			}
		}
		switch p.Status {
		case "done":
			fmt.Println("Update finished: every server passed its health checks.")
			return nil
		case "failed", "cancelled":
			return fmt.Errorf("update %s: %s", p.Status, p.Message)
		}
		select {
		case <-cmd.Context().Done():
			fmt.Println("Stopped watching; the update continues on the servers.")
			return nil
		case <-time.After(3 * time.Second):
		}
	}
}

func sysUpdate() *cobra.Command {
	var nodes []string
	var noWait bool
	cmd := &cobra.Command{
		Use:   "update [version]",
		Short: "Update the cluster (latest by default, or any version to downgrade)",
		Example: `  cloudify system update            # latest release, all servers, one at a time
  cloudify system update 0.3.1      # a specific version (also older ones)
  cloudify system update --node server2`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			target := ""
			if len(args) == 1 {
				target = update.Normalize(args[0])
			}
			o, err := fetchOverview(cmd, c, "/system/update", "GET")
			if err != nil {
				return err
			}
			if !flagJSON {
				var rel *releaseView
				for i := range o.Available {
					if target == "" || o.Available[i].Version == target {
						rel = &o.Available[i]
						break
					}
				}
				if rel != nil {
					fmt.Printf("Cloudify %s → %s\n  %s\n  Console: %s\n  Pods:    %s\n", o.Current, rel.Version, rel.Downtime.Summary, rel.Downtime.Console, rel.Downtime.Pods)
					if rel.Downtime.Connections != "" {
						fmt.Printf("  Network: %s\n", rel.Downtime.Connections)
					}
				} else if target != "" {
					fmt.Printf("Cloudify %s → %s (switching versions; health-checked with automatic rollback)\n", o.Current, target)
				}
				if !confirm("Proceed?") {
					return fmt.Errorf("aborted (use --yes)")
				}
			}
			var res struct {
				Plan planView `json:"plan"`
			}
			if err := c.Do(cmd.Context(), "POST", "/system/update", map[string]any{"version": target, "nodes": nodes}, &res); err != nil {
				return err
			}
			if noWait || flagJSON {
				return output(res, func() { fmt.Printf("Update to %s started (plan %s).\n", res.Plan.Target, res.Plan.ID) })
			}
			return watchPlan(cmd, c)
		},
	}
	cmd.Flags().StringArrayVar(&nodes, "node", nil, "only these servers (name or id; repeatable)")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "start and return immediately")
	return cmd
}

func sysRollback() *cobra.Command {
	var nodes []string
	var noWait bool
	cmd := &cobra.Command{
		Use:   "rollback",
		Short: "Switch servers back to their previous version (kept on standby, no download)",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			if !confirm("Roll every selected server back to its previous Cloudify version?") {
				return fmt.Errorf("aborted (use --yes)")
			}
			var res struct {
				Plan planView `json:"plan"`
			}
			if err := c.Do(cmd.Context(), "POST", "/system/rollback", map[string]any{"nodes": nodes}, &res); err != nil {
				return err
			}
			if noWait || flagJSON {
				return output(res, func() { fmt.Println("Rollback started.") })
			}
			return watchPlan(cmd, c)
		},
	}
	cmd.Flags().StringArrayVar(&nodes, "node", nil, "only these servers")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "start and return immediately")
	return cmd
}

func sysCancel() *cobra.Command {
	return &cobra.Command{
		Use: "cancel", Short: "Stop a running update before more servers switch",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "POST", "/system/update/cancel", nil, nil)
		},
	}
}

// selfUpdateCmd replaces this CLI binary with the signed release matching the
// cluster (or the latest release).
func selfUpdateCmd() *cobra.Command {
	var latest bool
	var to string
	cmd := &cobra.Command{
		Use:   "self-update",
		Short: "Update this CLI (to your cluster's version by default)",
		RunE: func(cmd *cobra.Command, args []string) error {
			target := update.Normalize(to)
			if target == "" && !latest {
				if c, err := client(); err == nil {
					var v struct {
						Version string `json:"version"`
					}
					if err := c.Do(cmd.Context(), "GET", "/system/version", nil, &v); err == nil {
						target = update.Normalize(v.Version)
					}
				}
			}
			src := &update.GitHubSource{Repo: update.DefaultRepo}
			rels, err := src.Releases(cmd.Context())
			if err != nil {
				return err
			}
			var rel *update.Release
			for i := range rels {
				if (target == "" && !rels[i].Prerelease) || rels[i].Manifest.Version == target {
					rel = &rels[i]
					break
				}
			}
			if rel == nil {
				return fmt.Errorf("no signed release %q found", target)
			}
			if update.Normalize(version.Version) == rel.Manifest.Version {
				fmt.Printf("cloudify %s is already current.\n", rel.Manifest.Version)
				return nil
			}
			asset := "cloudify-" + runtime.GOOS + "-" + runtime.GOARCH
			if runtime.GOOS == "windows" {
				asset += ".exe"
			}
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			exe, _ = filepath.EvalSymlinks(exe)
			tmp := exe + ".new"
			if err := update.Download(cmd.Context(), *rel, asset, tmp); err != nil {
				return err
			}
			old := exe + ".old"
			if err := os.Remove(old); err != nil && !os.IsNotExist(err) {
				// On Windows a cloudify still running from the previous update (a long
				// `cloudify forward`, say) locks its .old file: step aside to a fresh name.
				old = fmt.Sprintf("%s.old-%d", exe, time.Now().Unix())
			}
			removeStaleOld(exe)
			if err := os.Rename(exe, old); err != nil { // Windows allows renaming a running exe
				os.Remove(tmp)
				return err
			}
			if err := os.Rename(tmp, exe); err != nil {
				_ = os.Rename(old, exe)
				return err
			}
			if runtime.GOOS != "windows" {
				_ = os.Remove(old)
			}
			fmt.Printf("cloudify updated %s → %s (signature and checksum verified).\n", version.Version, rel.Manifest.Version)
			return nil
		},
	}
	cmd.Flags().BoolVar(&latest, "latest", false, "latest release instead of the cluster's version")
	cmd.Flags().StringVar(&to, "version", "", "a specific version")
	return cmd
}

// removeStaleOld deletes binaries left behind by earlier self-updates whose
// process has since exited; ones still locked stay until the next update.
func removeStaleOld(exe string) {
	olds, _ := filepath.Glob(exe + ".old-*")
	for _, f := range olds {
		_ = os.Remove(f)
	}
}
