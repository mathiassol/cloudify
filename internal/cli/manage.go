package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// ---- deploy & templates ----

type tplParam struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Type     string   `json:"type"`
	Options  []string `json:"options"`
	Default  any      `json:"default"`
	Required bool     `json:"required"`
	Help     string   `json:"help"`
}

type tpl struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Category    string     `json:"category"`
	Params      []tplParam `json:"params"`
	Endpoints   []struct {
		Port     int    `json:"port"`
		Protocol string `json:"protocol"`
		SRV      string `json:"srv"`
		Label    string `json:"label"`
	} `json:"endpoints"`
	Notes string `json:"notes"`
}

func templatesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "templates", Aliases: []string{"tpl"}, Short: "Browse the app catalog"}
	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List templates",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Templates []tpl `json:"templates"`
			}
			if err := c.Do(cmd.Context(), "GET", "/templates", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("ID", "CATEGORY", "DESCRIPTION")
				for _, t := range res.Templates {
					fmt.Fprintf(w, "%s\t%s\t%s\n", t.ID, t.Category, truncate(t.Description, 80))
				}
				w.Flush()
				fmt.Println("\nDetails: cloudify templates show <id>")
			})
		},
	}, &cobra.Command{
		Use: "show <id>", Short: "Show a template's parameters", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Template tpl `json:"template"`
			}
			if err := c.Do(cmd.Context(), "GET", "/templates/"+args[0], nil, &res); err != nil {
				return err
			}
			t := res.Template
			return output(t, func() {
				fmt.Printf("%s — %s\n%s\n\nParameters (--set key=value):\n", t.ID, t.Name, t.Description)
				for _, p := range t.Params {
					extra := p.Type
					if len(p.Options) > 0 {
						extra = strings.Join(p.Options, "|")
					}
					if p.Type == "list" {
						extra = "comma-separated list"
					}
					def := ""
					if p.Default != nil && fmt.Sprint(p.Default) != "" {
						def = fmt.Sprintf(" (default %v)", p.Default)
					}
					req := ""
					if p.Required {
						req = " REQUIRED"
					}
					fmt.Printf("  %-16s %s%s%s\n", p.Key, extra, def, req)
					if p.Help != "" {
						fmt.Printf("  %-16s %s\n", "", p.Help)
					}
				}
				if len(t.Endpoints) > 0 {
					fmt.Println("\nSuggested endpoints:")
					for _, e := range t.Endpoints {
						fmt.Printf("  %s %d %s\n", e.Protocol, e.Port, e.Label)
					}
				}
				if t.Notes != "" {
					fmt.Printf("\nNotes: %s\n", strings.TrimSpace(t.Notes))
				}
			})
		},
	}, &cobra.Command{
		Use: "rm <id>", Short: "Remove a template you added (pods deployed from it keep running)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			if err := c.Do(cmd.Context(), "DELETE", "/templates/"+args[0], nil, nil); err != nil {
				return err
			}
			fmt.Println("Removed template", args[0])
			return nil
		},
	})
	return cmd
}

