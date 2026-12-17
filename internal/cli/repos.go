package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type repoView struct {
	ID          string            `json:"id"`
	URL         string            `json:"url"`
	Branch      string            `json:"branch"`
	Environment string            `json:"environment"`
	Auth        string            `json:"auth"`
	PublicKey   string            `json:"publicKey"`
	Kind        string            `json:"kind"`
	Path        string            `json:"path"`
	Context     string            `json:"context"`
	Port        int               `json:"port"`
	HealthPath  string            `json:"healthPath"`
	Env         map[string]string `json:"env"`
	Node        string            `json:"node"`
	AutoDeploy  bool              `json:"autoDeploy"`
	Previews    bool              `json:"previews"`
	PreviewHost string            `json:"previewHost"`
	Account     string            `json:"account"`
	Remote      string            `json:"remote"`
	Last        *struct {
		ID     string    `json:"id"`
		State  string    `json:"state"`
		Commit string    `json:"commit"`
		At     time.Time `json:"at"`
	} `json:"last"`
}

type deployView struct {
	ID         string            `json:"id"`
	Repo       string            `json:"repo"`
	Branch     string            `json:"branch"`
	Commit     string            `json:"commit"`
	Message    string            `json:"message"`
	Author     string            `json:"author"`
	Kind       string            `json:"kind"`
	Trigger    string            `json:"trigger"`
	State      string            `json:"state"`
	Step       string            `json:"step"`
	Images     map[string]string `json:"images"`
	Error      string            `json:"error"`
	CreatedAt  time.Time         `json:"createdAt"`
	FinishedAt time.Time         `json:"finishedAt"`
}

func shortCommit(c string) string {
	if len(c) > 8 {
		return c[:8]
	}
	return c
}

