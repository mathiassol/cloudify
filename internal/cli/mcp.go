package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/mathiassol/cloudify/internal/version"
)

// Commands that make no sense for an agent: they need a terminal, change
// the CLI itself, or run until stopped.
var mcpSkip = map[string]bool{
	"mcp": true, "login": true, "logout": true, "completion": true, "help": true, "self-update": true,
	"exec": true, "shell": true, "ssh": true, "ssh-proxy": true, "ssh-config": true, "forward": true,
}

// Flags left out of tool inputs (the server sets them, or they never end).
var mcpSkipFlags = map[string]bool{"json": true, "yes": true, "server": true, "help": true, "follow": true, "watch": true, "password-stdin": true}

var readOnlyVerbs = map[string]bool{
	"ls": true, "list": true, "show": true, "get": true, "status": true, "history": true, "logs": true, "access": true,
	"catalog": true, "preview": true, "releases": true, "whoami": true, "agent-guide": true, "usage": true, "export": true,
	"audit": true, "wait": true, "info": true,
}

var destructiveVerbs = map[string]bool{
	"rm": true, "delete": true, "remove": true, "drain": true, "restore": true, "rollback": true, "unshare": true, "prune": true,
	"reset": true, "revoke": true, "down": true, "cancel": true, "stop": true, "update": true, "api": true, "move": true,
}

// mcpTool is one CLI command offered as a tool.
type mcpTool struct {
	path  []string // e.g. ["pods", "create"]
	cmd   *cobra.Command
	flags []*pflag.Flag
}

func (t mcpTool) name() string { return strings.ReplaceAll(strings.Join(t.path, "_"), "-", "_") }

// mcpTools walks the command tree for runnable commands.
func mcpTools(root *cobra.Command) []mcpTool {
	var out []mcpTool
	var walk func(c *cobra.Command, path []string)
	walk = func(c *cobra.Command, path []string) {
		for _, sub := range c.Commands() {
			if sub.Hidden || mcpSkip[sub.Name()] {
				continue
			}
			p := append(append([]string(nil), path...), sub.Name())
			if sub.Runnable() {
				t := mcpTool{path: p, cmd: sub}
				seen := map[string]bool{}
				add := func(f *pflag.Flag) {
					if !seen[f.Name] && !f.Hidden && !mcpSkipFlags[f.Name] {
						seen[f.Name] = true
						t.flags = append(t.flags, f)
					}
				}
				sub.LocalFlags().VisitAll(add)
				sub.InheritedFlags().VisitAll(add)
				sort.Slice(t.flags, func(i, j int) bool { return t.flags[i].Name < t.flags[j].Name })
				out = append(out, t)
			}
			walk(sub, p)
		}
	}
	walk(root, nil)
	sort.Slice(out, func(i, j int) bool { return out[i].name() < out[j].name() })
	return out
}

func flagSchema(f *pflag.Flag) map[string]any {
	desc := f.Usage
	if f.DefValue != "" && f.DefValue != "[]" && f.DefValue != "false" && f.DefValue != "0" {
		desc += " (default " + f.DefValue + ")"
	}
	switch f.Value.Type() {
	case "bool":
		return map[string]any{"type": "boolean", "description": desc}
	case "int", "int32", "int64", "uint", "uint32", "uint64":
		return map[string]any{"type": "integer", "description": desc}
	case "float32", "float64":
		return map[string]any{"type": "number", "description": desc}
	case "stringSlice", "stringArray", "intSlice":
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
	default:
		return map[string]any{"type": "string", "description": desc}
	}
}

func (t mcpTool) tool() *mcp.Tool {
	props := map[string]any{}
	if strings.Contains(t.cmd.Use, " ") { // the command takes positional arguments
		props["args"] = map[string]any{"type": "array", "items": map[string]any{"type": "string"},
			"description": "positional arguments, in order: " + strings.TrimSpace(strings.TrimPrefix(t.cmd.Use, t.cmd.Name()))}
	}
	for _, f := range t.flags {
		props[f.Name] = flagSchema(f)
	}
	schema, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "additionalProperties": false})
	desc := t.cmd.Short
	if t.cmd.Long != "" {
		desc += "\n\n" + t.cmd.Long
	}
	if t.cmd.Example != "" {
		desc += "\n\nCLI examples (the tool takes the same arguments):\n" + t.cmd.Example
	}
	verb := t.cmd.Name()
	readOnly := readOnlyVerbs[verb] || (len(t.path) == 1 && readOnlyVerbs[t.path[0]])
	destructive := destructiveVerbs[verb]
	ann := &mcp.ToolAnnotations{Title: "cloudify " + strings.Join(t.path, " "), ReadOnlyHint: readOnly}
	if !readOnly {
		ann.DestructiveHint = &destructive
	}
	return &mcp.Tool{Name: t.name(), Description: desc, InputSchema: json.RawMessage(schema), Annotations: ann}
}