func deployCmd() *cobra.Command {
	var name, node string
	var sets, endpoints []string
	var wait, dryRun bool
	cmd := &cobra.Command{
		Use:   "deploy <template>",
		Short: "Deploy an app from the catalog",
		Example: `  cloudify deploy minecraft-java --name mc --set type=NEOFORGE --set version=1.21.1 \
      --set modrinth=create,jei,sodium --set memory=6G --endpoint mc.example.dev:tcp:25565 --wait
  cloudify deploy static-site --name site --endpoint www.example.dev
  cloudify deploy node-app --name api --set repo=https://github.com/me/api --endpoint api.example.dev`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			params := map[string]any{}
			for _, s := range sets {
				k, v, ok := strings.Cut(s, "=")
				if !ok {
					return fmt.Errorf("--set expects key=value, got %q", s)
				}
				params[k] = v
			}
			if name == "" {
				name = args[0]
			}
			req := map[string]any{"template": args[0], "name": name, "params": params}
			if node != "" {
				req["node"] = node
			}
			if dryRun {
				var res map[string]any
				if err := c.Do(cmd.Context(), "POST", "/deploy/preview", req, &res); err != nil {
					return err
				}
				return printJSON(res)
			}
			var eps []map[string]any
			for _, e := range endpoints {
				ep, err := parseEndpointFlag(e)
				if err != nil {
					return err
				}
				eps = append(eps, ep)
			}
			if len(eps) > 0 {
				req["endpoints"] = eps
			}
			var res struct {
				Pod                podView          `json:"pod"`
				Endpoints          []map[string]any `json:"endpoints"`
				EndpointError      string           `json:"endpointError"`
				SuggestedEndpoints []map[string]any `json:"suggestedEndpoints"`
				Notes              string           `json:"notes"`
			}
			if err := c.Do(cmd.Context(), "POST", "/deploy", req, &res); err != nil {
				return err
			}
			if !flagJSON {
				fmt.Printf("Deployed %s (%s) on %s.\n", res.Pod.Name, args[0], res.Pod.NodeName)
				for _, e := range res.Endpoints {
					fmt.Printf("  endpoint %v → port %v (%v)\n", e["host"], e["port"], e["kind"])
				}
				if res.EndpointError != "" {
					fmt.Printf("  endpoint not created: %s\n", res.EndpointError)
				}
				if len(res.Endpoints) == 0 && len(res.SuggestedEndpoints) > 0 {
					fmt.Println("  Publish it with e.g.:")
					for _, s := range res.SuggestedEndpoints {
						kind := fmt.Sprint(s["protocol"])
						fmt.Printf("    cloudify endpoints add <host> --pod %s --port %v --kind %s\n", res.Pod.Name, s["port"], kind)
					}
				}
				if res.Notes != "" {
					fmt.Printf("  %s\n", strings.ReplaceAll(strings.TrimSpace(res.Notes), "\n", "\n  "))
				}
			}
			if wait {
				w := podsWait()
				w.SetContext(cmd.Context())
				return w.RunE(w, []string{res.Pod.Name})
			}
			if flagJSON {
				return printJSON(res)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "pod name (default: template id)")
	cmd.Flags().StringVar(&node, "node", "", "node to run on (default: auto)")
	cmd.Flags().StringArrayVar(&sets, "set", nil, "template parameter key=value (repeatable; lists are comma-separated)")
	cmd.Flags().StringArrayVar(&endpoints, "endpoint", nil, "publish host[:kind[:port[:publicPort]]], e.g. mc.example.dev:tcp:25565 (repeatable)")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait until the pod is running")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show the rendered pod spec without deploying")
	return cmd
}

// parseEndpointFlag parses host[:kind[:port[:publicPort]]].
func parseEndpointFlag(s string) (map[string]any, error) {
	parts := strings.Split(s, ":")
	ep := map[string]any{"host": parts[0], "kind": "http"}
	if len(parts) > 1 && parts[1] != "" {
		ep["kind"] = parts[1]
	}
	if len(parts) > 2 {
		n, err := strconv.Atoi(parts[2])
		if err != nil {
			return nil, fmt.Errorf("invalid port in %q", s)
		}
		ep["port"] = n
	}
	if len(parts) > 3 {
		n, err := strconv.Atoi(parts[3])
		if err != nil {
			return nil, fmt.Errorf("invalid public port in %q", s)
		}
		ep["publicPort"] = n
	}
	if ep["kind"] == "tcp" && ep["port"] == 25565 {
		ep["srv"] = "minecraft"
	}
	return ep, nil
}

// ---- endpoints ----

func endpointsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "endpoints", Aliases: []string{"ep"}, Short: "Publish pods on your domains"}
	var pod string
	ls := &cobra.Command{
		Use: "ls", Short: "List endpoints",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Endpoints []struct {
					ID         string `json:"id"`
					Host       string `json:"host"`
					Kind       string `json:"kind"`
					Pod        string `json:"pod"`
					Port       int    `json:"port"`
					PublicPort int    `json:"publicPort"`
					Status     struct {
						State       string `json:"state"`
						Message     string `json:"message"`
						ForwardHint string `json:"forwardHint"`
						Direct      bool   `json:"direct"`
						UPnP        bool   `json:"upnp"`
						ViaName     string `json:"viaName"`
					} `json:"status"`
				} `json:"endpoints"`
				Configured bool `json:"configured"`
			}
			path := "/endpoints"
			if pod != "" {
				path += "?pod=" + pod
			}
			if err := c.Do(cmd.Context(), "GET", path, nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("ID", "HOST", "KIND", "POD:PORT", "PUBLIC", "STATE")
				for _, e := range res.Endpoints {
					pub := "443 (https)"
					if e.Kind != "http" {
						pub = strconv.Itoa(e.PublicPort)
					}
					state := e.Status.State
					switch {
					case e.Status.ViaName != "":
						state += " (via " + e.Status.ViaName + ")"
					case e.Status.Direct:
						state += " (direct)"
					case e.Status.UPnP:
						state += " (upnp)"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s:%d\t%s\t%s\n", e.ID, e.Host, e.Kind, e.Pod, e.Port, pub, state)
				}
				w.Flush()
				for _, e := range res.Endpoints {
					if e.Status.State == "needs_forward" || e.Status.State == "error" {
						fmt.Printf("\n%s: %s\n", e.Host, e.Status.Message)
						if e.Status.ForwardHint != "" {
							fmt.Printf("  %s\n", e.Status.ForwardHint)
						}
						if e.Kind == "tcp" {
							fmt.Printf("  Private access meanwhile: cloudify forward %s %d\n", e.Pod, e.Port)
						}
					}
				}
			})
		},
	}
	ls.Flags().StringVar(&pod, "pod", "", "filter by pod")
	var addPod, kind, srv string
	var port, publicPort int
	var replaceDNS bool
	var addOpts epOpts
	add := &cobra.Command{
		Use: "add <host>", Short: "Publish a pod port on a hostname", Args: cobra.ExactArgs(1),
		Example: `  cloudify endpoints add app.example.dev --pod web --port 80
  cloudify endpoints add mc.example.dev --pod mc --port 25565 --kind tcp --srv minecraft
  cloudify endpoints add shop.example.dev --pod api --port 8080 --path /api --strip-path
  cloudify endpoints add www.example.dev --redirect https://example.dev
  cloudify endpoints add '*.apps.example.dev' --pod web --port 80   # one DNS record for every name below it`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			body := map[string]any{"host": args[0], "pod": addPod, "port": port, "kind": kind, "publicPort": publicPort, "srv": srv, "replaceDns": replaceDNS}
			opts, err := addOpts.body(cmd)
			if err != nil {
				return err
			}
			for k, v := range opts {
				body[k] = v
			}
			if addOpts.redirect == "" && (addPod == "" || port == 0) {
				return fmt.Errorf("give --pod and --port (or --redirect)")
			}
			var res struct {
				Endpoint map[string]any `json:"endpoint"`
			}
			if err := c.Do(cmd.Context(), "POST", "/endpoints", body, &res); err != nil {
				return explainDNSConflict(err)
			}
			return output(res, func() {
				if addOpts.redirect != "" {
					fmt.Printf("https://%s%s → %s\n", args[0], addOpts.path, addOpts.redirect)
				} else if kind == "http" {
					fmt.Printf("https://%s%s → %s:%d\n", args[0], addOpts.path, addPod, port)
				} else {
					fmt.Printf("%s:%d (%s) → %s:%d\n", args[0], max(publicPort, port), kind, addPod, port)
				}
			})
		},
	}
	add.Flags().StringVar(&addPod, "pod", "", "pod name")
	add.Flags().IntVar(&port, "port", 0, "pod port")
	add.Flags().StringVar(&kind, "kind", "http", "http | tcp | udp")
	add.Flags().IntVar(&publicPort, "public-port", 0, "public port for tcp/udp (default: same as --port)")
	add.Flags().StringVar(&srv, "srv", "", "SRV service name, e.g. minecraft")
	add.Flags().BoolVar(&replaceDNS, "replace-dns", false, "replace existing DNS records on the hostname that nothing in Cloudify uses")
	addOpts.register(add)
	rm := &cobra.Command{
		Use: "rm <id>", Short: "Remove an endpoint (and its DNS)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "DELETE", "/endpoints/"+args[0], nil, nil)
		},
	}
	zones := &cobra.Command{
		Use: "zones", Short: "List your Cloudflare domains",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Zones []struct{ ID, Name string } `json:"zones"`
			}
			if err := c.Do(cmd.Context(), "GET", "/zones", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				for _, z := range res.Zones {
					fmt.Println(z.Name)
				}
			})
		},
	}
	cmd.AddCommand(ls, add, endpointsSetCmd(), rm, zones, endpointCheckCmd())
	return cmd
}

// ---- secrets ----

func secretsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "secrets", Short: "Manage secrets (global, machine, project or pod scope)"}
	var scope, target string
	ls := &cobra.Command{
		Use: "ls", Short: "List secrets (names only)",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Secrets []struct {
					ID, Name, Scope, Target string
					UpdatedAt               time.Time `json:"updatedAt"`
				} `json:"secrets"`
			}
			if err := c.Do(cmd.Context(), "GET", "/secrets?scope="+scope+"&target="+target, nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("NAME", "SCOPE", "TARGET", "UPDATED", "ID")
				for _, s := range res.Secrets {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", s.Name, s.Scope, s.Target, ago(s.UpdatedAt), s.ID)
				}
				w.Flush()
			})
		},
	}
	ls.Flags().StringVar(&scope, "scope", "", "filter: global | machine | project | pod")
	ls.Flags().StringVar(&target, "target", "", "filter: pod name, node id or project[/environment]")
	var sScope, sTarget, value, desc string
	set := &cobra.Command{
		Use: "set <NAME>", Short: "Create or update a secret (value from --value or stdin)", Args: cobra.ExactArgs(1),
		Example: `  cloudify secrets set DB_PASSWORD --scope pod --target api --value 's3cret'
  cloudify secrets set STRIPE_KEY --scope project --target shop/production
  cat key.pem | cloudify secrets set TLS_KEY --scope global`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("value") {
				if term.IsTerminal(int(os.Stdin.Fd())) {
					fmt.Fprint(os.Stderr, "Value: ")
					b, err := term.ReadPassword(int(os.Stdin.Fd()))
					fmt.Fprintln(os.Stderr)
					if err != nil {
						return err
					}
					value = string(b)
				} else {
					b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
					if err != nil {
						return err
					}
					value = strings.TrimRight(string(b), "\r\n")
				}
			}
			body := map[string]string{"scope": sScope, "target": sTarget, "name": args[0], "value": value, "description": desc}
			var res map[string]any
			if err := c.Do(cmd.Context(), "PUT", "/secrets", body, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("Saved %s (%s)\n", args[0], sScope) })
		},
	}
	set.Flags().StringVar(&sScope, "scope", "global", "global | machine | project | pod")
	set.Flags().StringVar(&sTarget, "target", "", "pod name (scope pod), node id (scope machine), or project or project/environment (scope project)")
	set.Flags().StringVar(&value, "value", "", "secret value (omit to read stdin)")
	set.Flags().StringVar(&desc, "description", "", "description")
	reveal := &cobra.Command{
		Use: "reveal <id>", Short: "Print a secret value", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Value string `json:"value"`
			}
			if err := c.Do(cmd.Context(), "GET", "/secrets/"+args[0]+"/reveal", nil, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Println(res.Value) })
		},
	}
	rm := &cobra.Command{
		Use: "rm <id>", Short: "Delete a secret", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "DELETE", "/secrets/"+args[0], nil, nil)
		},
	}
	cmd.AddCommand(ls, set, reveal, rm)
	return cmd
}

// ---- nodes ----

func nodesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "nodes", Aliases: []string{"servers"}, Short: "Servers in the cluster"}
	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List servers",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Nodes []struct {
					ID, Name string
					Online   bool `json:"online"`
					Self     bool `json:"self"`
					Hardware struct {
						OS  string `json:"os"`
						CPU struct {
							Model   string `json:"model"`
							Threads int    `json:"threads"`
							KVM     bool   `json:"kvm"`
						} `json:"cpu"`
						MemoryMB int `json:"memoryMB"`
					} `json:"hardware"`
					LanIP    string `json:"lanIp"`
					PublicIP string `json:"publicIp"`
					Peer     *struct {
						Path  string  `json:"path"`
						RTTMs float64 `json:"rttMs"`
					} `json:"peer"`
				} `json:"nodes"`
			}
			if err := c.Do(cmd.Context(), "GET", "/nodes", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("NAME", "STATE", "CPU", "RAM", "KVM", "LAN IP", "ID")
				for _, n := range res.Nodes {
					st := "offline"
					if n.Online {
						st = "online"
					}
					fmt.Fprintf(w, "%s\t%s\t%d threads\t%.0f GB\t%v\t%s\t%s\n", n.Name, st, n.Hardware.CPU.Threads, float64(n.Hardware.MemoryMB)/1024, n.Hardware.CPU.KVM, n.LanIP, n.ID)
				}
				w.Flush()
			})
		},
	}, nodesAddCmd(), nodesPendingCmd(), nodesDecideCmd("approve"), nodesDecideCmd("deny"), nodesScriptsCmd(), nodesRmCmd(), nodesCordonCmd(true), nodesCordonCmd(false), nodesDrainCmd(), nodesLabelCmd())
	return cmd
}

// ---- users, roles, invites, grants ----

func usersCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "users", Short: "Manage user accounts"}
	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List users",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Users []struct {
					ID, Username    string
					Owner, Disabled bool
					TOTP            bool `json:"totp"`
					Passkeys        int  `json:"passkeys"`
					Grants          []struct{ Action, Resource string }
				} `json:"users"`
			}
			if err := c.Do(cmd.Context(), "GET", "/users", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("USERNAME", "ROLE", "2FA", "GRANTS", "ID")
				for _, u := range res.Users {
					role := "member"
					if u.Owner {
						role = "owner"
					}
					if u.Disabled {
						role += " (disabled)"
					}
					tfa := "-"
					if u.TOTP || u.Passkeys > 0 {
						tfa = "yes"
					}
					var gs []string
					for _, g := range u.Grants {
						gs = append(gs, g.Action+"@"+g.Resource)
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", u.Username, role, tfa, truncate(strings.Join(gs, ","), 60), u.ID)
				}
				w.Flush()
			})
		},
	}, grantCmd(true), grantCmd(false))
	return cmd
}

