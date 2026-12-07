package cli

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type moveView struct {
	ID         string    `json:"id"`
	Pods       []string  `json:"pods"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	State      string    `json:"state"`
	Step       string    `json:"step"`
	Error      string    `json:"error"`
	Bytes      int64     `json:"bytes"`
	Reason     string    `json:"reason"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
}

type movePlanView struct {
	Pods     []string `json:"pods"`
	FromName string   `json:"fromName"`
	ToName   string   `json:"toName"`
	Bytes    int64    `json:"bytes"`
	MemoryMB int      `json:"memoryMB"`
	Warnings []string `json:"warnings"`
}

func podsMove() *cobra.Command {
	var dry, wait bool
	cmd := &cobra.Command{
		Use: "move <pod> <server>", Short: "Move a pod, with its volumes, logs and metrics, to another server", Args: cobra.ExactArgs(2),
		Long: "The pod stops, its data is copied to the other server, and it starts there. Pods that share volumes with it move along.\n" +
			"Downtime is about the time it takes to copy the data; --dry-run shows how much that is.",
		Example: "  cloudify pods move db server2 --dry-run\n  cloudify pods move db server2",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Move *moveView    `json:"move"`
				Plan movePlanView `json:"plan"`
			}
			if err := c.Do(cmd.Context(), "POST", "/pods/"+args[0]+"/move", map[string]any{"node": args[1], "dryRun": dry}, &res); err != nil {
				return err
			}
			if dry {
				return output(res, func() {
					fmt.Printf("Would move %s from %s to %s: %s of data, %d MB of memory limits.\n",
						strings.Join(res.Plan.Pods, ", "), res.Plan.FromName, res.Plan.ToName, humanBytes(uint64(res.Plan.Bytes)), res.Plan.MemoryMB)
					for _, w := range res.Plan.Warnings {
						fmt.Println("  note:", w)
					}
				})
			}
			if !wait {
				return output(res, func() {
					fmt.Printf("Moving %s to %s (move %s). Follow with: cloudify moves\n", strings.Join(res.Move.Pods, ", "), res.Plan.ToName, res.Move.ID)
				})
			}
			mv, err := waitMove(cmd, c, res.Move.ID)
			if err != nil {
				return err
			}
			return output(mv, func() {
				fmt.Printf("Moved %s to %s (%s in %s).\n", strings.Join(mv.Pods, ", "), res.Plan.ToName, humanBytes(uint64(mv.Bytes)), mv.FinishedAt.Sub(mv.StartedAt).Round(time.Second))
			})
		},
	}
	cmd.Flags().BoolVar(&dry, "dry-run", false, "only show what would move and how much data")
	cmd.Flags().BoolVar(&wait, "wait", true, "wait until the move is done")
	return cmd
}

func waitMove(cmd *cobra.Command, c *Client, id string) (moveView, error) {
	last, start := "", time.Now()
	for {
		var res struct {
			Move moveView `json:"move"`
		}
		err := c.Do(cmd.Context(), "GET", "/moves/"+id, nil, &res)
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == 404 && time.Since(start) < 30*time.Second {
			// The move runs on the pod's server; its record reaches this
			// server a moment later.
			time.Sleep(time.Second)
			continue
		}
		if err != nil {
			return res.Move, err
		}
		mv := res.Move
		if mv.Step != last && mv.Step != "" && !flagJSON {
			fmt.Println("  " + mv.Step)
			last = mv.Step
		}
		switch mv.State {
		case "done":
			return mv, nil
		case "failed":
			return mv, errors.New("move failed: " + mv.Error)
		}
		select {
		case <-cmd.Context().Done():
			return mv, cmd.Context().Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func movesCmd() *cobra.Command {
	var pod string
	cmd := &cobra.Command{
		Use: "moves", Short: "Recent pod moves between servers",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Moves []moveView `json:"moves"`
			}
			path := "/moves"
			if pod != "" {
				path += "?pod=" + pod
			}
			if err := c.Do(cmd.Context(), "GET", path, nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				names := nodeNames(cmd, c) // after output picked the response to print
				w := table("PODS", "FROM", "TO", "STATE", "DATA", "STARTED", "DETAIL")
				for _, m := range res.Moves {
					detail := m.Step
					if m.State == "failed" {
						detail = m.Error
					}
					if m.Reason != "" {
						detail = strings.TrimSpace(m.Reason + " " + detail)
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s ago\t%s\n", strings.Join(m.Pods, ","), or(names[m.From], m.From), or(names[m.To], m.To), m.State,
						humanBytes(uint64(m.Bytes)), ago(m.StartedAt), truncate(detail, 60))
				}
				w.Flush()
			})
		},
	}
	cmd.Flags().StringVar(&pod, "pod", "", "only moves of this pod")
	return cmd
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// nodeNames maps server ids to names.
func nodeNames(cmd *cobra.Command, c *Client) map[string]string {
	var res struct {
		Nodes []struct{ ID, Name string } `json:"nodes"`
	}
	out := map[string]string{}
	if c.Do(cmd.Context(), "GET", "/nodes", nil, &res) == nil {
		for _, n := range res.Nodes {
			out[n.ID] = n.Name
		}
	}
	return out
}

// nodeID resolves a server name or id.
func nodeID(cmd *cobra.Command, c *Client, ref string) (string, error) {
	for id, name := range nodeNames(cmd, c) {
		if id == ref || strings.EqualFold(name, ref) {
			return id, nil
		}
	}
	return "", fmt.Errorf("unknown server %q", ref)
}

func nodesCordonCmd(cordon bool) *cobra.Command {
	use, short := "cordon <server>", "Stop placing new pods on a server (running pods stay)"
	if !cordon {
		use, short = "uncordon <server>", "Place new pods on a server again"
	}
	return &cobra.Command{
		Use: use, Short: short, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			id, err := nodeID(cmd, c, args[0])
			if err != nil {
				return err
			}
			var res map[string]any
			if err := c.Do(cmd.Context(), "PATCH", "/nodes/"+id, map[string]any{"cordoned": cordon}, &res); err != nil {
				return err
			}
			return output(res, func() {
				if cordon {
					fmt.Printf("%s takes no new pods.\n", args[0])
				} else {
					fmt.Printf("%s takes new pods again.\n", args[0])
				}
			})
		},
	}
}

