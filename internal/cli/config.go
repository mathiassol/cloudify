package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

type applyResult struct {
	Changes []struct {
		Action string `json:"action"`
		Kind   string `json:"kind"`
		Name   string `json:"name"`
		Detail string `json:"detail"`
	} `json:"changes"`
	Warnings []string `json:"warnings"`
	DryRun   bool     `json:"dryRun"`
}

func printApplyPlan(res applyResult) {
	if len(res.Changes) == 0 {
		fmt.Println("Nothing to change: the project matches the file.")
	}
	for _, c := range res.Changes {
		sign := map[string]string{"create": "+", "update": "~", "delete": "-"}[c.Action]
		line := fmt.Sprintf("  %s %s %s", sign, c.Kind, c.Name)
		if c.Detail != "" {
			line += "  (" + c.Detail + ")"
		}
		fmt.Println(line)
	}
	for _, w := range res.Warnings {
		fmt.Println("  warning:", w)
	}
}

func applyCmd() *cobra.Command {
	var file string
	var dryRun, prune bool
	cmd := &cobra.Command{
		Use:   "apply -f <project.cloudify.yaml>",
		Short: "Make a project match a project file (config as code)",
		Long: `Creates or changes a project, its environments, shared variables, pods and
endpoints to match a YAML or JSON file (get one with: cloudify projects export <project>).
Secret values never go in the file: it lists the names pods need. Leaving out variables
keeps the project's shared variables as they are; variables: {} removes them.

The plan is shown first. --prune also deletes the project's pods and endpoints the
file leaves out (with their volumes).`,
		Example: `  cloudify projects export shop -o shop.cloudify.yaml
  cloudify apply -f shop.cloudify.yaml --dry-run
  cloudify apply -f shop.cloudify.yaml --prune`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" {
				return fmt.Errorf("give the project file with -f (or -f - for stdin)")
			}
			var b []byte
			var err error
			if file == "-" {
				b, err = io.ReadAll(io.LimitReader(os.Stdin, 4<<20))
			} else {
				b, err = os.ReadFile(file)
			}
			if err != nil {
				return err
			}
			c, err := client()
			if err != nil {
				return err
			}
			q := url.Values{}
			if prune {
				q.Set("prune", "1")
			}
			post := func(dry bool) (applyResult, error) {
				var res applyResult
				qq := url.Values{}
				for k, v := range q {
					qq[k] = v
				}
				if dry {
					qq.Set("dryRun", "1")
				}
				resp, err := c.Raw(cmd.Context(), "POST", "/config/apply?"+qq.Encode(), bytes.NewReader(b))
				if err != nil {
					return res, err
				}
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				if resp.StatusCode >= 300 {
					return res, fmt.Errorf("apply failed: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
				}
				lastRaw = body
				return res, json.Unmarshal(body, &res)
			}
			plan, err := post(true)
			if err != nil {
				return err
			}
			if dryRun || len(plan.Changes) == 0 {
				return output(plan, func() { printApplyPlan(plan) })
			}
			if !flagJSON {
				printApplyPlan(plan)
			}
			deletes := 0
			for _, ch := range plan.Changes {
				if ch.Action == "delete" {
					deletes++
				}
			}
			if deletes > 0 && !confirm(fmt.Sprintf("Delete %d item(s) as listed?", deletes)) {
				return fmt.Errorf("nothing changed (use --yes to confirm deletions)")
			}
			res, err := post(false)
			if err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("Applied %d change(s).\n", len(res.Changes)) })
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "project file (YAML or JSON; - for stdin)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "only show what would change")
	cmd.Flags().BoolVar(&prune, "prune", false, "delete the project's pods and endpoints the file leaves out")
	return cmd
}

func projectExportCmd() *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use: "export <project>", Short: "Write a project as a project file (YAML) for cloudify apply or Git", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			format := ""
			if flagJSON {
				format = "?format=json"
			}
			resp, err := c.Raw(cmd.Context(), "GET", "/config/projects/"+url.PathEscape(args[0])+format, nil)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode >= 300 {
				return fmt.Errorf("export failed: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			}
			if out == "" || out == "-" {
				_, err = os.Stdout.Write(body)
				return err
			}
			if err := os.WriteFile(out, body, 0o644); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "Wrote %s. Apply it with: cloudify apply -f %s\n", out, out)
			if strings.Contains(string(body), "secrets:") {
				fmt.Fprintln(os.Stderr, "Secret values are not in the file; it lists the names the pods need.")
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "", "file to write (default: stdout)")
	return cmd
}