// followLog prints a deploy's log until it finishes; it returns the final state.
func followLog(ctx context.Context, repo, deploy string) (string, error) {
	c, err := client()
	if err != nil {
		return "", err
	}
	offset := "0"
	for {
		resp, err := c.Raw(ctx, "GET", "/repos/"+url.PathEscape(repo)+"/deploys/"+url.PathEscape(deploy)+"/log?offset="+offset, nil)
		if err != nil {
			return "", err
		}
		_, _ = io.Copy(os.Stdout, resp.Body)
		resp.Body.Close()
		if o := resp.Header.Get("X-Log-Offset"); o != "" {
			offset = o
		}
		if resp.Header.Get("X-Done") == "true" {
			return resp.Header.Get("X-State"), nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func reposCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "repos", Aliases: []string{"repo", "git"}, Short: "Deploy apps from Git repositories (Dockerfile, compose file, or detected)"}

	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List connected repositories",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Repos []repoView `json:"repos"`
			}
			if err := c.Do(cmd.Context(), "GET", "/repos", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if len(res.Repos) == 0 {
					fmt.Println("No repositories. Connect one with: cloudify repos add <name> <url>")
					return
				}
				w := table("NAME", "REPOSITORY", "BRANCH", "BUILD", "LAST DEPLOY")
				for _, r := range res.Repos {
					last := "-"
					if r.Last != nil {
						last = r.Last.State + " " + ago(r.Last.At) + " ago"
						if r.Last.Commit != "" {
							last += " (" + shortCommit(r.Last.Commit) + ")"
						}
					}
					br := r.Branch
					if br == "" {
						br = "(default)"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.ID, truncate(r.URL, 50), br, r.Kind, last)
				}
				w.Flush()
			})
		},
	})

	var in struct {
		branch, auth, user, kind, path, context, health, node, env string
		port, memory                                               int
		vars, buildArgs                                            []string
		noDeploy, follow                                           bool
		autoDeploy, previews, prune                                bool
		previewHost, account, remote                               string
	}
	add := &cobra.Command{
		Use:   "add [name] [repository-url]",
		Short: "Connect a Git repository and deploy it",
		Args:  cobra.RangeArgs(0, 2),
		Long: `Connects a repository and deploys its newest commit. Cloudify builds it from a Dockerfile,
from a compose file (services with build: are built), or detects the language when there is
neither (Railpack). The app runs as a project named <name>.

From a connected account (cloudify repos accounts): --account and --repo pick the repository;
the account clones it and sets up its webhook, so pushes deploy without copying anything.
The name defaults to the repository's.

Private repositories without an account: --auth token reads an access token from the prompt
or stdin; --auth ssh generates a deploy key to add to the repository (read-only is enough).

GitOps: --kind config applies a project file (cloudify.yaml, or --path) on every push
instead of building, with your permissions at that time. --prune also deletes what the
file leaves out.`,
		Example: `  cloudify repos add web https://github.com/me/web --port 3000
  cloudify repos add --account 3fz8k2m1qa --repo me/web --port 3000 --auto-deploy --previews
  cloudify repos add shop https://gitlab.com/me/shop --auth token --user oauth2 --env-var NODE_ENV=production
  cloudify repos add stack git@github.com:me/stack.git --auth ssh --kind compose
  cloudify repos add shop-config https://github.com/me/infra --kind config --path shop.cloudify.yaml --auto-deploy`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			env, err := kvList(in.vars)
			if err != nil {
				return err
			}
			bargs, err := kvList(in.buildArgs)
			if err != nil {
				return err
			}
			deploy := !in.noDeploy
			body := map[string]any{"branch": in.branch, "auth": in.auth, "username": in.user,
				"kind": in.kind, "path": in.path, "context": in.context, "port": in.port, "healthPath": in.health, "env": env,
				"buildArgs": bargs, "node": in.node, "environment": in.env, "memoryMB": in.memory, "deploy": deploy,
				"autoDeploy": in.autoDeploy, "previews": in.previews, "previewHost": in.previewHost, "prune": in.prune}
			if in.account != "" {
				if in.remote == "" || len(args) > 1 {
					return fmt.Errorf("with --account, name the repository with --repo owner/name (and optionally the app's name)")
				}
				id, err := resolveAccount(cmd.Context(), c, in.account)
				if err != nil {
					return err
				}
				name := nameFromRemote(in.remote)
				if len(args) == 1 {
					name = args[0]
				}
				body["id"], body["account"], body["remote"], body["auth"] = name, id, in.remote, "account"
			} else {
				if len(args) != 2 {
					return fmt.Errorf("give a name and the repository's address, or --account and --repo")
				}
				secret := ""
				if in.auth == "token" {
					if secret, err = readSecretInput("Access token: "); err != nil {
						return err
					}
				}
				body["id"], body["url"], body["secret"] = args[0], args[1], secret
			}
			var res struct {
				Repo     repoView    `json:"repo"`
				Deploy   *deployView `json:"deploy"`
				HookNote string      `json:"hookNote"`
			}
			if err := c.Do(cmd.Context(), "POST", "/repos", body, &res); err != nil {
				return err
			}
			if flagJSON {
				return output(res, func() {})
			}
			fmt.Printf("Connected %s.\n", res.Repo.ID)
			switch {
			case res.Repo.Account != "" && res.HookNote != "":
				fmt.Println("Webhook: " + res.HookNote)
			case res.Repo.Account != "":
				fmt.Println("Pushes and pull requests reach Cloudify through the account; nothing to set up on the Git host.")
			case in.autoDeploy || in.previews:
				printHook(cmd.Context(), res.Repo.ID)
			}
			if res.Repo.PublicKey != "" {
				fmt.Printf("\nAdd this deploy key to the repository (read access is enough), then run: cloudify repos deploy %s\n\n  %s\n", res.Repo.ID, res.Repo.PublicKey)
				return nil
			}
			if res.Deploy == nil {
				fmt.Printf("Deploy it with: cloudify repos deploy %s\n", res.Repo.ID)
				return nil
			}
			if !in.follow {
				fmt.Printf("Deploying. Follow with: cloudify repos logs %s --follow\n", res.Repo.ID)
				return nil
			}
			return finishFollow(cmd.Context(), res.Repo.ID, res.Deploy.ID)
		},
	}
	f := add.Flags()
	f.StringVar(&in.branch, "branch", "", "branch to deploy (default: the repository's default branch)")
	f.StringVar(&in.auth, "auth", "none", "none | token | ssh")
	f.StringVar(&in.user, "user", "", "username for token auth (GitLab: oauth2 or the token's name)")
	f.StringVar(&in.kind, "kind", "auto", "auto | dockerfile | compose | railpack | config (a project file: GitOps)")
	f.BoolVar(&in.prune, "prune", false, "config: delete the project's pods and endpoints the file leaves out")
	f.StringVar(&in.path, "path", "", "Dockerfile or compose file in the repository")
	f.StringVar(&in.context, "context", "", "folder to build (default: the repository root)")
	f.IntVar(&in.port, "port", 0, "port the app listens on (single-image apps)")
	f.StringVar(&in.health, "health-path", "", "HTTP path for the health check (default: a TCP check on --port)")
	f.StringArrayVar(&in.vars, "env-var", nil, "environment variable KEY=VALUE (also fills ${VARIABLES} in a compose file; repeatable)")
	f.StringArrayVar(&in.buildArgs, "build-arg", nil, "build argument KEY=VALUE (repeatable)")
	f.StringVar(&in.node, "node", "", "server that builds and runs it (default: the one you are connected to)")
	f.StringVar(&in.env, "env-name", "", "project environment (default production)")
	f.IntVar(&in.memory, "memory", 0, "memory limit in MB (single-image apps)")
	f.BoolVar(&in.noDeploy, "no-deploy", false, "connect without deploying")
	f.BoolVar(&in.follow, "follow", false, "stream the build log until it finishes")
	f.BoolVar(&in.autoDeploy, "auto-deploy", false, "deploy on every push to the branch (add the webhook it prints to the repository)")
	f.BoolVar(&in.previews, "previews", false, "give every pull request its own temporary environment pr-<n>")
	f.StringVar(&in.previewHost, "preview-host", "", "address for previews, with {n} for the pull request number, e.g. pr-{n}.app.example.com")
	f.StringVar(&in.account, "account", "", "add from a connected account (id or login; see cloudify repos accounts ls)")
	f.StringVar(&in.remote, "repo", "", "with --account: the repository as owner/name")
	cmd.AddCommand(add)
	cmd.AddCommand(repoAccountsCmd(), approveCmd())

	var branch string
	var follow bool
	dep := &cobra.Command{
		Use: "deploy <name>", Short: "Deploy the newest commit now", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Deploy deployView `json:"deploy"`
			}
			if err := c.Do(cmd.Context(), "POST", "/repos/"+url.PathEscape(args[0])+"/deploy", map[string]string{"branch": branch}, &res); err != nil {
				return err
			}
			if !follow {
				fmt.Printf("Queued deploy %s. Follow with: cloudify repos logs %s --follow\n", res.Deploy.ID, args[0])
				return nil
			}
			return finishFollow(cmd.Context(), args[0], res.Deploy.ID)
		},
	}
	dep.Flags().StringVar(&branch, "branch", "", "deploy another branch this time")
	dep.Flags().BoolVarP(&follow, "follow", "f", false, "stream the build log until it finishes")
	cmd.AddCommand(dep)

	cmd.AddCommand(&cobra.Command{
		Use: "deploys <name>", Aliases: []string{"history"}, Short: "List a repository's deploys", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Deploys []deployView `json:"deploys"`
			}
			if err := c.Do(cmd.Context(), "GET", "/repos/"+url.PathEscape(args[0])+"/deploys", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("DEPLOY", "WHEN", "STATE", "COMMIT", "MESSAGE", "TRIGGER")
				waiting := ""
				for _, d := range res.Deploys {
					state := d.State
					if d.Step != "" && !strings.Contains("live failed cancelled superseded", d.State) {
						state += ": " + d.Step
					}
					if d.State == "awaiting-approval" && waiting == "" {
						waiting = d.ID
					}
					fmt.Fprintf(w, "%s\t%s ago\t%s\t%s\t%s\t%s\n", d.ID, ago(d.CreatedAt), truncate(state, 30), shortCommit(d.Commit), truncate(d.Message, 40), d.Trigger)
				}
				w.Flush()
				if waiting != "" {
					fmt.Printf("\nA pull request from a fork awaits approval. Look at its commit, then: cloudify repos approve %s %s\n", args[0], waiting)
				}
			})
		},
	})

	var lfollow bool
	logs := &cobra.Command{
		Use: "logs <name> [deploy]", Short: "Show a deploy's build log (default: the newest)", Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			id := ""
			if len(args) == 2 {
				id = args[1]
			} else {
				var res struct {
					Repo repoView `json:"repo"`
				}
				if err := c.Do(cmd.Context(), "GET", "/repos/"+url.PathEscape(args[0]), nil, &res); err != nil {
					return err
				}
				if res.Repo.Last == nil {
					return fmt.Errorf("no deploys yet")
				}
				id = res.Repo.Last.ID
			}
			if lfollow {
				return finishFollow(cmd.Context(), args[0], id)
			}
			resp, err := c.Raw(cmd.Context(), "GET", "/repos/"+url.PathEscape(args[0])+"/deploys/"+url.PathEscape(id)+"/log", nil)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			_, err = io.Copy(os.Stdout, resp.Body)
			return err
		},
	}
	logs.Flags().BoolVarP(&lfollow, "follow", "f", false, "keep streaming until the deploy finishes")
	cmd.AddCommand(logs)

	var rfollow bool
	rb := &cobra.Command{
		Use: "rollback <name> <deploy>", Short: "Run an earlier deploy's build again (no rebuild; the last 5 good deploys are kept)", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Deploy deployView `json:"deploy"`
			}
			if err := c.Do(cmd.Context(), "POST", "/repos/"+url.PathEscape(args[0])+"/deploys/"+url.PathEscape(args[1])+"/rollback", nil, &res); err != nil {
				return err
			}
			if !rfollow {
				fmt.Printf("Rolling back (deploy %s). Follow with: cloudify repos logs %s --follow\n", res.Deploy.ID, args[0])
				return nil
			}
			return finishFollow(cmd.Context(), args[0], res.Deploy.ID)
		},
	}
	rb.Flags().BoolVarP(&rfollow, "follow", "f", false, "stream the log until it finishes")
	cmd.AddCommand(rb)

	cmd.AddCommand(&cobra.Command{
		Use: "cancel <name> <deploy>", Short: "Stop a queued or running deploy", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "POST", "/repos/"+url.PathEscape(args[0])+"/deploys/"+url.PathEscape(args[1])+"/cancel", nil, nil)
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use: "show <name>", Short: "Show a repository's settings", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Repo repoView `json:"repo"`
			}
			if err := c.Do(cmd.Context(), "GET", "/repos/"+url.PathEscape(args[0]), nil, &res); err != nil {
				return err
			}
			r := res.Repo
			return output(r, func() {
				fmt.Printf("%s: %s", r.ID, r.URL)
				if r.Branch != "" {
					fmt.Printf(" (%s)", r.Branch)
				}
				fmt.Printf("\nBuild: %s", r.Kind)
				if r.Path != "" {
					fmt.Printf(", %s", r.Path)
				}
				if r.Context != "" {
					fmt.Printf(", folder %s", r.Context)
				}
				fmt.Printf("\nProject: %s (%s)\n", r.ID, r.Environment)
				if r.Port > 0 {
					fmt.Printf("Port: %d\n", r.Port)
				}
				if r.PublicKey != "" {
					fmt.Printf("Deploy key: %s\n", r.PublicKey)
				}
				if r.Account != "" {
					fmt.Printf("From account %s: %s\n", r.Account, r.Remote)
				}
			})
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use: "hook <name>", Short: "Show the webhook for push to deploy and previews", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			printHook(cmd.Context(), args[0])
			return nil
		},
	})

	var set struct {
		autoDeploy, previews     string
		previewHost, statusToken string
		branch, port, health     string
	}
	setCmd := &cobra.Command{
		Use: "set <name>", Short: "Change a repository's settings", Args: cobra.ExactArgs(1),
		Example: "  cloudify repos set web --auto-deploy on\n  cloudify repos set web --previews on --preview-host \"pr-{n}.web.example.com\"\n  cloudify repos set web --status-token TOKEN   # report commit statuses (deploy-key repositories)",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var cur struct {
				Repo map[string]any `json:"repo"`
			}
			if err := c.Do(cmd.Context(), "GET", "/repos/"+url.PathEscape(args[0]), nil, &cur); err != nil {
				return err
			}
			r := cur.Repo
			for _, k := range []string{"sealed", "hookSealed", "statusSealed", "hasSecret", "hasStatusToken", "last", "publicKey", "hostKey", "createdAt", "updatedAt", "createdBy", "provider"} {
				delete(r, k)
			}
			onoff := func(v string) (bool, error) {
				switch strings.ToLower(v) {
				case "on", "true", "yes":
					return true, nil
				case "off", "false", "no":
					return false, nil
				}
				return false, fmt.Errorf("use on or off, not %q", v)
			}
			if cmd.Flags().Changed("auto-deploy") {
				if r["autoDeploy"], err = onoff(set.autoDeploy); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed("previews") {
				if r["previews"], err = onoff(set.previews); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed("preview-host") {
				r["previewHost"] = set.previewHost
			}
			if cmd.Flags().Changed("branch") {
				r["branch"] = set.branch
			}
			if cmd.Flags().Changed("health-path") {
				r["healthPath"] = set.health
			}
			if cmd.Flags().Changed("port") {
				n, err := strconv.Atoi(set.port)
				if err != nil {
					return fmt.Errorf("--port: %v", err)
				}
				r["port"] = n
			}
			if cmd.Flags().Changed("status-token") {
				r["statusToken"] = set.statusToken
			}
			var res struct {
				Repo repoView `json:"repo"`
			}
			if err := c.Do(cmd.Context(), "PATCH", "/repos/"+url.PathEscape(args[0]), r, &res); err != nil {
				return err
			}
			fmt.Printf("Saved %s.\n", res.Repo.ID)
			if (cmd.Flags().Changed("auto-deploy") && res.Repo.AutoDeploy) || (cmd.Flags().Changed("previews") && res.Repo.Previews) {
				printHook(cmd.Context(), res.Repo.ID)
			}
			return nil
		},
	}
	sf := setCmd.Flags()
	sf.StringVar(&set.autoDeploy, "auto-deploy", "", "on | off: deploy on every push to the branch")
	sf.StringVar(&set.previews, "previews", "", "on | off: an environment per pull request")
	sf.StringVar(&set.previewHost, "preview-host", "", "address for previews with {n}, e.g. pr-{n}.app.example.com")
	sf.StringVar(&set.statusToken, "status-token", "", "API token that may set commit statuses (empty removes it)")
	sf.StringVar(&set.branch, "branch", "", "branch to deploy")
	sf.StringVar(&set.port, "port", "", "port the app listens on")
	sf.StringVar(&set.health, "health-path", "", "HTTP health check path")
	cmd.AddCommand(setCmd)

	var delPods bool
	rm := &cobra.Command{
		Use: "rm <name>", Short: "Disconnect a repository", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			what := "Disconnect " + args[0] + "? Its pods keep running."
			if delPods {
				what = "Disconnect " + args[0] + " and delete its pods and their data?"
			}
			if !confirm(what) {
				return fmt.Errorf("cancelled (use -y to confirm)")
			}
			q := ""
			if delPods {
				q = "?pods=delete"
			}
			return c.Do(cmd.Context(), "DELETE", "/repos/"+url.PathEscape(args[0])+q, nil, nil)
		},
	}
	rm.Flags().BoolVar(&delPods, "delete-pods", false, "also delete the pods it deployed, with their data")
	cmd.AddCommand(rm)
	return cmd
}

