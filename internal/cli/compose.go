package cli

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

type composeEndpoint struct {
	Pod       string `json:"pod"`
	Service   string `json:"service"`
	Port      int    `json:"port"`
	Published int    `json:"published"`
	Kind      string `json:"kind"`
}

type composeVariable struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
	Set      bool   `json:"set"`
	Secret   bool   `json:"secret"`
}

type composePlan struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Pods        []struct {
		Service string   `json:"service"`
		Notes   []string `json:"notes"`
		Spec    struct {
			Name    string   `json:"name"`
			Image   string   `json:"image"`
			Aliases []string `json:"aliases"`
		} `json:"spec"`
		DependsOn []struct {
			Pod       string `json:"pod"`
			Condition string `json:"condition"`
		} `json:"dependsOn"`
	} `json:"pods"`
	Endpoints []composeEndpoint `json:"endpoints"`
	Variables []composeVariable `json:"variables"`
	Warnings  []string          `json:"warnings"`
}

var relPathRe = regexp.MustCompile(`(?:^|[\s"'\[,-])(\.{1,2}/[^\s:"',\]]+)`)

// composeFiles collects the local files a compose file refers to (its .env,
// env_files, secret and config files, bind-mounted files), so they can be
// sent along. Directories are not sent: they become empty volumes.
func composeFiles(text, dir string) (map[string]string, string, error) {
	files := map[string]string{}
	var dotenv string
	if b, err := os.ReadFile(filepath.Join(dir, ".env")); err == nil {
		dotenv = string(b)
	}
	cands := map[string]bool{}
	for _, m := range relPathRe.FindAllStringSubmatch(text, -1) {
		cands[m[1]] = true
	}
	// env_file and file: entries may be written without ./
	var doc map[string]any
	_ = yaml.Unmarshal([]byte(text), &doc)
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, vv := range t {
				walk(k, vv)
			}
		case []any:
			for _, vv := range t {
				walk(key, vv)
			}
		case string:
			if key == "env_file" || key == "file" || key == "path" {
				cands[t] = true
			}
		}
	}
	walk("", doc)
	total := 0
	for rel := range cands {
		clean := filepath.Clean(rel)
		if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
			continue
		}
		p := filepath.Join(dir, clean)
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if st.Size() > 1<<20 {
			return nil, "", fmt.Errorf("%s is larger than 1 MB; put it in a volume after deploying", rel)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, "", err
		}
		total += len(b)
		files[filepath.ToSlash(clean)] = string(b)
	}
	if total > 4<<20 {
		return nil, "", errors.New("the files the compose file refers to add up to more than 4 MB")
	}
	return files, dotenv, nil
}

func composeCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "compose", Short: "Run a Docker Compose file: each service becomes a pod in a project"}
	var file, project, env, node string
	var vars []string
	var removeMissing bool
	load := func() (map[string]any, error) {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		dir := filepath.Dir(file)
		files, dotenv, err := composeFiles(string(b), dir)
		if err != nil {
			return nil, err
		}
		if project == "" {
			var doc struct {
				Name string `yaml:"name"`
			}
			_ = yaml.Unmarshal(b, &doc)
			project = doc.Name
			if project == "" {
				abs, _ := filepath.Abs(dir)
				project = filepath.Base(abs)
			}
			project = strings.ToLower(regexp.MustCompile(`[^a-zA-Z0-9-]+`).ReplaceAllString(project, "-"))
		}
		kv, err := parseKV(vars)
		if err != nil {
			return nil, err
		}
		return map[string]any{"project": project, "environment": env, "compose": string(b), "dotenv": dotenv, "files": files,
			"variables": kv, "removeMissing": removeMissing, "node": node}, nil
	}
	printPlan := printComposePlan
	askVariables := func(body map[string]any, p composePlan) bool {
		missing := []composeVariable{}
		for _, v := range p.Variables {
			if v.Required && !v.Set {
				missing = append(missing, v)
			}
		}
		if len(missing) == 0 || !isTerminal() {
			return false
		}
		in := bufio.NewReader(os.Stdin)
		kv := body["variables"].(map[string]string)
		for _, v := range missing {
			hint := ""
			if v.Secret {
				hint = " (empty: generate a random one)"
			}
			fmt.Fprintf(os.Stderr, "%s%s: ", v.Name, hint)
			s, _ := in.ReadString('\n')
			s = strings.TrimSpace(s)
			if s == "" && v.Secret {
				s = randomSecret()
			}
			kv[v.Name] = s
		}
		return true
	}
	preview := func(cmd *cobra.Command) (map[string]any, composePlan, error) {
		body, err := load()
		if err != nil {
			return nil, composePlan{}, err
		}
		c, err := client()
		if err != nil {
			return nil, composePlan{}, err
		}
		for attempt := 0; attempt < 2; attempt++ {
			var res struct {
				Plan    composePlan `json:"plan"`
				Changes []struct {
					Pod, Service, Action string
				} `json:"changes"`
			}
			err = c.Do(cmd.Context(), "POST", "/stacks/preview", body, &res)
			var ae *APIError
			if errors.As(err, &ae) && ae.Code == "needs_variables" && attempt == 0 {
				var p composePlan
				_ = jsonUnmarshal(ae.Details, &p)
				if askVariables(body, p) {
					continue
				}
			}
			if err != nil {
				return nil, composePlan{}, err
			}
			if attempt == 0 && askVariables(body, res.Plan) {
				continue
			}
			return body, res.Plan, nil
		}
		return nil, composePlan{}, errors.New("variables are still missing")
	}
	flags := func(c *cobra.Command) {
		c.Flags().StringVarP(&file, "file", "f", "compose.yaml", "compose file")
		c.Flags().StringVarP(&project, "project", "p", "", "project (default: the file's name: or its folder)")
		c.Flags().StringVar(&env, "env-name", "", "project environment (default production)")
		c.Flags().StringArrayVar(&vars, "var", nil, "set a ${VARIABLE}: KEY=VALUE (repeatable)")
		c.Flags().StringVar(&node, "node", "", "server for new pods (default: automatic)")
	}
	pre := &cobra.Command{
		Use: "preview", Short: "Show what a compose file becomes, without changing anything",
		RunE: func(cmd *cobra.Command, args []string) error {
			_, p, err := preview(cmd)
			if err != nil {
				return err
			}
			return output(p, func() { printPlan(p) })
		},
	}
	flags(pre)
	up := &cobra.Command{
		Use:   "up",
		Short: "Create or update the pods of a compose file",
		Example: `  cloudify compose up                                 # compose.yaml in this folder
  cloudify compose up -f immich/docker-compose.yml -p photos
  cloudify compose up --env-name staging --var DB_PASSWORD=...`,
		RunE: func(cmd *cobra.Command, args []string) error {
			body, p, err := preview(cmd)
			if err != nil {
				return err
			}
			printPlan(p)
			if !confirm("\nApply this?") {
				return fmt.Errorf("aborted (use --yes to apply without asking)")
			}
			c, _ := client()
			var res struct {
				Created   []string `json:"created"`
				Updated   []string `json:"updated"`
				Restarted []string `json:"restarted"`
				Removed   []string `json:"removed"`
			}
			if err := c.Do(cmd.Context(), "POST", "/stacks", body, &res); err != nil {
				return err
			}
			fmt.Printf("\nCreated %d, updated %d (%d restart), removed %d. Pods start in dependency order.\n",
				len(res.Created), len(res.Updated), len(res.Restarted), len(res.Removed))
			fmt.Printf("Follow with: cloudify compose show %s\n", body["project"])
			return nil
		},
	}
	flags(up)
	up.Flags().BoolVar(&removeMissing, "remove-missing", false, "delete pods of services that are no longer in the file")
	cmd.AddCommand(pre, up)

	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List compose stacks",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Stacks []struct {
					ID, Project, Environment, State, Message string
					Pods                                     []struct{ Phase string } `json:"pods"`
				} `json:"stacks"`
			}
			if err := c.Do(cmd.Context(), "GET", "/stacks", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("PROJECT", "ENVIRONMENT", "STATE", "PODS RUNNING")
				for _, s := range res.Stacks {
					run := 0
					for _, p := range s.Pods {
						if p.Phase == "running" {
							run++
						}
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%d/%d\n", s.Project, s.Environment, s.State, run, len(s.Pods))
				}
				w.Flush()
			})
		},
	})
	var showEnv string
	show := &cobra.Command{
		Use: "show <project>", Short: "Show a stack's services and how they are doing", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			e := showEnv
			if e == "" {
				e = "production"
			}
			var res struct {
				Stack struct {
					State, Message string
					Warnings       []string
					Pods           []struct {
						Service, Pod, Phase, Health, Waiting string
					} `json:"pods"`
				} `json:"stack"`
			}
			if err := c.Do(cmd.Context(), "GET", "/stacks/"+args[0]+"."+e, nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				fmt.Printf("%s (%s): %s %s\n", args[0], e, res.Stack.State, res.Stack.Message)
				w := table("  SERVICE", "POD", "STATUS", "HEALTH", "WAITING FOR")
				for _, p := range res.Stack.Pods {
					fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\n", p.Service, p.Pod, p.Phase, p.Health, p.Waiting)
				}
				w.Flush()
			})
		},
	}
	show.Flags().StringVar(&showEnv, "env-name", "", "environment (default production)")
	cmd.AddCommand(show)
	var downEnv string
	var deletePods bool
	down := &cobra.Command{
		Use: "down <project>", Short: "Remove a stack (and with --delete-pods its pods and data)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			e := downEnv
			if e == "" {
				e = "production"
			}
			q := ""
			if deletePods {
				if !confirm(fmt.Sprintf("Delete the pods of %s (%s) and ALL their data?", args[0], e)) {
					return fmt.Errorf("aborted (use --yes to confirm non-interactively)")
				}
				q = "?pods=delete"
			}
			return c.Do(cmd.Context(), "DELETE", "/stacks/"+args[0]+"."+e+q, nil, nil)
		},
	}
	down.Flags().StringVar(&downEnv, "env-name", "", "environment (default production)")
	down.Flags().BoolVar(&deletePods, "delete-pods", false, "also delete the pods and their data")
	cmd.AddCommand(down)
	return cmd
}

