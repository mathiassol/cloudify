package cli

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type registryView struct {
	Host        string    `json:"host"`
	Username    string    `json:"username"`
	Insecure    bool      `json:"insecure"`
	Description string    `json:"description"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type registryTest struct {
	OK      bool   `json:"ok"`
	Image   string `json:"image"`
	Host    string `json:"host"`
	Digest  string `json:"digest"`
	Login   string `json:"login"`
	Message string `json:"message"`
}

// readSecretInput reads a password or token from the terminal (hidden) or stdin.
func readSecretInput(prompt string) (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 8192))
	return strings.TrimRight(string(b), "\r\n"), err
}

func registriesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "registries", Aliases: []string{"registry", "reg"}, Short: "Logins for private container registries (GHCR, Docker Hub, GitLab, self-hosted)"}
	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List registry logins",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Registries []registryView `json:"registries"`
			}
			if err := c.Do(cmd.Context(), "GET", "/registries", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if len(res.Registries) == 0 {
					fmt.Println("No registry logins. Public images need none; add one with: cloudify registries add ghcr.io --username <user>")
					return
				}
				w := table("REGISTRY", "USERNAME", "PROTOCOL", "DESCRIPTION", "CHANGED")
				for _, g := range res.Registries {
					user, proto := g.Username, "https"
					if user == "" {
						user = "(none)"
					}
					if g.Insecure {
						proto = "http"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", g.Host, user, proto, truncate(g.Description, 40), ago(g.UpdatedAt))
				}
				w.Flush()
			})
		},
	})

	var username, description, testImage string
	var insecure bool
	add := &cobra.Command{
		Use:   "add <registry>",
		Short: "Add or change a registry login (password or token from the prompt or stdin)",
		Args:  cobra.ExactArgs(1),
		Example: `  cloudify registries add ghcr.io --username octocat --test ghcr.io/octocat/app:latest
  echo "$TOKEN" | cloudify registries add registry.gitlab.com --username deploy-bot
  cloudify registries add docker.io --username me      # Docker Hub: use an access token
  cloudify registries add 10.0.0.5:5000 --insecure     # plain-HTTP registry on your network, no login`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			if username == "" && !insecure {
				return fmt.Errorf("--username is required (or --insecure for a plain-HTTP registry without a login)")
			}
			secret := ""
			if username != "" {
				if secret, err = readSecretInput("Password or access token (leave empty to keep the saved one): "); err != nil {
					return err
				}
			}
			body := map[string]any{"host": args[0], "username": username, "secret": secret, "insecure": insecure, "description": description}
			if testImage != "" {
				var t registryTest
				req := map[string]any{"image": testImage, "username": username, "secret": secret, "host": args[0], "insecure": insecure}
				if err := c.Do(cmd.Context(), "POST", "/registries/test", req, &t); err != nil {
					return err
				}
				if !t.OK {
					return fmt.Errorf("not saved: %s", t.Message)
				}
				fmt.Fprintf(os.Stderr, "Login works: %s resolves to %s\n", t.Image, t.Digest)
			}
			var res struct {
				Registry registryView `json:"registry"`
			}
			if err := c.Do(cmd.Context(), "PUT", "/registries", body, &res); err != nil {
				return err
			}
			return output(res, func() {
				if res.Registry.Username == "" {
					fmt.Printf("Saved %s (plain HTTP, no login). Pods pull from it on every server.\n", res.Registry.Host)
					return
				}
				fmt.Printf("Saved the login for %s (user %s). Pods pull from it on every server.\n", res.Registry.Host, res.Registry.Username)
			})
		},
	}
	add.Flags().StringVarP(&username, "username", "u", "", "registry username (for GitHub: your user; for GitLab deploy tokens: the token's username)")
	add.Flags().StringVar(&description, "description", "", "note, e.g. what the token is for")
	add.Flags().StringVar(&testImage, "test", "", "check the login against this image before saving")
	add.Flags().BoolVar(&insecure, "insecure", false, "reach the registry over plain HTTP (only for a registry on your own private network)")
	cmd.AddCommand(add)

	cmd.AddCommand(&cobra.Command{
		Use: "rm <registry>", Short: "Remove a registry login", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			if !confirm(fmt.Sprintf("Remove the login for %s? Pods with private images from it can no longer pull them.", args[0])) {
				return fmt.Errorf("cancelled (use -y to confirm)")
			}
			if err := c.Do(cmd.Context(), "DELETE", "/registries/"+url.PathEscape(args[0]), nil, nil); err != nil {
				return err
			}
			fmt.Printf("Removed the login for %s.\n", args[0])
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use: "test <image>", Short: "Check that an image can be pulled with the saved login (nothing is downloaded)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var t registryTest
			if err := c.Do(cmd.Context(), "POST", "/registries/test", map[string]string{"image": args[0]}, &t); err != nil {
				return err
			}
			if !t.OK && !flagJSON {
				return fmt.Errorf("%s login: %s", t.Login, t.Message)
			}
			return output(t, func() {
				fmt.Printf("OK: %s (%s login) resolves to %s\n", t.Image, t.Login, t.Digest)
			})
		},
	})
	return cmd
}