// finishFollow streams a deploy and fails when it did not go live.
func finishFollow(ctx context.Context, repo, id string) error {
	state, err := followLog(ctx, repo, id)
	if err != nil {
		return err
	}
	if state != "live" {
		return fmt.Errorf("deploy %s ended %s", id, state)
	}
	return nil
}

func kvList(in []string) (map[string]string, error) {
	out := map[string]string{}
	for _, kv := range in {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("%q: use KEY=VALUE", kv)
		}
		out[k] = v
	}
	return out, nil
}

// printHook shows the webhook a Git host should call.
func printHook(ctx context.Context, repo string) {
	c, err := client()
	if err != nil {
		return
	}
	var res struct {
		Hook struct {
			URL    string `json:"url"`
			Secret string `json:"secret"`
			Note   string `json:"note"`
		} `json:"hook"`
	}
	if err := c.Do(ctx, "GET", "/repos/"+url.PathEscape(repo)+"/hook", nil, &res); err != nil {
		fmt.Fprintln(os.Stderr, "webhook:", err)
		return
	}
	fmt.Printf("\nAdd a webhook to the repository (push events; pull request events for previews):\n  URL:    %s\n  Secret: %s\n  Content type: application/json\n", res.Hook.URL, res.Hook.Secret)
	if res.Hook.Note != "" {
		fmt.Println("  " + res.Hook.Note)
	}
}
