package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
)

type gitAccountView struct {
	ID            string `json:"id"`
	Provider      string `json:"provider"`
	URL           string `json:"url"`
	Login         string `json:"login"`
	Name          string `json:"name"`
	Repos         int    `json:"repos"`
	Hooks         bool   `json:"hooks"`
	HookNote      string `json:"hookNote"`
	InstallURL    string `json:"installUrl"`
	Installations []struct {
		ID      int64  `json:"id"`
		Account string `json:"account"`
	} `json:"installations"`
}

// resolveAccount accepts an account id, or a login when only one account
// has it.
func resolveAccount(ctx context.Context, c *Client, ref string) (string, error) {
	var res struct {
		Accounts []gitAccountView `json:"accounts"`
	}
	if err := c.Do(ctx, "GET", "/git-accounts", nil, &res); err != nil {
		return "", err
	}
	var hits []string
	for _, a := range res.Accounts {
		if a.ID == ref {
			return a.ID, nil
		}
		if strings.EqualFold(a.Login, ref) {
			hits = append(hits, a.ID)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", fmt.Errorf("no account %q (list them with: cloudify repos accounts ls)", ref)
	}
	return "", fmt.Errorf("%d accounts are called %q; use the account id", len(hits), ref)
}

func repoAccountsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "accounts", Aliases: []string{"account"}, Short: "Git host accounts: connect once, then add repositories from their list",
		Long: `A connected account lists its repositories, clones them, sets up their webhooks, reports
commit statuses and posts the preview's address on pull requests. No deploy keys or
webhooks to copy by hand.

GitHub connects through a GitHub App that Cloudify creates for you in the console
(cloudify repos accounts connect-github prints where). GitLab, Gitea and Forgejo use an
access token: GitLab needs the api scope; Gitea and Forgejo need write:repository,
write:issue (for preview comments) and read:user, plus read:organization to list your
organizations' repositories.`,
	}

	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List connected accounts",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Accounts []gitAccountView `json:"accounts"`
				Blocker  string           `json:"blocker"`
			}
			if err := c.Do(cmd.Context(), "GET", "/git-accounts", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if res.Blocker != "" {
					fmt.Println("Accounts cannot be connected yet: " + res.Blocker)
				}
				if len(res.Accounts) == 0 {
					fmt.Println("No accounts. Add one with: cloudify repos accounts add --provider forgejo --url https://git.example.com --token-stdin")
					return
				}
				w := table("ID", "ACCOUNT", "ADDRESS", "REPOS", "WEBHOOKS")
				for _, a := range res.Accounts {
					hooks := "yes"
					if !a.Hooks {
						hooks = "no (no public address)"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\n", a.ID, a.Name, a.URL, a.Repos, hooks)
				}
				w.Flush()
			})
		},
	})

	var add struct {
		provider, url, hookBase string
		tokenStdin              bool
	}
	addCmd := &cobra.Command{
		Use: "add", Short: "Add a GitLab, Gitea or Forgejo account with an access token", Args: cobra.NoArgs,
		Example: `  cloudify repos accounts add --provider gitlab --token-stdin < gitlab-token.txt
  cloudify repos accounts add --provider forgejo --url https://codeberg.org
  cloudify repos accounts add --provider gitea --url http://git.lan:3000 --hook-url http://192.168.1.10:7080`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var token string
			if add.tokenStdin {
				b, err := io.ReadAll(io.LimitReader(os.Stdin, 8192))
				if err != nil {
					return err
				}
				token = strings.TrimSpace(string(b))
			} else if token, err = readSecretInput("Access token: "); err != nil {
				return err
			}
			body := map[string]any{"provider": add.provider, "url": add.url, "token": token, "hookBase": add.hookBase}
			var res struct {
				Account gitAccountView `json:"account"`
			}
			if err := c.Do(cmd.Context(), "POST", "/git-accounts", body, &res); err != nil {
				return err
			}
			return output(res, func() {
				fmt.Printf("Added %s (%s).\nAdd a repository from it: cloudify repos add --account %s --repo owner/name\n", res.Account.Name, res.Account.ID, res.Account.ID)
				if res.Account.HookNote != "" {
					fmt.Println(res.Account.HookNote)
				}
			})
		},
	}
	af := addCmd.Flags()
	af.StringVar(&add.provider, "provider", "", "gitlab | gitea | forgejo")
	af.StringVar(&add.url, "url", "", "the host's address (default for gitlab: https://gitlab.com)")
	af.StringVar(&add.hookBase, "hook-url", "", "the address the Git host reaches Cloudify at for webhooks (default: the console's public address)")
	af.BoolVar(&add.tokenStdin, "token-stdin", false, "read the access token from stdin")
	cmd.AddCommand(addCmd)

	var org, ghes string
	gh := &cobra.Command{
		Use: "connect-github", Short: "Connect GitHub: prints where to open the console (GitHub's app setup needs a browser)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			q := url.Values{"connect": {"github"}}
			if org != "" {
				q.Set("org", org)
			}
			if ghes != "" {
				q.Set("github", ghes)
			}
			fmt.Printf("Open this page and follow GitHub's two steps (create the app, then install it on your repositories):\n\n  %s/repos?%s\n", c.Base, q.Encode())
			return nil
		},
	}
	gh.Flags().StringVar(&org, "org", "", "create the GitHub App in this organization")
	gh.Flags().StringVar(&ghes, "github-url", "", "GitHub Enterprise Server address (default github.com)")
	cmd.AddCommand(gh)

	cmd.AddCommand(&cobra.Command{
		Use: "repos <account>", Short: "List the repositories an account reaches", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			id, err := resolveAccount(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			var res struct {
				Repos []struct {
					FullName      string `json:"fullName"`
					DefaultBranch string `json:"defaultBranch"`
					Private       bool   `json:"private"`
				} `json:"repos"`
			}
			if err := c.Do(cmd.Context(), "GET", "/git-accounts/"+url.PathEscape(id)+"/repos", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("REPOSITORY", "DEFAULT BRANCH", "PRIVATE")
				for _, r := range res.Repos {
					fmt.Fprintf(w, "%s\t%s\t%v\n", r.FullName, r.DefaultBranch, r.Private)
				}
				w.Flush()
			})
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use: "rm <account>", Short: "Remove an account (no repository may use it)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			id, err := resolveAccount(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			if !confirm("Remove account " + args[0] + "?") {
				return fmt.Errorf("cancelled (use -y to confirm)")
			}
			var res struct {
				Note string `json:"note"`
			}
			if err := c.Do(cmd.Context(), "DELETE", "/git-accounts/"+url.PathEscape(id), nil, &res); err != nil {
				return err
			}
			if res.Note != "" {
				fmt.Println(res.Note)
			}
			return nil
		},
	})
	return cmd
}

