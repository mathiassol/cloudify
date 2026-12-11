package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type ssoProvider struct {
	ID             string              `json:"id"`
	Name           string              `json:"name"`
	Kind           string              `json:"kind"`
	Issuer         string              `json:"issuer"`
	ClientID       string              `json:"clientId"`
	Scopes         []string            `json:"scopes"`
	GroupsClaim    string              `json:"groupsClaim"`
	AllowedDomains []string            `json:"allowedDomains"`
	AllowedGroups  []string            `json:"allowedGroups"`
	AutoCreate     bool                `json:"autoCreate"`
	RoleMap        map[string][]string `json:"roleMap"`
	Enabled        bool                `json:"enabled"`
	CallbackURL    string              `json:"callbackUrl"`
}

// Well-known providers: `cloudify sso set google --client-id … --client-secret …`.
var ssoPresets = map[string]struct{ name, kind, issuer string }{
	"google":    {"Google", "oidc", "https://accounts.google.com"},
	"github":    {"GitHub", "github", "https://github.com"},
	"microsoft": {"Microsoft", "oidc", "https://login.microsoftonline.com/common/v2.0"},
}

func ssoCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "sso", Short: "Single sign-on: let people sign in with Google, GitHub, Microsoft, Authentik, Keycloak or any OpenID Connect provider"}
	list := func(cmd *cobra.Command) ([]ssoProvider, string, error) {
		c, err := client()
		if err != nil {
			return nil, "", err
		}
		var res struct {
			Providers    []ssoProvider `json:"providers"`
			CallbackBase string        `json:"callbackBase"`
		}
		err = c.Do(cmd.Context(), "GET", "/auth/sso/providers", nil, &res)
		return res.Providers, res.CallbackBase, err
	}
	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List sign-in providers",
		RunE: func(cmd *cobra.Command, args []string) error {
			ps, base, err := list(cmd)
			if err != nil {
				return err
			}
			return output(ps, func() {
				if len(ps) == 0 {
					fmt.Println("No sign-in providers yet. Add one with: cloudify sso set google --client-id … --client-secret …")
					fmt.Printf("At the provider, use the redirect URL %s<id>/callback\n", base)
					return
				}
				w := table("ID", "NAME", "KIND", "ISSUER", "NEW ACCOUNTS", "STATUS")
				for _, p := range ps {
					status, auto := "on", "linked only"
					if !p.Enabled {
						status = "off"
					}
					if p.AutoCreate {
						auto = "created"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", p.ID, p.Name, p.Kind, p.Issuer, auto, status)
				}
				w.Flush()
				for _, p := range ps {
					fmt.Printf("%s redirect URL: %s\n", p.ID, p.CallbackURL)
				}
			})
		},
	})
	var name, kind, issuer, clientID, secret, groupsClaim string
	var scopes, domains, groups, roleMap []string
	var autoCreate, disabled, secretStdin bool
	set := &cobra.Command{
		Use:   "set <id>",
		Short: "Add or change a sign-in provider",
		Long: `Add or change a sign-in provider. Register Cloudify at the provider first, with the
redirect URL https://<your console>/api/v1/auth/sso/<id>/callback.

The ids google, github and microsoft fill in the provider's address. For Authentik,
Keycloak or any other OpenID Connect provider, give --issuer.

People sign in to accounts they linked on their account page. With --auto-create,
anyone the provider lets through gets an account; limit that with --domain or --group.
--role maps a provider group to a Cloudify role at every sign-in ('*' means everyone).`,
		Example: `  cloudify sso set google --client-id 123.apps.googleusercontent.com --client-secret-stdin --auto-create --domain example.com
  cloudify sso set keycloak --issuer https://id.example.com/realms/main --client-id cloudify --client-secret … --scope groups --role admins=admin --role '*=viewer'
  cloudify sso set github --client-id Iv1.abc --client-secret … --auto-create --group my-org --role my-org/platform=admin`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			id := args[0]
			body := map[string]any{"name": name, "kind": kind, "issuer": issuer, "clientId": clientID, "scopes": scopes, "groupsClaim": groupsClaim,
				"allowedDomains": domains, "allowedGroups": groups, "autoCreate": autoCreate, "enabled": !disabled}
			if pr, ok := ssoPresets[id]; ok {
				if name == "" {
					body["name"] = pr.name
				}
				if kind == "" {
					body["kind"] = pr.kind
				}
				if issuer == "" {
					body["issuer"] = pr.issuer
				}
			}
			if body["kind"] == "" {
				body["kind"] = "oidc"
			}
			if secretStdin {
				if term.IsTerminal(int(os.Stdin.Fd())) {
					fmt.Fprint(os.Stderr, "Client secret: ")
					b, err := term.ReadPassword(int(os.Stdin.Fd()))
					fmt.Fprintln(os.Stderr)
					if err != nil {
						return err
					}
					secret = string(b)
				} else {
					b, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
					if err != nil {
						return err
					}
					secret = strings.TrimSpace(string(b))
				}
			}
			body["clientSecret"] = secret
			rm := map[string][]string{}
			var roleIDs map[string]string // name or id -> id
			for _, kv := range roleMap {
				g, r, ok := strings.Cut(kv, "=")
				if !ok || g == "" || r == "" {
					return fmt.Errorf("--role takes GROUP=ROLE, got %q", kv)
				}
				if roleIDs == nil {
					if roleIDs, err = roleIndex(cmd.Context(), c); err != nil {
						return err
					}
				}
				for _, name := range strings.Split(r, ",") {
					id, ok := roleIDs[strings.ToLower(strings.TrimSpace(name))]
					if !ok {
						return fmt.Errorf("--role %s: no role named %q (see cloudify roles ls)", kv, name)
					}
					rm[g] = append(rm[g], id)
				}
			}
			body["roleMap"] = rm
			var res struct {
				Provider ssoProvider `json:"provider"`
			}
			if err := c.Do(cmd.Context(), "PUT", "/auth/sso/providers/"+url.PathEscape(id), body, &res); err != nil {
				return err
			}
			return output(res, func() {
				fmt.Printf("Saved %s. People sign in at the console's sign-in page.\nRedirect URL to register at the provider: %s\n", res.Provider.Name, res.Provider.CallbackURL)
			})
		},
	}
	f := set.Flags()
	f.StringVar(&name, "name", "", "button label (default: the provider's name)")
	f.StringVar(&kind, "kind", "", "oidc | github (default oidc)")
	f.StringVar(&issuer, "issuer", "", "OpenID Connect issuer URL (or a GitHub Enterprise address)")
	f.StringVar(&clientID, "client-id", "", "client id from the provider")
	f.StringVar(&secret, "client-secret", "", "client secret from the provider (kept when omitted)")
	f.BoolVar(&secretStdin, "client-secret-stdin", false, "read the client secret from stdin")
	f.StringSliceVar(&scopes, "scope", nil, "extra scopes, e.g. groups")
	f.StringVar(&groupsClaim, "groups-claim", "", "ID token claim with the groups (default groups)")
	f.StringSliceVar(&domains, "domain", nil, "only verified emails at these domains may sign in")
	f.StringSliceVar(&groups, "group", nil, "only members of these groups may sign in (GitHub: org or org/team)")
	f.StringArrayVar(&roleMap, "role", nil, "GROUP=ROLE: give a role to a group's members ('*' = everyone); repeatable")
	f.BoolVar(&autoCreate, "auto-create", false, "make accounts on first sign-in")
	f.BoolVar(&disabled, "disabled", false, "save it switched off")
	cmd.AddCommand(set)
	cmd.AddCommand(&cobra.Command{
		Use: "rm <id>", Short: "Remove a sign-in provider (linked accounts keep their other sign-ins)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "DELETE", "/auth/sso/providers/"+url.PathEscape(args[0]), nil, nil)
		},
	})
	return cmd
}

// roleIndex maps role names and ids (lower case) to ids: the server stores
// ids, people type names.
func roleIndex(ctx context.Context, c *Client) (map[string]string, error) {
	var res struct {
		Roles []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"roles"`
	}
	if err := c.Do(ctx, "GET", "/roles", nil, &res); err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, r := range res.Roles {
		m[strings.ToLower(r.Name)] = r.ID
		m[strings.ToLower(r.ID)] = r.ID
	}
	return m, nil
}
