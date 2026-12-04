package cli

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// nodesAddCmd prints a one-time join command or a provider setup script.
func nodesAddCmd() *cobra.Command {
	var script, approve bool
	var name string
	var days, servers int
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Print a command (or a provider setup script) that adds a new server",
		Example: `  cloudify nodes add                                  # one-time command, valid 1 hour
  cloudify nodes add --script --name hetzner --servers 5 --days 30 > setup.sh
  cloudify nodes add --script --approve               # each server waits for approval`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Command   string    `json:"command"`
				Script    string    `json:"script"`
				ExpiresAt time.Time `json:"expiresAt"`
			}
			body := map[string]any{"expiresInMinutes": 60}
			if script {
				body = map[string]any{"script": true, "name": name, "expiresInMinutes": days * 24 * 60, "maxUses": servers, "requireApproval": approve}
			}
			if err := c.Do(cmd.Context(), "POST", "/cluster/join-tokens", body, &res); err != nil {
				return err
			}
			return output(res, func() {
				if script {
					fmt.Print(res.Script)
					fmt.Fprintf(os.Stderr, "\nPaste the script above into your provider's custom script / cloud-init field (valid until %s).\n",
						res.ExpiresAt.Local().Format("2006-01-02"))
					return
				}
				fmt.Printf("Run this on the new server (valid until %s, single use):\n\n  %s\n\n", res.ExpiresAt.Local().Format("15:04"), res.Command)
			})
		},
	}
	cmd.Flags().BoolVar(&script, "script", false, "print a setup script for a hosting provider's custom script / cloud-init field")
	cmd.Flags().StringVar(&name, "name", "", "name for the setup script")
	cmd.Flags().IntVar(&days, "days", 7, "days the setup script stays valid (max 90)")
	cmd.Flags().IntVar(&servers, "servers", 5, "how many servers may use it (-1 = no limit)")
	cmd.Flags().BoolVar(&approve, "approve", false, "each server waits for approval (cloudify nodes approve <id>)")
	return cmd
}

func nodesPendingCmd() *cobra.Command {
	return &cobra.Command{
		Use: "pending", Short: "Servers waiting for approval to join",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Requests []struct {
					ID        string    `json:"id"`
					Name      string    `json:"name"`
					IP        string    `json:"ip"`
					OS        string    `json:"os"`
					TokenName string    `json:"tokenName"`
					CreatedAt time.Time `json:"createdAt"`
				} `json:"requests"`
			}
			if err := c.Do(cmd.Context(), "GET", "/cluster/join-requests", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if len(res.Requests) == 0 {
					fmt.Println("No servers are waiting.")
					return
				}
				w := table("ID", "NAME", "IP", "OS", "SCRIPT", "SINCE")
				for _, r := range res.Requests {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Name, r.IP, r.OS, r.TokenName, r.CreatedAt.Local().Format("01-02 15:04"))
				}
				w.Flush()
				fmt.Println("\nApprove with: cloudify nodes approve <id>")
			})
		},
	}
}

func nodesDecideCmd(verb string) *cobra.Command {
	return &cobra.Command{
		Use: verb + " <id>", Short: strings.ToUpper(verb[:1]) + verb[1:] + " a server waiting to join", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "POST", "/cluster/join-requests/"+args[0]+"/"+verb, nil, nil)
		},
	}
}

type setupTokenView struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Script          bool      `json:"script"`
	Active          bool      `json:"active"`
	Revoked         bool      `json:"revoked"`
	Uses            int       `json:"uses"`
	MaxUses         int       `json:"maxUses"`
	Nodes           []string  `json:"nodes"`
	ExpiresAt       time.Time `json:"expiresAt"`
	RequireApproval bool      `json:"requireApproval"`
}

func nodesScriptsCmd() *cobra.Command {
	list := func(cmd *cobra.Command) ([]setupTokenView, error) {
		c, err := client()
		if err != nil {
			return nil, err
		}
		var res struct {
			Tokens []setupTokenView `json:"tokens"`
		}
		err = c.Do(cmd.Context(), "GET", "/cluster/join-tokens", nil, &res)
		return res.Tokens, err
	}
	cmd := &cobra.Command{
		Use: "scripts", Short: "List provider setup scripts",
		RunE: func(cmd *cobra.Command, args []string) error {
			toks, err := list(cmd)
			if err != nil {
				return err
			}
			return output(toks, func() {
				w := table("ID", "NAME", "USED", "STATUS", "SERVERS")
				for _, t := range toks {
					if !t.Script {
						continue
					}
					limit := "no limit"
					if t.MaxUses > 0 {
						limit = fmt.Sprint(t.MaxUses)
					}
					status := "valid until " + t.ExpiresAt.Local().Format("2006-01-02")
					switch {
					case t.Revoked:
						status = "revoked"
					case !t.Active:
						status = "expired or used up"
					}
					if t.RequireApproval {
						status += ", approval"
					}
					fmt.Fprintf(w, "%s\t%s\t%d of %s\t%s\t%s\n", t.ID[:12], t.Name, t.Uses, limit, status, strings.Join(t.Nodes, ","))
				}
				w.Flush()
			})
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use: "revoke <id>", Short: "Revoke a setup script (servers that already joined stay)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			toks, err := list(cmd)
			if err != nil {
				return err
			}
			c, _ := client()
			for _, t := range toks {
				if t.Script && strings.HasPrefix(t.ID, args[0]) {
					return c.Do(cmd.Context(), "DELETE", "/cluster/join-tokens/"+t.ID, nil, nil)
				}
			}
			return fmt.Errorf("no setup script %s (see: cloudify nodes scripts)", args[0])
		},
	})
	return cmd
}

func nodesRmCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use: "rm <server>", Short: "Remove a server from the cluster (e.g. one that is gone for good)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Nodes []struct {
					ID     string `json:"id"`
					Name   string `json:"name"`
					Online bool   `json:"online"`
					Self   bool   `json:"self"`
				} `json:"nodes"`
			}
			if err := c.Do(cmd.Context(), "GET", "/nodes", nil, &res); err != nil {
				return err
			}
			for _, n := range res.Nodes {
				if n.ID != args[0] && !strings.EqualFold(n.Name, args[0]) {
					continue
				}
				if n.Online && !force {
					return fmt.Errorf("%s is online; stop it first, or use --force to remove it anyway", n.Name)
				}
				if !confirm(fmt.Sprintf("Remove %s (%s) from the cluster? Its pods stay listed but cannot run until moved.", n.Name, n.ID)) {
					return nil
				}
				if err := c.Do(cmd.Context(), "DELETE", "/cluster/nodes/"+n.ID, nil, nil); err != nil {
					return err
				}
				fmt.Printf("Removed %s.\n", n.Name)
				return nil
			}
			return fmt.Errorf("no server %q (see: cloudify nodes ls)", args[0])
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "remove even if the server is online")
	return cmd
}