var repoNameRe = regexp.MustCompile(`[^a-z0-9-]+`)

// nameFromRemote turns owner/My_App into my-app.
func nameFromRemote(slug string) string {
	s := slug
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.Trim(repoNameRe.ReplaceAllString(strings.ToLower(strings.TrimSuffix(s, ".git")), "-"), "-")
	if len(s) > 50 {
		s = s[:50]
	}
	return s
}

// approveCmd builds a fork's pull request after a look at it.
func approveCmd() *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use: "approve [name] <deploy>", Short: "Build a pull request from a fork that awaits approval (that exact commit)", Args: cobra.RangeArgs(1, 2),
		Long: `Pull requests from forks never build by themselves: their code would run with this
repository's settings. Each push to one waits as a deploy in state awaiting-approval;
look at the commit, then approve it. A newer push needs a new approval.`,
		Example: "  cloudify repos deploys web\n  cloudify repos approve web 7k2m9x4q1n",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			repo, id := "", args[len(args)-1]
			if len(args) == 2 {
				repo = args[0]
			} else if repo, err = findDeployRepo(cmd.Context(), c, id); err != nil {
				return err
			}
			var res struct {
				Deploy deployView `json:"deploy"`
			}
			if err := c.Do(cmd.Context(), "POST", "/repos/"+url.PathEscape(repo)+"/deploys/"+url.PathEscape(id)+"/approve", nil, &res); err != nil {
				return err
			}
			if !follow {
				fmt.Printf("Approved %s (commit %s). Follow with: cloudify repos logs %s %s --follow\n", id, shortCommit(res.Deploy.Commit), repo, id)
				return nil
			}
			return finishFollow(cmd.Context(), repo, id)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "stream the build log until it finishes")
	return cmd
}

// findDeployRepo finds which repository a deploy belongs to.
func findDeployRepo(ctx context.Context, c *Client, id string) (string, error) {
	var res struct {
		Repos []repoView `json:"repos"`
	}
	if err := c.Do(ctx, "GET", "/repos", nil, &res); err != nil {
		return "", err
	}
	for _, r := range res.Repos {
		var ds struct {
			Deploys []deployView `json:"deploys"`
		}
		if err := c.Do(ctx, "GET", "/repos/"+url.PathEscape(r.ID)+"/deploys", nil, &ds); err != nil {
			continue
		}
		for _, d := range ds.Deploys {
			if d.ID == id {
				return r.ID, nil
			}
		}
	}
	return "", fmt.Errorf("no deploy %s among the newest deploys of any repository; name the repository: cloudify repos approve <name> %s", id, id)
}