func isTerminal() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

// randomSecret returns a random 24-character password.
func randomSecret() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// printComposePlan shows what applying a compose file does.
func printComposePlan(p composePlan) {
	fmt.Printf("Project %s, environment %s:\n", p.Project, p.Environment)
	w := table("  SERVICE", "POD", "IMAGE", "WAITS FOR")
	for _, pp := range p.Pods {
		var deps []string
		for _, d := range pp.DependsOn {
			deps = append(deps, d.Pod+" ("+d.Condition+")")
		}
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", pp.Service, pp.Spec.Name, truncate(pp.Spec.Image, 50), strings.Join(deps, ", "))
	}
	w.Flush()
	for _, pp := range p.Pods {
		for _, n := range pp.Notes {
			fmt.Printf("  · %s: %s\n", pp.Service, n)
		}
	}
	for _, wmsg := range p.Warnings {
		fmt.Printf("  ! %s\n", wmsg)
	}
	if len(p.Endpoints) > 0 {
		fmt.Println("\nPublished ports (expose them with cloudify endpoints add):")
		for _, e := range p.Endpoints {
			fmt.Printf("  %s port %d (%s)  e.g. cloudify endpoints add <host> --pod %s --port %d --kind %s\n", e.Service, e.Port, e.Kind, e.Pod, e.Port, e.Kind)
		}
	}
}
