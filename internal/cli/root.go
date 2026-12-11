package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mathiassol/cloudify/internal/version"
)

// globals
var (
	flagJSON   bool
	flagServer string
	flagYes    bool
)

// newRoot builds the command tree.
func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "cloudify",
		Short: "Cloudify CLI — deploy and manage pods on your own servers",
		Long: `Cloudify CLI — deploy and manage pods on your own servers.

Get started:
  cloudify login https://console.example.dev
  cloudify deploy minecraft-java --name mc --set type=NEOFORGE --set version=1.21.1
  cloudify endpoints add mc.example.dev --pod mc --port 25565 --kind tcp --srv minecraft

AI agents: run 'cloudify agent-guide' for a concise operating guide.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version.Version,
	}
	root.PersistentFlags().BoolVar(&flagJSON, "json", false, "machine-readable JSON output")
	root.PersistentFlags().StringVar(&flagServer, "server", "", "saved server name to use (default: current)")
	root.PersistentFlags().BoolVarP(&flagYes, "yes", "y", false, "assume yes for confirmations")
	root.AddCommand(loginCmd(), logoutCmd(), whoamiCmd(), contextCmd(),
		podsCmd(), execCmd(), shellCmd(), logsCmd(), cpCmd(), filesCmd(),
		deployCmd(), templatesCmd(), endpointsCmd(), secretsCmd(), nodesCmd(),
		usersCmd(), rolesCmd(), invitesCmd(), grantsCmd(), snapshotsCmd(), systemCmd(), selfUpdateCmd(), sshCmd(), sshProxyCmd(), sshConfigCmd(), agentGuideCmd(), forwardCmd(), dnsCmd(), keysCmd(), notifyCmd(), backupsCmd(), apiCmd(), projectsCmd(), composeCmd(), registriesCmd(), schedulesCmd(), imagesCmd(), appsCmd(), reposCmd(), movesCmd(), replicationCmd(), quotasCmd(), auditCmd(), mcpCmd(), ssoCmd(), applyCmd(), consoleCmd(), migrateCmd())
	return root
}

// Execute runs the CLI.
func Execute() int {
	root := newRoot()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := root.ExecuteContext(ctx); err != nil {
		if errors.Is(err, errSilent) {
			return 1
		}
		if flagJSON {
			code := "error"
			var ae *APIError
			if errors.As(err, &ae) {
				code = ae.Code
			}
			_ = json.NewEncoder(os.Stderr).Encode(map[string]any{"error": map[string]string{"code": code, "message": err.Error()}})
		} else {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		var ae *APIError
		if errors.As(err, &ae) {
			switch ae.Status {
			case 401:
				return 3
			case 403:
				return 4
			case 404:
				return 5
			}
		}
		return 1
	}
	return 0
}

// client returns an API client for the selected server.
func client() (*Client, error) {
	if u, t := os.Getenv("CLOUDIFY_URL"), os.Getenv("CLOUDIFY_TOKEN"); u != "" && t != "" {
		return newClient(u, t), nil
	}
	cfg, err := LoadConfig()
	if err != nil {
		return nil, err
	}
	name := flagServer
	if name == "" {
		name = cfg.Current
	}
	s, ok := cfg.Servers[name]
	if !ok || s.Token == "" {
		return nil, errors.New("not logged in — run: cloudify login https://<your-console-domain>")
	}
	return newClient(s.URL, s.Token), nil
}

// printJSON writes v as indented JSON.
func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// output prints the last API response when --json (the full server JSON),
// otherwise calls human.
func output(v any, human func()) error {
	if flagJSON {
		if len(lastRaw) > 0 {
			var tree any
			if json.Unmarshal(lastRaw, &tree) == nil {
				return printJSON(tree)
			}
		}
		return printJSON(v)
	}
	human()
	return nil
}

func table(headers ...string) *tabwriter.Writer {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, strings.Join(headers, "\t"))
	return w
}

func confirm(prompt string) bool {
	if flagYes {
		return true
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false
	}
	fmt.Fprintf(os.Stderr, "%s [y/N] ", prompt)
	var s string
	_, _ = fmt.Scanln(&s)
	return strings.EqualFold(s, "y") || strings.EqualFold(s, "yes")
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// parseKV turns ["a=1","b=2"] into a map.
func parseKV(items []string) (map[string]string, error) {
	out := map[string]string{}
	for _, it := range items {
		k, v, ok := strings.Cut(it, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("expected KEY=VALUE, got %q", it)
		}
		out[k] = v
	}
	return out, nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// outputCustom prints v itself for --json (for CLI-computed results).
func outputCustom(v any, human func()) error {
	if flagJSON {
		return printJSON(v)
	}
	human()
	return nil
}

// Root returns the command tree (used to generate the CLI reference).
func Root() *cobra.Command { return newRoot() }
