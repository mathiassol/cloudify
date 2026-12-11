// Command clidocs writes the CLI reference for the documentation site:
//
//	go run ./tools/clidocs site/reference
//
// It writes cli.md (overview and global flags) and cli/<command>.md for each
// top-level command, straight from the cobra command tree, so the reference
// never drifts from the CLI.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/mathiassol/cloudify/internal/cli"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: clidocs <dir>")
		os.Exit(2)
	}
	dir := os.Args[1]
	root := cli.Root()
	root.InitDefaultHelpCmd()
	if err := os.MkdirAll(filepath.Join(dir, "cli"), 0o755); err != nil {
		fail(err)
	}
	var top []*cobra.Command
	for _, c := range root.Commands() {
		if visible(c) {
			top = append(top, c)
		}
	}
	sort.Slice(top, func(i, j int) bool { return top[i].Name() < top[j].Name() })

	var b strings.Builder
	b.WriteString("# CLI reference\n\n")
	b.WriteString("Every `cloudify` command and flag, generated from the CLI itself. ")
	b.WriteString("Run `cloudify <command> --help` for the same text in your terminal. ")
	b.WriteString("To install the CLI, see [The CLI](/guide/cli).\n\n")
	b.WriteString("## Global flags\n\nThese work with every command.\n\n")
	flagTable(&b, root.PersistentFlags())
	b.WriteString("\n## Commands\n\n| Command | What it does |\n|---|---|\n")
	for _, c := range top {
		fmt.Fprintf(&b, "| [%s](/reference/cli/%s) | %s |\n", c.Name(), c.Name(), cell(c.Short))
	}
	write(filepath.Join(dir, "cli.md"), b.String())

	for _, c := range top {
		var p strings.Builder
		fmt.Fprintf(&p, "# cloudify %s\n\n%s\n\n", c.Name(), prose(c.Short))
		section(&p, c, 2)
		write(filepath.Join(dir, "cli", c.Name()+".md"), p.String())
	}
	fmt.Printf("wrote %d command pages\n", len(top))
}

// section writes c and, below it, its subcommands.
func section(b *strings.Builder, c *cobra.Command, level int) {
	if level > 2 {
		fmt.Fprintf(b, "%s %s\n\n%s\n\n", strings.Repeat("#", min(level-1, 4)), c.CommandPath(), prose(c.Short))
	}
	if c.Runnable() {
		fmt.Fprintf(b, "```sh\n%s\n```\n\n", c.UseLine())
	}
	if long := strings.TrimSpace(c.Long); long != "" && long != strings.TrimSpace(c.Short) {
		fmt.Fprintf(b, "```text\n%s\n```\n\n", long)
	}
	if len(c.Aliases) > 0 {
		fmt.Fprintf(b, "Also: %s\n\n", "`"+strings.Join(c.Aliases, "`, `")+"`")
	}
	if ex := dedent(c.Example); ex != "" {
		fmt.Fprintf(b, "Examples:\n\n```sh\n%s\n```\n\n", ex)
	}
	if hasFlags(c.LocalNonPersistentFlags()) {
		b.WriteString("Flags:\n\n")
		flagTable(b, c.LocalNonPersistentFlags())
		b.WriteString("\n")
	}
	subs := c.Commands()
	sort.Slice(subs, func(i, j int) bool { return subs[i].Name() < subs[j].Name() })
	for _, s := range subs {
		if visible(s) {
			section(b, s, level+1)
		}
	}
}

func visible(c *cobra.Command) bool {
	return !c.Hidden && c.Name() != "help" && c.Name() != "completion" && c.IsAvailableCommand()
}

func hasFlags(fs *pflag.FlagSet) bool {
	n := 0
	fs.VisitAll(func(f *pflag.Flag) {
		if !f.Hidden && f.Name != "help" {
			n++
		}
	})
	return n > 0
}

func flagTable(b *strings.Builder, fs *pflag.FlagSet) {
	b.WriteString("| Flag | Default | Meaning |\n|---|---|---|\n")
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Hidden || f.Name == "help" {
			return
		}
		name := "`--" + f.Name + "`"
		if f.Shorthand != "" {
			name = "`-" + f.Shorthand + "`, " + name
		}
		def := f.DefValue
		switch def {
		case "", "[]", "false", "0", "map[]":
			def = ""
		default:
			def = "`" + strings.ReplaceAll(def, "|", "\\|") + "`"
		}
		fmt.Fprintf(b, "| %s | %s | %s |\n", name, def, cell(f.Usage))
	})
}

// prose makes help text safe in Markdown rendered by Vue: no raw tags, no
// {{ }} interpolation.
func prose(s string) string {
	r := strings.NewReplacer("<", "&lt;", ">", "&gt;", "{{", "&#123;&#123;", "}}", "&#125;&#125;")
	return r.Replace(strings.TrimSpace(s))
}

func cell(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(prose(s), "|", "\\|"), "\n", " ")
}

func write(path, s string) {
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// dedent trims each line's leading spaces (examples are indented in the CLI).
func dedent(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimLeft(l, " \t")
	}
	return strings.Join(lines, "\n")
}
