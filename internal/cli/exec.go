package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func readAll(r io.Reader) ([]byte, error) { return io.ReadAll(io.LimitReader(r, 64<<20)) }

// exitError carries a remote exit code.
type exitError struct{ code int }

func (e *exitError) Error() string { return fmt.Sprintf("command exited with code %d", e.code) }

func execCmd() *cobra.Command {
	var shell, workdir string
	var timeout int
	var stdin bool
	var env []string
	cmd := &cobra.Command{
		Use:   "exec <pod> [--] <command> [args...]",
		Short: "Run a command in a pod and print its output (non-interactive)",
		Example: `  cloudify exec mc -- rcon-cli list
  cloudify exec web --sh 'ls -la /usr/share/nginx/html && df -h'
  echo 'hello' | cloudify exec box --stdin -- tee /root/hello.txt`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			body := map[string]any{"timeoutSeconds": timeout, "workDir": workdir, "env": env}
			if shell != "" {
				body["shell"] = shell
			} else if len(args) > 1 {
				body["cmd"] = args[1:]
			} else {
				return errors.New("give a command after --, or use --sh")
			}
			if stdin {
				b, err := readAll(os.Stdin)
				if err != nil {
					return err
				}
				body["stdin"] = string(b)
			}
			var res struct {
				ExitCode  int    `json:"exitCode"`
				Stdout    string `json:"stdout"`
				Stderr    string `json:"stderr"`
				Truncated bool   `json:"truncated"`
				TimedOut  bool   `json:"timedOut"`
				Duration  string `json:"duration"`
			}
			if err := c.Do(cmd.Context(), "POST", "/pods/"+args[0]+"/exec", body, &res); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res)
			}
			os.Stdout.WriteString(res.Stdout)
			os.Stderr.WriteString(res.Stderr)
			if res.TimedOut {
				return fmt.Errorf("timed out after %ds", timeout)
			}
			if res.ExitCode != 0 {
				os.Exit(res.ExitCode)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&shell, "sh", "", "run a shell snippet via /bin/sh -c")
	cmd.Flags().StringVarP(&workdir, "workdir", "w", "", "working directory")
	cmd.Flags().IntVar(&timeout, "timeout", 120, "timeout in seconds (max 1800)")
	cmd.Flags().BoolVar(&stdin, "stdin", false, "send local stdin to the command")
	cmd.Flags().StringArrayVarP(&env, "env", "e", nil, "extra environment KEY=VALUE")
	return cmd
}

type control struct {
	Type    string `json:"type"`
	Cols    int    `json:"cols,omitempty"`
	Rows    int    `json:"rows,omitempty"`
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

func shellCmd() *cobra.Command {
	var command string
	cmd := &cobra.Command{
		Use:     "shell <pod>",
		Aliases: []string{"sh", "terminal"},
		Short:   "Open an interactive terminal in a pod",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return interactive(cmd.Context(), args[0], command)
		},
	}
	cmd.Flags().StringVarP(&command, "command", "c", "", "run this command instead of a login shell")
	return cmd
}

// interactive bridges the local terminal to the pod terminal WebSocket.
func interactive(ctx context.Context, pod, command string) error {
	c, err := client()
	if err != nil {
		return err
	}
	fd := int(os.Stdin.Fd())
	isTTY := term.IsTerminal(fd)
	cols, rows := 120, 32
	if isTTY {
		if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
			cols, rows = w, h
		}
	}
	path := fmt.Sprintf("/pods/%s/terminal?cols=%d&rows=%d", pod, cols, rows)
	if command != "" {
		path += "&cmd=" + urlQueryEscape(command)
	}
	conn, err := c.WS(ctx, path)
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	if isTTY {
		old, err := term.MakeRaw(fd)
		if err == nil {
			defer term.Restore(fd, old)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go watchResize(ctx, conn, cols, rows)
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				if werr := conn.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	exit := 0
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			break
		}
		if typ == websocket.MessageBinary {
			os.Stdout.Write(data)
			continue
		}
		var m control
		if json.Unmarshal(data, &m) == nil {
			switch m.Type {
			case "exit":
				exit = m.Code
			case "error":
				if isTTY {
					fmt.Fprint(os.Stderr, "\r\n")
				}
				return errors.New(m.Message)
			}
		}
	}
	if exit != 0 {
		return &exitError{exit}
	}
	return nil
}

// watchResize polls the terminal size (portable; SIGWINCH is unix-only).
func watchResize(ctx context.Context, conn *websocket.Conn, cols, rows int) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w, h, err := term.GetSize(int(os.Stdout.Fd()))
			if err != nil || (w == cols && h == rows) {
				continue
			}
			cols, rows = w, h
			b, _ := json.Marshal(control{Type: "resize", Cols: w, Rows: h})
			_ = conn.Write(ctx, websocket.MessageText, b)
		}
	}
}

func urlQueryEscape(s string) string {
	r := strings.NewReplacer("%", "%25", " ", "%20", "&", "%26", "#", "%23", "?", "%3F", "+", "%2B", "=", "%3D")
	return r.Replace(s)
}

func logsCmd() *cobra.Command {
	var follow bool
	var tail int
	cmd := &cobra.Command{
		Use: "logs <pod>", Short: "Print a pod's console output", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			path := fmt.Sprintf("/pods/%s/logs?tail=%d", args[0], tail)
			if follow {
				path += "&follow=1"
			}
			resp, err := c.Raw(cmd.Context(), "GET", path, nil)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			_, err = io.Copy(os.Stdout, resp.Body)
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "stream new output")
	cmd.Flags().IntVarP(&tail, "tail", "n", 200, "lines of history")
	return cmd
}
