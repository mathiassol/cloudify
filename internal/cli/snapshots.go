package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

func snapshotsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "snapshots", Aliases: []string{"snap"}, Short: "Pod snapshots (copied to other servers)"}
	cmd.AddCommand(&cobra.Command{
		Use: "ls <pod>", Short: "List snapshots of a pod", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Snapshots []struct {
					ID        string    `json:"id"`
					CreatedAt time.Time `json:"createdAt"`
					Size      int64     `json:"size"`
					Locations []string  `json:"locations"`
					Reason    string    `json:"reason"`
				} `json:"snapshots"`
				Policy map[string]any `json:"policy"`
			}
			if err := c.Do(cmd.Context(), "GET", "/pods/"+args[0]+"/snapshots", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("ID", "TAKEN", "SIZE", "COPIES", "REASON")
				for _, s := range res.Snapshots {
					fmt.Fprintf(w, "%s\t%s ago\t%s\t%d\t%s\n", s.ID, ago(s.CreatedAt), humanBytes(uint64(s.Size)), len(s.Locations), s.Reason)
				}
				w.Flush()
				fmt.Printf("\npolicy: %v (enable with: cloudify snapshots schedule %s --every 24 --keep 7)\n", res.Policy, args[0])
			})
		},
	}, &cobra.Command{
		Use: "take <pod>", Short: "Take a snapshot now", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res map[string]any
			if err := c.Do(cmd.Context(), "POST", "/pods/"+args[0]+"/snapshots", nil, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Println("Snapshot taken and copied to peers.") })
		},
	}, restoreCmd(), scheduleCmd())
	return cmd
}

func restoreCmd() *cobra.Command {
	var snap, node string
	cmd := &cobra.Command{
		Use: "restore <pod>", Short: "Restore a pod from a snapshot (optionally onto another server)", Args: cobra.ExactArgs(1),
		Example: "  cloudify snapshots restore mc                 # latest snapshot, best available server\n  cloudify snapshots restore mc --node server2",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirm(fmt.Sprintf("Restore %s? Current data in its volumes will be replaced.", args[0])) {
				return fmt.Errorf("aborted (use --yes)")
			}
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Pod podView `json:"pod"`
			}
			if err := c.Do(cmd.Context(), "POST", "/pods/"+args[0]+"/restore", map[string]string{"snapshot": snap, "node": node}, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("Restored %s on %s; it is starting.\n", args[0], res.Pod.NodeName) })
		},
	}
	cmd.Flags().StringVar(&snap, "snapshot", "", "snapshot id (default: latest)")
	cmd.Flags().StringVar(&node, "node", "", "server to restore onto (default: best available)")
	return cmd
}

func scheduleCmd() *cobra.Command {
	var every, keep, copies int
	var off bool
	cmd := &cobra.Command{
		Use: "schedule <pod>", Short: "Enable/disable automatic snapshots", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			e := podsEdit()
			e.SetContext(cmd.Context())
			c, err := client()
			if err != nil {
				return err
			}
			var cur struct {
				Pod map[string]any `json:"pod"`
			}
			if err := c.Do(cmd.Context(), "GET", "/pods/"+args[0], nil, &cur); err != nil {
				return err
			}
			spec := map[string]any{}
			for _, k := range []string{"name", "description", "isolation", "image", "command", "workingDir", "env", "cpu", "memoryMB", "diskGB",
				"volumes", "ports", "secrets", "restart", "labels", "template", "templateParams"} {
				if v, ok := cur.Pod[k]; ok && v != nil {
					spec[k] = v
				}
			}
			spec["snapshots"] = map[string]any{"enabled": !off, "intervalHours": every, "keep": keep, "copies": copies}
			if err := c.Do(cmd.Context(), "PATCH", "/pods/"+args[0], spec, nil); err != nil {
				return err
			}
			return outputCustom(spec["snapshots"], func() {
				if off {
					fmt.Println("Automatic snapshots disabled.")
				} else {
					fmt.Printf("Snapshots every %dh, keeping %d, %d copy(ies) on other servers.\n", every, keep, copies)
				}
			})
		},
	}
	cmd.Flags().IntVar(&every, "every", 24, "interval in hours")
	cmd.Flags().IntVar(&keep, "keep", 7, "snapshots to keep")
	cmd.Flags().IntVar(&copies, "copies", 1, "copies on other servers")
	cmd.Flags().BoolVar(&off, "off", false, "disable")
	return cmd
}