func nodesDrainCmd() *cobra.Command {
	var dry, wait bool
	cmd := &cobra.Command{
		Use: "drain <server>", Short: "Move every pod off a server (and cordon it)", Args: cobra.ExactArgs(1),
		Long: "The server is cordoned, then its pods move one group at a time to the server with the most free memory.\n" +
			"Afterwards it is safe to update, resize or remove it. Undo the cordon with: cloudify nodes uncordon <server>",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			if dry {
				var res struct {
					Plan []struct {
						Pods   []string `json:"pods"`
						ToName string   `json:"toName"`
						Bytes  int64    `json:"bytes"`
						Error  string   `json:"error"`
					} `json:"plan"`
				}
				if err := c.Do(cmd.Context(), "POST", "/nodes/"+args[0]+"/drain", map[string]any{"dryRun": true}, &res); err != nil {
					return err
				}
				return output(res, func() {
					if len(res.Plan) == 0 {
						fmt.Println("No pods on this server.")
						return
					}
					w := table("PODS", "TO", "DATA", "PROBLEM")
					for _, s := range res.Plan {
						fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", strings.Join(s.Pods, ","), or(s.ToName, "-"), humanBytes(uint64(s.Bytes)), s.Error)
					}
					w.Flush()
				})
			}
			var res map[string]any
			if err := c.Do(cmd.Context(), "POST", "/nodes/"+args[0]+"/drain", map[string]any{}, &res); err != nil {
				return err
			}
			if !wait {
				return output(res, func() { fmt.Println("Draining. Follow with: cloudify moves") })
			}
			current := ""
			for {
				var st struct {
					Drain *struct {
						State   string   `json:"state"`
						Current string   `json:"current"`
						Moved   []string `json:"moved"`
						Failed  []string `json:"failed"`
					} `json:"drain"`
				}
				if err := c.Do(cmd.Context(), "GET", "/nodes/"+args[0]+"/drain", nil, &st); err != nil {
					return err
				}
				d := st.Drain
				if d != nil && d.Current != current && d.Current != "" && !flagJSON {
					fmt.Println("  moving " + d.Current)
					current = d.Current
				}
				if d != nil && d.State != "running" {
					return output(d, func() {
						fmt.Printf("Moved %d pods.\n", len(d.Moved))
						for _, f := range d.Failed {
							fmt.Println("  not moved:", f)
						}
					})
				}
				select {
				case <-cmd.Context().Done():
					return cmd.Context().Err()
				case <-time.After(2 * time.Second):
				}
			}
		},
	}
	cmd.Flags().BoolVar(&dry, "dry-run", false, "only show where each pod would go")
	cmd.Flags().BoolVar(&wait, "wait", true, "wait until the server is empty")
	return cmd
}

func nodesLabelCmd() *cobra.Command {
	var rm []string
	cmd := &cobra.Command{
		Use: "label <server> [KEY=VALUE...]", Short: "Set or remove server labels (pods can require them with --needs-label)", Args: cobra.MinimumNArgs(1),
		Example: "  cloudify nodes label server2 disk=ssd gpu=nvidia\n  cloudify nodes label server2 --rm gpu",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			id, err := nodeID(cmd, c, args[0])
			if err != nil {
				return err
			}
			var cur struct {
				Node struct {
					Labels map[string]string `json:"labels"`
				} `json:"node"`
			}
			if err := c.Do(cmd.Context(), "GET", "/nodes/"+id, nil, &cur); err != nil {
				return err
			}
			labels := cur.Node.Labels
			if labels == nil {
				labels = map[string]string{}
			}
			for _, kv := range args[1:] {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || k == "" {
					return fmt.Errorf("want KEY=VALUE, got %q", kv)
				}
				labels[k] = v
			}
			for _, k := range rm {
				delete(labels, k)
			}
			var res map[string]any
			if err := c.Do(cmd.Context(), "PATCH", "/nodes/"+id, map[string]any{"labels": labels}, &res); err != nil {
				return err
			}
			return output(res, func() {
				var parts []string
				for k, v := range labels {
					parts = append(parts, k+"="+v)
				}
				sort.Strings(parts)
				fmt.Printf("%s labels: %s\n", args[0], or(strings.Join(parts, " "), "(none)"))
			})
		},
	}
	cmd.Flags().StringArrayVar(&rm, "rm", nil, "remove this label (repeatable)")
	return cmd
}