// argv turns tool input into CLI arguments.
func (t mcpTool) argv(raw json.RawMessage) ([]string, error) {
	in := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("arguments must be a JSON object: %w", err)
		}
	}
	argv := append([]string(nil), t.path...)
	known := map[string]*pflag.Flag{}
	for _, f := range t.flags {
		known[f.Name] = f
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := in[k]
		if k == "args" {
			if _, ok := v.([]any); !ok {
				return nil, fmt.Errorf("args must be a list of strings")
			}
			continue
		}
		f, ok := known[k]
		if !ok {
			return nil, fmt.Errorf("unknown option %q", k)
		}
		switch x := v.(type) {
		case bool:
			argv = append(argv, fmt.Sprintf("--%s=%t", f.Name, x))
		case float64:
			argv = append(argv, fmt.Sprintf("--%s=%v", f.Name, x))
		case string:
			argv = append(argv, "--"+f.Name+"="+x)
		case []any:
			for _, e := range x {
				argv = append(argv, fmt.Sprintf("--%s=%v", f.Name, e))
			}
		case nil:
		default:
			return nil, fmt.Errorf("option %q has an unsupported value", k)
		}
	}
	if l, ok := in["args"].([]any); ok {
		argv = append(argv, "--")
		for _, a := range l {
			s, ok := a.(string)
			if !ok {
				return nil, fmt.Errorf("args must be strings")
			}
			argv = append(argv, s)
		}
	}
	return argv, nil
}

const mcpMaxOutput = 256 << 10

func mcpCmd() *cobra.Command {
	var readOnly bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run an MCP server so AI assistants can use Cloudify (every CLI command becomes a tool)",
		Long: `Runs a Model Context Protocol server on stdin/stdout. Each CLI command is a tool
with the same arguments; calls run as you, with your login and permissions.

Claude Code:     claude mcp add cloudify -- cloudify mcp
Other clients:   {"mcpServers": {"cloudify": {"command": "cloudify", "args": ["mcp"]}}}

--read-only offers only commands that look at things (ls, show, logs, ...).
--server pins the saved server the tools use.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := client(); err != nil {
				return fmt.Errorf("log in first (cloudify login <url>): %w", err)
			}
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			server, n := newMCPServer(cmd.Root(), exe, readOnly, timeout)
			fmt.Fprintf(os.Stderr, "cloudify mcp: %d tools for %s\n", n, flagServerOrCurrent())
			return server.Run(cmd.Context(), &mcp.StdioTransport{})
		},
	}
	cmd.Flags().BoolVar(&readOnly, "read-only", false, "offer only commands that do not change anything")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "longest a single tool call may run")
	return cmd
}

// newMCPServer offers root's commands as tools that run exe (this CLI).
func newMCPServer(root *cobra.Command, exe string, readOnly bool, timeout time.Duration) (*mcp.Server, int) {
	server := mcp.NewServer(&mcp.Implementation{Name: "cloudify", Version: version.Version}, &mcp.ServerOptions{
		Instructions: "Cloudify manages pods (containers and VMs), projects, endpoints, backups and servers. " +
			"Call agent_guide first for how things fit together. Tools take the CLI's positional arguments in 'args' and its flags as named options; output is JSON.",
	})
	n := 0
	for _, t := range mcpTools(root) {
		def := t.tool()
		if readOnly && !def.Annotations.ReadOnlyHint {
			continue
		}
		server.AddTool(def, mcpHandler(exe, t, timeout))
		n++
	}
	return server, n
}

func flagServerOrCurrent() string {
	if flagServer != "" {
		return flagServer
	}
	return "the current server"
}

func mcpHandler(exe string, t mcpTool, timeout time.Duration) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		argv, err := t.argv(req.Params.Arguments)
		res := &mcp.CallToolResult{}
		if err != nil {
			res.SetError(err)
			return res, nil
		}
		// --json for machine-readable output; --yes because the MCP client asks
		// the person before running tools that change things.
		argv = append([]string{"--json", "--yes"}, argv...)
		if flagServer != "" {
			argv = append([]string{"--server", flagServer}, argv...)
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		c := exec.CommandContext(ctx, exe, argv...)
		var out bytes.Buffer
		// One writer for both: exec then never writes from two goroutines at once.
		w := &limitWriter{w: &out, n: mcpMaxOutput}
		c.Stdout, c.Stderr = w, w
		runErr := c.Run()
		text := strings.TrimSpace(out.String())
		if out.Len() >= mcpMaxOutput {
			text += "\n… (output cut at 256 KiB; narrow the request)"
		}
		if text == "" {
			text = "done"
		}
		res.Content = []mcp.Content{&mcp.TextContent{Text: text}}
		if runErr != nil {
			if ctx.Err() == context.DeadlineExceeded {
				res.Content = []mcp.Content{&mcp.TextContent{Text: text + "\n(stopped after " + timeout.String() + ")"}}
			}
			res.IsError = true
		}
		return res, nil
	}
}

type limitWriter struct {
	w *bytes.Buffer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if room := l.n - l.w.Len(); room > 0 {
		if len(p) > room {
			l.w.Write(p[:room])
		} else {
			l.w.Write(p)
		}
	}
	return len(p), nil
}
