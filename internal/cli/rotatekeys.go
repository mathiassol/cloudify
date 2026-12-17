package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

type keyRotationView struct {
	Generation int    `json:"generation"`
	Phase      string `json:"phase"`
	Target     int    `json:"target"`
	Reason     string `json:"reason"`
	Waiting    []struct {
		Name   string `json:"name"`
		Reason string `json:"reason"`
	} `json:"waiting"`
	Resealed bool `json:"resealed"`
	Reseal   *struct {
		Resealed int `json:"resealed"`
		Failed   int `json:"failed"`
	} `json:"reseal"`
	Message string `json:"message"`
}

func printKeyRotation(k keyRotationView) {
	fmt.Printf("Master key generation: %d\n", k.Generation)
	switch k.Phase {
	case "idle":
		fmt.Println("Rotation:   never rotated")
	case "requested":
		fmt.Printf("Rotation:   requested (%s), not started yet\n", k.Reason)
	default:
		fmt.Printf("Rotation:   to generation %d: %s", k.Target, k.Phase)
		if k.Reason != "" {
			fmt.Printf(" (%s)", k.Reason)
		}
		fmt.Println()
	}
	if k.Phase == "done" || k.Phase == "resealing" {
		done := "no"
		if k.Resealed {
			done = "yes"
		}
		if k.Reseal != nil {
			done += fmt.Sprintf(" (%d values", k.Reseal.Resealed)
			if k.Reseal.Failed > 0 {
				done += fmt.Sprintf(", %d could not be opened and keep their old key", k.Reseal.Failed)
			}
			done += ")"
		}
		fmt.Printf("Re-sealed:  %s\n", done)
	}
	for _, w := range k.Waiting {
		fmt.Printf("  waiting for %s: %s\n", w.Name, w.Reason)
	}
	if k.Message != "" {
		fmt.Println("Note:", k.Message)
	}
}

func sysRotateKeys() *cobra.Command {
	var status, noWait bool
	cmd := &cobra.Command{
		Use:   "rotate-keys",
		Short: "Replace the cluster master key (done automatically when a server is removed)",
		Long: `Generates a new master key, hands it to every server and switches over once
all of them hold it; then re-seals stored secrets with it. Everyone is signed
out once (sessions signed with the old key stop working). Servers that are
offline are waited for; servers on an older version must be updated first.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Keys keyRotationView `json:"keys"`
			}
			if status {
				if err := c.Do(cmd.Context(), "GET", "/cluster/keys", nil, &res); err != nil {
					return err
				}
				return output(res.Keys, func() { printKeyRotation(res.Keys) })
			}
			if !flagJSON && !confirm("Rotate the master key? Everyone will have to sign in again.") {
				return fmt.Errorf("aborted (use --yes)")
			}
			if err := c.Do(cmd.Context(), "POST", "/cluster/rotate-keys", nil, &res); err != nil {
				return err
			}
			if noWait || flagJSON {
				return output(res.Keys, func() { printKeyRotation(res.Keys) })
			}
			fmt.Println("Rotation requested.")
			last := ""
			deadline := time.Now().Add(5 * time.Minute)
			for time.Now().Before(deadline) {
				select {
				case <-cmd.Context().Done():
					return nil
				case <-time.After(2 * time.Second):
				}
				if err := c.Do(cmd.Context(), "GET", "/cluster/keys", nil, &res); err != nil {
					return fmt.Errorf("%w (the rotation continues on the servers; check with: cloudify system rotate-keys --status)", err)
				}
				k := res.Keys
				if k.Phase != last {
					last = k.Phase
					fmt.Printf("%s  %s\n", time.Now().Format("15:04:05"), k.Phase)
				}
				if k.Phase == "done" && k.Resealed {
					printKeyRotation(k)
					return nil
				}
			}
			fmt.Println("Still running (a server may be offline); check with: cloudify system rotate-keys --status")
			return nil
		},
	}
	cmd.Flags().BoolVar(&status, "status", false, "only show the current state")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "start and return immediately")
	return cmd
}
