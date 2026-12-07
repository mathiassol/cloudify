package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

type replicaView struct {
	Pod          string    `json:"pod"`
	Enabled      bool      `json:"enabled"`
	Target       string    `json:"target"`
	EveryMinutes int       `json:"everyMinutes"`
	Failover     bool      `json:"failover"`
	Holder       string    `json:"holder"`
	Source       string    `json:"source"`
	Gen          int64     `json:"gen"`
	SyncedAt     time.Time `json:"syncedAt"`
	Size         int64     `json:"size"`
	Sent         int64     `json:"sent"`
	TookMs       int64     `json:"tookMs"`
	PauseMs      int64     `json:"pauseMs"`
	Error        string    `json:"error"`
	ErrorAt      time.Time `json:"errorAt"`
}

func replicationCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "replication", Aliases: []string{"replicas"}, Short: "Continuous copies of pod volumes on another server, and failover",
		Long: "A replicated pod's volumes are copied to another server every few minutes (only changes travel; the pod is paused\n" +
			"for a moment at the end of each copy so it is consistent). If the pod's server dies, start it from the copy\n" +
			"(cloudify replication promote), or turn on failover to have that happen on its own.",
	}
	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "Pods with replication on",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Replication []replicaView `json:"replication"`
			}
			if err := c.Do(cmd.Context(), "GET", "/replication", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				names := nodeNames(cmd, c) // after output picked the response to print
				w := table("POD", "COPY ON", "LAST COPY", "SIZE", "PAUSE", "FAILOVER", "PROBLEM")
				for _, r := range res.Replication {
					last := "never"
					if !r.SyncedAt.IsZero() {
						last = ago(r.SyncedAt) + " ago"
					}
					problem := ""
					if r.Error != "" && r.ErrorAt.After(r.SyncedAt) {
						problem = truncate(r.Error, 50)
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%dms\t%v\t%s\n", r.Pod, or(names[r.Holder], "-"), last, humanBytes(uint64(r.Size)), r.PauseMs, r.Failover, problem)
				}
				w.Flush()
			})
		},
	}, replicationSetCmd(), replicationSyncCmd(), replicationPromoteCmd())
	return cmd
}

func replicationSetCmd() *cobra.Command {
	var off, failover bool
	var to string
	var every int
	cmd := &cobra.Command{
		Use: "set <pod>", Short: "Turn replication on (or off) for a pod", Args: cobra.ExactArgs(1),
		Example: "  cloudify replication set db                      # copy every 5 minutes to the best other server\n" +
			"  cloudify replication set db --to server2 --every 2 --failover\n" +
			"  cloudify replication set db --off",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Replication replicaView `json:"replication"`
			}
			body := map[string]any{"enabled": !off, "target": to, "everyMinutes": every, "failover": failover && !off}
			if err := c.Do(cmd.Context(), "PUT", "/pods/"+args[0]+"/replication", body, &res); err != nil {
				return err
			}
			return output(res, func() {
				if off {
					fmt.Printf("Replication off for %s; its copy is removed.\n", args[0])
					return
				}
				if !res.Replication.Enabled {
					fmt.Printf("%s has no volumes, so there is nothing to copy. Failover is on: if its server is gone, it starts on another one.\n", args[0])
					return
				}
				m := every
				if m == 0 {
					m = 5
				}
				fmt.Printf("%s is copied every %d minutes. The first copy starts within half a minute.\n", args[0], m)
				if failover {
					fmt.Println("Failover is on: if its server is gone, it starts from the copy on its own.")
				}
			})
		},
	}
	cmd.Flags().BoolVar(&off, "off", false, "turn replication off (and drop the copy)")
	cmd.Flags().StringVar(&to, "to", "", "server to hold the copy (default: the online server with the most free disk)")
	cmd.Flags().IntVar(&every, "every", 0, "minutes between copies (default 5)")
	cmd.Flags().BoolVar(&failover, "failover", false, "start the pod from its copy on its own when its server is gone")
	return cmd
}

func replicationSyncCmd() *cobra.Command {
	return &cobra.Command{
		Use: "sync <pod>", Short: "Copy a pod's changes now", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Replication replicaView `json:"replication"`
			}
			if err := c.Do(cmd.Context(), "POST", "/pods/"+args[0]+"/replication/sync", nil, &res); err != nil {
				return err
			}
			r := res.Replication
			return output(res, func() {
				fmt.Printf("Copied: %s sent, %s in all, took %dms (paused %dms).\n", humanBytes(uint64(r.Sent)), humanBytes(uint64(r.Size)), r.TookMs, r.PauseMs)
			})
		},
	}
}

func replicationPromoteCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use: "promote <pod>", Short: "Start a pod from its copy on the other server (when its own server is gone)", Args: cobra.ExactArgs(1),
		Long: "The pod starts on the server holding its copy, with the data of the last copy. Changes after it are lost.\n" +
			"Refused while the pod's own server is online (move the pod instead), unless --force.",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res map[string]any
			if err := c.Do(cmd.Context(), "POST", "/pods/"+args[0]+"/replication/promote", map[string]any{"force": force}, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("%s is starting from its copy.\n", args[0]) })
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "even if the pod's server is online (its copy there is abandoned)")
	return cmd
}
