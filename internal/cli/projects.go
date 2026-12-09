package cli

import (
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

type projectView struct {
	ID           string                       `json:"id"`
	Name         string                       `json:"name"`
	Description  string                       `json:"description"`
	Environments []string                     `json:"environments"`
	Variables    map[string]map[string]string `json:"variables"`
	Pods         []podView                    `json:"pods"`
}

func projectsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "projects", Aliases: []string{"project", "proj"}, Short: "Group pods into projects with environments (production, staging, ...)"}
	get := func(cmd *cobra.Command, id string) (projectView, error) {
		c, err := client()
		if err != nil {
			return projectView{}, err
		}
		var res struct {
			Project projectView `json:"project"`
		}
		err = c.Do(cmd.Context(), "GET", "/projects/"+id, nil, &res)
		return res.Project, err
	}
	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List projects",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Projects []projectView `json:"projects"`
			}
			if err := c.Do(cmd.Context(), "GET", "/projects", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if len(res.Projects) == 0 {
					fmt.Println("No projects yet. Create one with: cloudify projects create <name>")
					return
				}
				w := table("PROJECT", "ENVIRONMENTS", "PODS", "RUNNING")
				for _, p := range res.Projects {
					run := 0
					for _, pod := range p.Pods {
						if pod.Status.Phase == "running" {
							run++
						}
					}
					fmt.Fprintf(w, "%s\t%s\t%d\t%d\n", p.ID, strings.Join(p.Environments, ", "), len(p.Pods), run)
				}
				w.Flush()
			})
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use: "show <project>", Short: "Show a project's environments, pods and variables", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := get(cmd, args[0])
			if err != nil {
				return err
			}
			return output(p, func() {
				fmt.Printf("%s", p.Name)
				if p.Description != "" {
					fmt.Printf(": %s", p.Description)
				}
				fmt.Println()
				for _, env := range p.Environments {
					fmt.Printf("\n[%s]  names: <alias>.%s.internal\n", env, p.ID)
					w := table("  POD", "ALIASES", "STATUS", "NODE", "IMAGE")
					for _, pod := range p.Pods {
						if pod.Environment != env {
							continue
						}
						fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\n", pod.Name, strings.Join(pod.Aliases, ","), pod.Status.Phase, pod.NodeName, truncate(pod.Image, 40))
					}
					w.Flush()
					vars := map[string]string{}
					for k, v := range p.Variables["*"] {
						vars[k] = v
					}
					for k, v := range p.Variables[env] {
						vars[k] = v
					}
					if len(vars) > 0 {
						keys := make([]string, 0, len(vars))
						for k := range vars {
							keys = append(keys, k)
						}
						sort.Strings(keys)
						fmt.Printf("  variables: %s\n", strings.Join(keys, ", "))
					}
				}
			})
		},
	})
	var desc string
	var envs []string
	create := &cobra.Command{
		Use: "create <name>", Short: "Create a project", Args: cobra.ExactArgs(1),
		Example: `  cloudify projects create shop
  cloudify projects create shop --env production --env staging
  cloudify pods create shop-db --image postgres:16 --project shop --alias db`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			body := map[string]any{"id": args[0], "description": desc}
			if len(envs) > 0 {
				body["environments"] = envs
			}
			if err := c.Do(cmd.Context(), "POST", "/projects", body, nil); err != nil {
				return err
			}
			fmt.Printf("Created project %s. Pods in it reach each other by alias (db, web, ...) or <alias>.%s.internal.\n", args[0], args[0])
			return nil
		},
	}
	create.Flags().StringVar(&desc, "description", "", "description")
	create.Flags().StringArrayVar(&envs, "env", nil, "environment (repeatable; default production)")
	cmd.AddCommand(create)

	var deletePods bool
	rm := &cobra.Command{
		Use: "rm <project>", Short: "Delete a project", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			q := ""
			if deletePods {
				if !confirm(fmt.Sprintf("Delete project %s AND all its pods and their data?", args[0])) {
					return fmt.Errorf("aborted (use --yes to confirm non-interactively)")
				}
				q = "?pods=delete"
			}
			return c.Do(cmd.Context(), "DELETE", "/projects/"+args[0]+q, nil, nil)
		},
	}
	rm.Flags().BoolVar(&deletePods, "delete-pods", false, "also delete the project's pods and their data")
	cmd.AddCommand(rm)

	env := &cobra.Command{Use: "env", Short: "Add or remove environments"}
	var from string
	var withData bool
	add := &cobra.Command{
		Use: "add <project> <environment>", Short: "Add an environment (optionally copying another one's pods)", Args: cobra.ExactArgs(2),
		Example: `  cloudify projects env add shop staging --from production               # same pods, fresh data
  cloudify projects env add shop staging --from production --with-data   # and a copy of the data`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Created []string `json:"created"`
			}
			if err := c.Do(cmd.Context(), "POST", "/projects/"+args[0]+"/environments", map[string]any{"name": args[1], "from": from, "data": withData}, &res); err != nil {
				return err
			}
			if len(res.Created) > 0 && withData {
				fmt.Printf("Added %s with copies of %s's pods: %s. Their data is being copied; each starts when its copy is in.\n", args[1], from, strings.Join(res.Created, ", "))
			} else if len(res.Created) > 0 {
				fmt.Printf("Added %s with copies of %s's pods: %s (settings copied, data starts empty).\n", args[1], from, strings.Join(res.Created, ", "))
			} else {
				fmt.Printf("Added environment %s.\n", args[1])
			}
			return nil
		},
	}
	add.Flags().StringVar(&from, "from", "", "copy the pods of this environment")
	add.Flags().BoolVar(&withData, "with-data", false, "also copy the volumes (each copy runs on the same server as its original)")
	var envDeletePods bool
	envRm := &cobra.Command{
		Use: "rm <project> <environment>", Short: "Remove an environment", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			q := ""
			if envDeletePods {
				if !confirm(fmt.Sprintf("Delete environment %s of %s AND its pods and their data?", args[1], args[0])) {
					return fmt.Errorf("aborted (use --yes to confirm non-interactively)")
				}
				q = "?pods=delete"
			}
			return c.Do(cmd.Context(), "DELETE", "/projects/"+args[0]+"/environments/"+args[1]+q, nil, nil)
		},
	}
	envRm.Flags().BoolVar(&envDeletePods, "delete-pods", false, "also delete the environment's pods")
	env.AddCommand(add, envRm)
	cmd.AddCommand(env)
	projectAccessCmds(cmd)
	cmd.AddCommand(projectExportCmd())

	var varEnv string
	var unset bool
	vars := &cobra.Command{
		Use: "set <project> KEY=VALUE...", Short: "Set shared variables (pods restart to pick them up)", Args: cobra.MinimumNArgs(2),
		Example: `  cloudify projects set shop DATABASE_URL=postgres://db/shop
  cloudify projects set shop LOG_LEVEL=debug --env staging
  cloudify projects set shop LOG_LEVEL --unset --env staging`,
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := get(cmd, args[0])
			if err != nil {
				return err
			}
			if p.Variables == nil {
				p.Variables = map[string]map[string]string{}
			}
			scope := varEnv
			if scope == "" {
				scope = "*"
			}
			if p.Variables[scope] == nil {
				p.Variables[scope] = map[string]string{}
			}
			for _, kv := range args[1:] {
				k, v, ok := strings.Cut(kv, "=")
				if unset {
					delete(p.Variables[scope], k)
					continue
				}
				if !ok {
					return fmt.Errorf("%q: use KEY=VALUE", kv)
				}
				p.Variables[scope][k] = v
			}
			c, _ := client()
			var res struct {
				Restarted int `json:"restarted"`
			}
			if err := c.Do(cmd.Context(), "PATCH", "/projects/"+args[0], map[string]any{"variables": p.Variables}, &res); err != nil {
				return err
			}
			fmt.Printf("Saved. %d pod(s) restart to pick up the change.\n", res.Restarted)
			return nil
		},
	}
	vars.Flags().StringVar(&varEnv, "env", "", "only this environment (default: all)")
	vars.Flags().BoolVar(&unset, "unset", false, "remove the variables")
	cmd.AddCommand(vars)

	for _, action := range []string{"start", "stop", "restart"} {
		action := action
		var aEnv string
		ac := &cobra.Command{
			Use: action + " <project>", Short: strings.ToUpper(action[:1]) + action[1:] + " every pod of a project", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				c, err := client()
				if err != nil {
					return err
				}
				q := ""
				if aEnv != "" {
					q = "?environment=" + aEnv
				}
				var res struct {
					Pods int `json:"pods"`
				}
				if err := c.Do(cmd.Context(), "POST", "/projects/"+args[0]+"/"+action+q, nil, &res); err != nil {
					return err
				}
				fmt.Printf("%d pod(s): %s\n", res.Pods, action)
				return nil
			},
		}
		ac.Flags().StringVar(&aEnv, "env", "", "only this environment")
		cmd.AddCommand(ac)
	}
	return cmd
}
