package cli

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// projectAccessCmds adds `projects access`, `projects share` and `projects unshare`.
func projectAccessCmds(cmd *cobra.Command) {
	cmd.AddCommand(&cobra.Command{
		Use: "access <project>", Short: "Show who can use a project and its environments", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Members []struct {
					Username    string   `json:"username"`
					Environment string   `json:"environment"`
					Level       string   `json:"level"`
					Actions     []string `json:"actions"`
				} `json:"members"`
				Roles []struct {
					Name        string   `json:"name"`
					Environment string   `json:"environment"`
					Actions     []string `json:"actions"`
				} `json:"roles"`
			}
			if err := c.Do(cmd.Context(), "GET", "/access/projects/"+url.PathEscape(args[0]), nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if len(res.Members) == 0 && len(res.Roles) == 0 {
					fmt.Printf("Nobody has access to %s through the project yet (the owner and people with cluster-wide permissions always do).\n", args[0])
					fmt.Printf("Share it with: cloudify projects share %s <user> --level developer\n", args[0])
					return
				}
				w := table("USER", "SCOPE", "LEVEL")
				for _, m := range res.Members {
					scope := "whole project"
					if m.Environment != "" {
						scope = m.Environment
					}
					level := m.Level
					if level == "custom" {
						level = "custom: " + strings.Join(m.Actions, ", ")
					}
					fmt.Fprintf(w, "%s\t%s\t%s\n", m.Username, scope, level)
				}
				w.Flush()
				for _, r := range res.Roles {
					scope := "the whole project"
					if r.Environment != "" {
						scope = r.Environment
					}
					fmt.Printf("Role %s grants %s on %s\n", r.Name, strings.Join(r.Actions, ", "), scope)
				}
			})
		},
	})
	var env, level string
	share := &cobra.Command{
		Use: "share <project> <user>", Short: "Give someone access to a project or one environment", Args: cobra.ExactArgs(2),
		Long: `Levels:
  viewer     see pods, logs, endpoints and secret names
  developer  also create, change, start and stop pods, use the terminal and files, set secrets and endpoints
  admin      also delete pods, read secret values and share the project`,
		Example: `  cloudify projects share shop ann --level developer
  cloudify projects share shop bob --env staging --level admin`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return setAccess(cmd, args[0], args[1], env, level)
		},
	}
	share.Flags().StringVar(&env, "env", "", "only this environment (default: the whole project)")
	share.Flags().StringVar(&level, "level", "developer", "viewer | developer | admin")
	cmd.AddCommand(share)
	var uenv string
	unshare := &cobra.Command{
		Use: "unshare <project> <user>", Short: "Take away someone's access to a project or environment", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return setAccess(cmd, args[0], args[1], uenv, "")
		},
	}
	unshare.Flags().StringVar(&uenv, "env", "", "the environment they were given (default: the whole project)")
	cmd.AddCommand(unshare)
}

func setAccess(cmd *cobra.Command, project, user, env, level string) error {
	c, err := client()
	if err != nil {
		return err
	}
	body := map[string]string{"username": user, "environment": env, "level": level}
	var res map[string]any
	if err := c.Do(cmd.Context(), "PUT", "/access/projects/"+url.PathEscape(project), body, &res); err != nil {
		return err
	}
	scope := project
	if env != "" {
		scope = project + "/" + env
	}
	return output(res, func() {
		if level == "" {
			fmt.Printf("%s no longer has access to %s through it.\n", user, scope)
		} else {
			fmt.Printf("%s is now %s on %s.\n", user, level, scope)
		}
	})
}

func auditCmd() *cobra.Command {
	var since, until, actor, action, target, q, format, out string
	var limit int
	cmd := &cobra.Command{
		Use: "audit", Short: "Read or export the audit log (who did what, when)",
		Example: `  cloudify audit --since 24h
  cloudify audit --actor ann --action pod.
  cloudify audit --target project:shop --since 30d --format csv -o shop-audit.csv`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			v := url.Values{}
			for k, val := range map[string]string{"since": since, "until": until, "actor": actor, "action": action, "target": target, "q": q, "format": format} {
				if val != "" {
					v.Set(k, val)
				}
			}
			if limit > 0 {
				v.Set("limit", fmt.Sprint(limit))
			}
			if format != "" {
				resp, err := c.Raw(cmd.Context(), "GET", "/audit?"+v.Encode(), nil)
				if err != nil {
					return err
				}
				defer resp.Body.Close()
				if resp.StatusCode != 200 {
					b, _ := io.ReadAll(resp.Body)
					return fmt.Errorf("export failed: %s", strings.TrimSpace(string(b)))
				}
				var w io.Writer = os.Stdout
				if out != "" && out != "-" {
					f, err := os.Create(out)
					if err != nil {
						return err
					}
					defer f.Close()
					w = f
				}
				n, err := io.Copy(w, resp.Body)
				if err == nil && out != "" && out != "-" {
					fmt.Fprintf(os.Stderr, "Wrote %s (%d bytes)\n", out, n)
				}
				return err
			}
			var res struct {
				Entries []struct {
					Time    time.Time      `json:"time"`
					Actor   string         `json:"actor"`
					Action  string         `json:"action"`
					Target  string         `json:"target"`
					IP      string         `json:"ip"`
					Details map[string]any `json:"details"`
				} `json:"entries"`
			}
			if err := c.Do(cmd.Context(), "GET", "/audit?"+v.Encode(), nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if len(res.Entries) == 0 {
					fmt.Println("No matching entries.")
					return
				}
				w := table("TIME", "WHO", "ACTION", "TARGET", "IP")
				for _, e := range res.Entries {
					who := e.Actor
					if who == "" {
						who = "(system)"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", e.Time.Local().Format("2006-01-02 15:04:05"), who, e.Action, e.Target, e.IP)
				}
				w.Flush()
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&since, "since", "", "from this time: 24h, 7d, 2026-12-01 or RFC 3339")
	f.StringVar(&until, "until", "", "before this time (same forms)")
	f.StringVar(&actor, "actor", "", "only this user name")
	f.StringVar(&action, "action", "", "exact action, or a prefix ending in '.' (pod.)")
	f.StringVar(&target, "target", "", "exact target; project:<name> includes its environments and pods")
	f.StringVar(&q, "search", "", "free text in actions, targets and details")
	f.StringVar(&format, "format", "", "download as csv or ndjson instead of a table")
	f.StringVarP(&out, "output", "o", "", "file to write the download to (default: stdout)")
	f.IntVar(&limit, "limit", 0, "most entries (default 200; 100 000 for downloads)")
	return cmd
}
