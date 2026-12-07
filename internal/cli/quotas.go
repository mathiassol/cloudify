package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

type quotaView struct {
	ID       string  `json:"id"`
	Pods     int     `json:"pods"`
	CPU      float64 `json:"cpu"`
	MemoryMB int     `json:"memoryMB"`
	DiskGB   int     `json:"diskGB"`
	Used     struct {
		Pods     int     `json:"pods"`
		CPU      float64 `json:"cpu"`
		MemoryMB int     `json:"memoryMB"`
		DiskGB   int     `json:"diskGB"`
	} `json:"used"`
}

// quotaID turns user:<name> into user:<id>; project:<id> stays.
func quotaID(cmd *cobra.Command, c *Client, ref string) (string, error) {
	kind, key, ok := strings.Cut(ref, ":")
	if !ok || (kind != "user" && kind != "project") || key == "" {
		return "", fmt.Errorf("say user:<name> or project:<id>, got %q", ref)
	}
	if kind == "user" {
		u, err := findUser(cmd, c, key)
		if err != nil {
			return "", err
		}
		id, _ := u["id"].(string)
		return "user:" + id, nil
	}
	return ref, nil
}

func quotasCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "quotas", Short: "Caps on what a user creates or a project holds (pods, CPU, memory, disk)"}
	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List quotas and what they use",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Quotas []quotaView `json:"quotas"`
			}
			if err := c.Do(cmd.Context(), "GET", "/quotas", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				users := map[string]string{}
				var ul struct {
					Users []struct{ ID, Username string } `json:"users"`
				}
				if c.Do(cmd.Context(), "GET", "/users", nil, &ul) == nil {
					for _, u := range ul.Users {
						users[u.ID] = u.Username
					}
				}
				cap := func(used, max float64, unit string) string {
					if max == 0 {
						return fmt.Sprintf("%g%s (no cap)", used, unit)
					}
					return fmt.Sprintf("%g/%g%s", used, max, unit)
				}
				w := table("FOR", "PODS", "CPU", "MEMORY", "DISK")
				for _, q := range res.Quotas {
					who := q.ID
					if id, ok := strings.CutPrefix(q.ID, "user:"); ok && users[id] != "" {
						who = "user:" + users[id]
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", who, cap(float64(q.Used.Pods), float64(q.Pods), ""), cap(q.Used.CPU, q.CPU, ""),
						cap(float64(q.Used.MemoryMB), float64(q.MemoryMB), " MB"), cap(float64(q.Used.DiskGB), float64(q.DiskGB), " GB"))
				}
				w.Flush()
			})
		},
	})
	var podsN, mem, disk int
	var cpu float64
	set := &cobra.Command{
		Use: "set <user:NAME|project:ID>", Short: "Set a quota (0 removes a cap; all 0 removes the quota)", Args: cobra.ExactArgs(1),
		Example: "  cloudify quotas set user:alice --pods 5 --cpu 4 --memory 8192\n  cloudify quotas set project:shop --memory 16384 --disk 200",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			id, err := quotaID(cmd, c, args[0])
			if err != nil {
				return err
			}
			var res map[string]any
			body := map[string]any{"pods": podsN, "cpu": cpu, "memoryMB": mem, "diskGB": disk}
			if err := c.Do(cmd.Context(), "PUT", "/quotas/"+id, body, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("Quota for %s set. Changes that go past it are refused.\n", args[0]) })
		},
	}
	set.Flags().IntVar(&podsN, "pods", 0, "pods (copies count)")
	set.Flags().Float64Var(&cpu, "cpu", 0, "CPU cores (pods then need a CPU limit)")
	set.Flags().IntVar(&mem, "memory", 0, "memory in MB (pods then need a memory limit)")
	set.Flags().IntVar(&disk, "disk", 0, "disk budget in GB (pods with volumes then need a disk budget)")
	cmd.AddCommand(set, &cobra.Command{
		Use: "rm <user:NAME|project:ID>", Short: "Remove a quota", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			id, err := quotaID(cmd, c, args[0])
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "DELETE", "/quotas/"+id, nil, nil)
		},
	})
	return cmd
}
