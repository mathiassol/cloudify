package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

func consoleCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "console <pod> [command...]",
		Short: "Type commands into a game server's console",
		Long: `Sends one command to a pod's console, or, without a command, shows the console
output live and sends every line you type (Ctrl-D to leave).

The pod needs a console (cloudify pods edit <pod> --console) and you need the
pods.console permission.`,
		Example: `  cloudify console mc say Hello everyone
  cloudify console mc`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			pod := args[0]
			send := func(line string) error {
				return c.Do(cmd.Context(), "POST", "/pods/"+url.PathEscape(pod)+"/console", map[string]string{"command": line}, nil)
			}
			if len(args) > 1 {
				if err := send(strings.Join(args[1:], " ")); err != nil {
					return err
				}
				return outputCustom(map[string]bool{"ok": true}, func() {})
			}
			ctx, cancel := context.WithCancel(cmd.Context())
			defer cancel()
			go func() {
				resp, err := c.Raw(ctx, "GET", "/pods/"+url.PathEscape(pod)+"/logs?tail=30&follow=1", nil)
				if err != nil {
					fmt.Fprintln(os.Stderr, "console output:", err)
					return
				}
				defer resp.Body.Close()
				_, _ = io.Copy(os.Stdout, resp.Body)
			}()
			fmt.Fprintf(os.Stderr, "Connected to %s's console. Type a command and press Enter; Ctrl-D leaves.\n", pod)
			sc := bufio.NewScanner(os.Stdin)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" {
					continue
				}
				if err := send(line); err != nil {
					fmt.Fprintln(os.Stderr, "error:", err)
				}
			}
			return sc.Err()
		},
	}
}
