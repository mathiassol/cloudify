package cli

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type catalogVar struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Help     string `json:"help"`
	Default  string `json:"default"`
	Required bool   `json:"required"`
	Secret   bool   `json:"secret"`
	Generate int    `json:"generate"`
}

type catalogApp struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Category    string       `json:"category"`
	Tags        []string     `json:"tags"`
	Website     string       `json:"website"`
	Icon        string       `json:"icon"`
	Variables   []catalogVar `json:"variables"`
	Notes       string       `json:"notes"`
	Compose     string       `json:"compose"`
	Source      string       `json:"source"`
	Error       string       `json:"error"`
	Resources   struct {
		CPU      float64 `json:"cpu"`
		MemoryMB int     `json:"memoryMB"`
		DiskGB   int     `json:"diskGB"`
	} `json:"resources"`
}

type catalogSource struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	URL      string    `json:"url"`
	Ref      string    `json:"ref"`
	SyncedAt time.Time `json:"syncedAt"`
	Apps     int       `json:"apps"`
	Error    string    `json:"error"`
}

func (a catalogApp) needs() string {
	var parts []string
	if a.Resources.CPU > 0 {
		parts = append(parts, fmt.Sprintf("%g CPU", a.Resources.CPU))
	}
	if a.Resources.MemoryMB > 0 {
		parts = append(parts, fmt.Sprintf("%d MB", a.Resources.MemoryMB))
	}
	if a.Resources.DiskGB > 0 {
		parts = append(parts, fmt.Sprintf("%d GB disk", a.Resources.DiskGB))
	}
	return strings.Join(parts, ", ")
}

// findApp resolves "<source>/<id>" or a bare id (built-in first).
func findApp(cmd *cobra.Command, ref string) (catalogApp, error) {
	c, err := client()
	if err != nil {
		return catalogApp{}, err
	}
	source, id, ok := strings.Cut(ref, "/")
	if !ok {
		var list struct {
			Apps []catalogApp `json:"apps"`
		}
		if err := c.Do(cmd.Context(), "GET", "/catalog", nil, &list); err != nil {
			return catalogApp{}, err
		}
		var matches []catalogApp
		for _, a := range list.Apps {
			if a.ID == ref {
				matches = append(matches, a)
			}
		}
		switch {
		case len(matches) == 0:
			return catalogApp{}, fmt.Errorf("no app %q in the catalog (see cloudify apps ls)", ref)
		case len(matches) > 1 && matches[0].Source != "builtin":
			return catalogApp{}, fmt.Errorf("%q is in several catalogs; use <catalog>/<id>", ref)
		}
		source, id = matches[0].Source, matches[0].ID
	}
	var res struct {
		App catalogApp `json:"app"`
	}
	err = c.Do(cmd.Context(), "GET", "/catalog/apps/"+url.PathEscape(source)+"/"+url.PathEscape(id), nil, &res)
	return res.App, err
}

func appsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "apps", Aliases: []string{"app", "catalog"}, Short: "The app catalog: deploy ready-made apps (Nextcloud, Immich, Vaultwarden, ...)"}

	var category string
	ls := &cobra.Command{
		Use: "ls [search]", Short: "List catalog apps", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Apps []catalogApp `json:"apps"`
			}
			if err := c.Do(cmd.Context(), "GET", "/catalog", nil, &res); err != nil {
				return err
			}
			q := ""
			if len(args) > 0 {
				q = strings.ToLower(args[0])
			}
			var keep []catalogApp
			for _, a := range res.Apps {
				text := strings.ToLower(a.ID + " " + a.Name + " " + a.Description + " " + strings.Join(a.Tags, " "))
				if (q == "" || strings.Contains(text, q)) && (category == "" || strings.EqualFold(a.Category, category)) {
					keep = append(keep, a)
				}
			}
			res.Apps = keep
			return output(res, func() {
				if len(keep) == 0 {
					fmt.Println("No apps match.")
					return
				}
				w := table("APP", "NAME", "CATEGORY", "NEEDS", "DESCRIPTION")
				for _, a := range keep {
					id := a.ID
					if a.Source != "builtin" {
						id = a.Source + "/" + a.ID
					}
					desc := truncate(a.Description, 60)
					if a.Error != "" {
						desc = "INVALID: " + truncate(a.Error, 50)
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", id, a.Name, a.Category, a.needs(), desc)
				}
				w.Flush()
				fmt.Println("\nDeploy one with: cloudify apps deploy <app> -p <project>")
			})
		},
	}
	ls.Flags().StringVar(&category, "category", "", "only this category")
	cmd.AddCommand(ls)

	cmd.AddCommand(&cobra.Command{
		Use: "show <app>", Short: "Show an app: what it needs, its variables and its compose file", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := findApp(cmd, args[0])
			if err != nil {
				return err
			}
			return output(a, func() {
				fmt.Printf("%s %s (%s)\n%s\n", a.Icon, a.Name, a.Category, a.Description)
				if a.Website != "" {
					fmt.Println(a.Website)
				}
				if n := a.needs(); n != "" {
					fmt.Println("Needs:", n)
				}
				if len(a.Variables) > 0 {
					fmt.Println("\nVariables (set with --var NAME=VALUE):")
					for _, v := range a.Variables {
						def := v.Default
						if v.Generate > 0 {
							def = "generated"
						}
						if def == "" {
							def = map[bool]string{true: "required", false: "optional"}[v.Required]
						}
						fmt.Printf("  %-24s %s (%s)\n", v.Name, v.Label, def)
					}
				}
				if a.Notes != "" {
					fmt.Println("\n" + strings.TrimSpace(a.Notes))
				}
				fmt.Println("\n" + strings.TrimSpace(a.Compose))
			})
		},
	})

	var project, env, node string
	var vars []string
	deploy := &cobra.Command{
		Use:   "deploy <app>",
		Short: "Deploy an app from the catalog as a project",
		Args:  cobra.ExactArgs(1),
		Example: `  cloudify apps deploy vaultwarden -p vault --var DOMAIN=https://vault.example.com
  cloudify apps deploy nextcloud -p cloud --var TRUSTED_DOMAINS=cloud.example.com`,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := findApp(cmd, args[0])
			if err != nil {
				return err
			}
			if a.Error != "" {
				return fmt.Errorf("this app is invalid: %s", a.Error)
			}
			if project == "" {
				project = a.ID
			}
			given := map[string]string{}
			for _, kv := range vars {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					return fmt.Errorf("--var %q: use NAME=VALUE", kv)
				}
				given[k] = v
			}
			values := map[string]string{}
			var generated []string
			for _, v := range a.Variables {
				val, ok := given[v.Name]
				switch {
				case ok:
				case v.Generate > 0:
					val = randomSecret()
					if len(val) > v.Generate {
						val = val[:v.Generate]
					}
					generated = append(generated, v.Name)
				case v.Default != "":
					val = v.Default
				case v.Required:
					return fmt.Errorf("%s needs %s (%s): add --var %s=...", a.Name, v.Label, v.Name, v.Name)
				}
				values[v.Name] = val
			}
			for k, v := range given {
				values[k] = v
			}
			c, _ := client()
			body := map[string]any{"project": project, "environment": env, "compose": a.Compose, "variables": values, "node": node,
				"app": a.Source + "/" + a.ID}
			var pre struct {
				Plan composePlan `json:"plan"`
			}
			if err := c.Do(cmd.Context(), "POST", "/stacks/preview", body, &pre); err != nil {
				return err
			}
			printComposePlan(pre.Plan)
			if !confirm(fmt.Sprintf("\nDeploy %s as project %s?", a.Name, project)) {
				return fmt.Errorf("aborted (use --yes to deploy without asking)")
			}
			if err := c.Do(cmd.Context(), "POST", "/stacks", body, nil); err != nil {
				return err
			}
			fmt.Printf("\nDeploying %s as project %s. Follow with: cloudify compose show %s\n", a.Name, project, project)
			if len(generated) > 0 {
				fmt.Println("\nGenerated values (kept encrypted with the stack; the console shows them when you edit the project's compose file):")
				for _, k := range generated {
					fmt.Printf("  %s=%s\n", k, values[k])
				}
			}
			if a.Notes != "" {
				fmt.Println("\n" + strings.TrimSpace(a.Notes))
			}
			return nil
		},
	}
	deploy.Flags().StringVarP(&project, "project", "p", "", "project name (default: the app's id)")
	deploy.Flags().StringVar(&env, "env-name", "", "project environment (default production)")
	deploy.Flags().StringArrayVar(&vars, "var", nil, "set a variable: NAME=VALUE (repeatable)")
	deploy.Flags().StringVar(&node, "node", "", "server for the pods (default: automatic)")
	cmd.AddCommand(deploy)

	sources := &cobra.Command{Use: "sources", Aliases: []string{"source", "catalogs"}, Short: "Community catalogs added by Git URL"}
	sources.AddCommand(&cobra.Command{
		Use: "ls", Short: "List community catalogs",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Sources []catalogSource `json:"sources"`
			}
			if err := c.Do(cmd.Context(), "GET", "/catalog", nil, &res); err != nil {
				return err
			}
			return output(res.Sources, func() {
				if len(res.Sources) == 0 {
					fmt.Println("Only the built-in catalog. Add one with: cloudify apps sources add https://github.com/<owner>/<repo>")
					return
				}
				w := table("ID", "NAME", "URL", "APPS", "SYNCED", "ERROR")
				for _, s := range res.Sources {
					u := s.URL
					if s.Ref != "" {
						u += "@" + s.Ref
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n", s.ID, s.Name, u, s.Apps, ago(s.SyncedAt), truncate(s.Error, 50))
				}
				w.Flush()
			})
		},
	})
	var ref, name string
	add := &cobra.Command{
		Use: "add <https-url>", Short: "Add a community catalog (a Git repository with apps/<id>/app.yaml)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Source catalogSource `json:"source"`
			}
			if err := c.Do(cmd.Context(), "POST", "/catalog/sources", map[string]string{"url": args[0], "ref": ref, "name": name}, &res); err != nil {
				return err
			}
			if res.Source.Error != "" {
				return fmt.Errorf("added, but: %s", res.Source.Error)
			}
			fmt.Printf("Added %s with %d apps (id %s).\n", res.Source.Name, res.Source.Apps, res.Source.ID)
			return nil
		},
	}
	add.Flags().StringVar(&ref, "ref", "", "branch or tag (default: the default branch)")
	add.Flags().StringVar(&name, "name", "", "name shown in the catalog")
	sources.AddCommand(add)
	sources.AddCommand(&cobra.Command{
		Use: "sync <id>", Short: "Fetch a community catalog again now", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Source catalogSource `json:"source"`
			}
			if err := c.Do(cmd.Context(), "POST", "/catalog/sources/"+url.PathEscape(args[0])+"/sync", nil, &res); err != nil {
				return err
			}
			if res.Source.Error != "" {
				return fmt.Errorf("%s", res.Source.Error)
			}
			fmt.Printf("%s: %d apps.\n", res.Source.Name, res.Source.Apps)
			return nil
		},
	})
	sources.AddCommand(&cobra.Command{
		Use: "rm <id>", Short: "Remove a community catalog (deployed apps stay)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			if !confirm("Remove this catalog? Apps already deployed from it keep running.") {
				return fmt.Errorf("cancelled (use -y to confirm)")
			}
			return c.Do(cmd.Context(), "DELETE", "/catalog/sources/"+url.PathEscape(args[0]), nil, nil)
		},
	})
	cmd.AddCommand(sources)
	return cmd
}
