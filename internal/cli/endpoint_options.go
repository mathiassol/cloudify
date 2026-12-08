package cli

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// epOpts are the HTTP endpoint options shared by `endpoints add` and
// `endpoints set`.
type epOpts struct {
	path, redirect, user, password string
	headers, allowIPs, access      []string
	strip, httpsOnly, noPassword   bool
	passwordStdin, noAccess        bool
}

func (o *epOpts) register(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&o.path, "path", "", "serve only this path prefix (other endpoints can share the hostname)")
	f.BoolVar(&o.strip, "strip-path", false, "remove the path prefix before the request reaches the pod")
	f.StringVar(&o.redirect, "redirect", "", "send visitors to this address instead of a pod (e.g. https://example.dev)")
	f.BoolVar(&o.httpsOnly, "https-only", false, "redirect plain HTTP to HTTPS")
	f.StringArrayVar(&o.headers, "header", nil, "add a response header NAME=VALUE (NAME= removes it; repeatable)")
	f.StringVar(&o.user, "user", "", "user name visitors must give (with --password)")
	f.StringVar(&o.password, "password", "", "password visitors must give (at least 8 characters)")
	f.BoolVar(&o.passwordStdin, "password-stdin", false, "read the password from standard input")
	f.BoolVar(&o.noPassword, "no-password", false, "remove the password")
	f.StringArrayVar(&o.allowIPs, "allow-ip", nil, "only let this address or network in (repeatable; \"\" clears the list)")
	f.StringArrayVar(&o.access, "access", nil, "Cloudflare Access: allow this email or @domain to sign in (repeatable)")
	f.BoolVar(&o.noAccess, "no-access", false, "remove Cloudflare Access")
}

// body returns the changed options as API fields.
func (o *epOpts) body(cmd *cobra.Command) (map[string]any, error) {
	f := cmd.Flags()
	b := map[string]any{}
	if f.Changed("path") {
		b["path"] = o.path
	}
	if f.Changed("strip-path") {
		b["stripPath"] = o.strip
	}
	if f.Changed("redirect") {
		b["redirect"] = o.redirect
	}
	if f.Changed("https-only") {
		b["httpsOnly"] = o.httpsOnly
	}
	if f.Changed("header") {
		h := map[string]string{}
		for _, kv := range o.headers {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				return nil, fmt.Errorf("--header wants NAME=VALUE, got %q", kv)
			}
			h[k] = v
		}
		b["headers"] = h
	}
	if o.passwordStdin {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return nil, fmt.Errorf("reading the password: %w", err)
		}
		o.password = strings.TrimRight(line, "\r\n")
	}
	switch {
	case o.noPassword:
		b["authUser"], b["authPassword"] = "", ""
	case o.password != "":
		if o.user == "" {
			return nil, fmt.Errorf("--password needs --user")
		}
		b["authUser"], b["authPassword"] = o.user, o.password
	case f.Changed("user"):
		b["authUser"] = o.user
	}
	if f.Changed("allow-ip") {
		var l []string
		for _, s := range o.allowIPs {
			if s != "" {
				l = append(l, s)
			}
		}
		b["allowIps"] = nonNilStrings(l)
	}
	if o.noAccess {
		b["accessEmails"] = []string{}
	} else if f.Changed("access") {
		b["accessEmails"] = nonNilStrings(o.access)
	}
	return b, nil
}

func nonNilStrings(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

type endpointRef struct {
	ID   string `json:"id"`
	Host string `json:"host"`
	Path string `json:"path"`
}

// findEndpoint resolves an endpoint id, or a hostname with an optional path
// (shop.example.dev/api).
func findEndpoint(cmd *cobra.Command, c *Client, ref string) (endpointRef, error) {
	var res struct {
		Endpoints []endpointRef `json:"endpoints"`
	}
	if err := c.Do(cmd.Context(), "GET", "/endpoints", nil, &res); err != nil {
		return endpointRef{}, err
	}
	host, path, _ := strings.Cut(ref, "/")
	if path != "" {
		path = "/" + strings.TrimRight(path, "/")
	}
	for _, e := range res.Endpoints {
		if e.ID == ref || (strings.EqualFold(e.Host, host) && e.Path == path) {
			return e, nil
		}
	}
	return endpointRef{}, fmt.Errorf("no endpoint %q", ref)
}

func endpointsSetCmd() *cobra.Command {
	var o epOpts
	cmd := &cobra.Command{
		Use: "set <id|host[/path]>", Short: "Change an HTTP endpoint's options (path, redirect, headers, password, allowlist, Access)", Args: cobra.ExactArgs(1),
		Example: `  cloudify endpoints set shop.example.dev --https-only --header Strict-Transport-Security="max-age=31536000"
  cloudify endpoints set shop.example.dev --user ann --password-stdin < pw.txt
  cloudify endpoints set shop.example.dev/api --allow-ip 203.0.113.0/24
  cloudify endpoints set admin.example.dev --access ann@example.com --access @team.dev`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			ep, err := findEndpoint(cmd, c, args[0])
			if err != nil {
				return err
			}
			body, err := o.body(cmd)
			if err != nil {
				return err
			}
			if len(body) == 0 {
				return fmt.Errorf("nothing to change; see cloudify endpoints set --help")
			}
			var res map[string]any
			if err := c.Do(cmd.Context(), "PATCH", "/endpoints/"+ep.ID, body, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("Updated %s%s.\n", ep.Host, ep.Path) })
		},
	}
	o.register(cmd)
	return cmd
}