// findUser resolves a username to an id.
func findUser(cmd *cobra.Command, c *Client, name string) (map[string]any, error) {
	var res struct {
		Users []map[string]any `json:"users"`
	}
	if err := c.Do(cmd.Context(), "GET", "/users", nil, &res); err != nil {
		return nil, err
	}
	for _, u := range res.Users {
		if u["username"] == name || u["id"] == name {
			return u, nil
		}
	}
	return nil, fmt.Errorf("no user %q", name)
}

// parseGrant parses action[@resource], e.g. pods.*@pod:mc.
func parseGrant(s string) map[string]string {
	a, r, ok := strings.Cut(s, "@")
	if !ok {
		r = "*"
	}
	return map[string]string{"action": a, "resource": r}
}

func grantCmd(add bool) *cobra.Command {
	use, short := "grant <user> <action[@resource]>...", "Give a user permissions, e.g. pods.*@pod:mc"
	if !add {
		use, short = "revoke <user> <action[@resource]>...", "Remove permissions from a user"
	}
	return &cobra.Command{
		Use: strings.Fields(use)[0] + " " + strings.Join(strings.Fields(use)[1:], " "), Short: short, Args: cobra.MinimumNArgs(2),
		Example: "  cloudify users grant alex pods.*@pod:mc endpoints.view@pod:mc",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			u, err := findUser(cmd, c, args[0])
			if err != nil {
				return err
			}
			var cur []map[string]string
			b, _ := json.Marshal(u["grants"])
			_ = json.Unmarshal(b, &cur)
			for _, g := range args[1:] {
				ng := parseGrant(g)
				idx := -1
				for i, x := range cur {
					if x["action"] == ng["action"] && x["resource"] == ng["resource"] {
						idx = i
					}
				}
				if add && idx < 0 {
					cur = append(cur, ng)
				} else if !add && idx >= 0 {
					cur = append(cur[:idx], cur[idx+1:]...)
				}
			}
			if cur == nil {
				cur = []map[string]string{}
			}
			var res map[string]any
			if err := c.Do(cmd.Context(), "PATCH", "/users/"+fmt.Sprint(u["id"]), map[string]any{"grants": cur}, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("%s now has %d direct grant(s)\n", args[0], len(cur)) })
		},
	}
}

func rolesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "roles", Short: "Manage roles"}
	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List roles",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res map[string]any
			if err := c.Do(cmd.Context(), "GET", "/roles", nil, &res); err != nil {
				return err
			}
			return printJSON(res)
		},
	})
	return cmd
}

func invitesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "invites", Short: "One-time account invite links"}
	var note string
	var grants []string
	var hours int
	var require2fa bool
	create := &cobra.Command{
		Use: "create", Short: "Create an invite link (new account starts with only the given grants)",
		Example: "  cloudify invites create --note 'Alex (minecraft)' --grant pods.*@pod:mc",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var gs []map[string]string
			for _, g := range grants {
				gs = append(gs, parseGrant(g))
			}
			var res struct {
				URL string `json:"url"`
			}
			if err := c.Do(cmd.Context(), "POST", "/invites", map[string]any{"note": note, "grants": gs, "expiresInHours": hours, "require2fa": require2fa}, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("Send this one-time link (valid %dh):\n\n  %s\n\n", hours, res.URL) })
		},
	}
	create.Flags().StringVar(&note, "note", "", "who it is for")
	create.Flags().StringArrayVar(&grants, "grant", nil, "grant action[@resource] (repeatable)")
	create.Flags().IntVar(&hours, "hours", 72, "validity in hours")
	create.Flags().BoolVar(&require2fa, "require-2fa", false, "require two-factor authentication")
	cmd.AddCommand(create)
	return cmd
}

func grantsCmd() *cobra.Command {
	return &cobra.Command{
		Use: "grants", Short: "List all grantable actions",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Actions []struct{ Action, Group, Label, Description, Kind string } `json:"actions"`
			}
			if err := c.Do(cmd.Context(), "GET", "/grants/catalog", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("ACTION", "SCOPABLE", "DESCRIPTION")
				for _, a := range res.Actions {
					scope := "cluster"
					if a.Kind != "" {
						scope = a.Kind + ":<name>"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\n", a.Action, scope, a.Description)
				}
				w.Flush()
			})
		},
	}
}
