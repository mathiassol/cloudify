package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/coder/websocket"
	"github.com/spf13/cobra"
)

func sshProxyCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "ssh-proxy <pod>",
		Short:  "Bridge stdin/stdout to a pod's SSH gateway (for ssh ProxyCommand)",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithCancel(cmd.Context())
			defer cancel()
			ws, err := c.WS(ctx, "/pods/"+args[0]+"/ssh")
			if err != nil {
				return err
			}
			conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
			defer conn.Close()
			done := make(chan struct{}, 2)
			go func() { _, _ = io.Copy(conn, os.Stdin); done <- struct{}{} }()
			go func() { _, _ = io.Copy(os.Stdout, conn); done <- struct{}{} }()
			<-done
			return nil
		},
	}
}

func knownHosts() string { return filepath.Join(filepath.Dir(ConfigPath()), "known_hosts") }

func proxyCommand(pod string) string {
	exe, err := os.Executable()
	if err != nil {
		exe = "cloudify"
	}
	server := ""
	if flagServer != "" {
		server = " --server " + flagServer
	}
	return fmt.Sprintf("%q%s ssh-proxy %s", exe, server, pod)
}

func sshCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ssh <pod> [-- ssh-args...]",
		Short: "SSH into a pod (uses your ssh client; falls back to the built-in terminal)",
		Example: `  cloudify ssh mc
  cloudify ssh web -- -L 8080:localhost:80     # forward a pod port
  cloudify ssh-config >> ~/.ssh/config && scp file.txt cfy-mc:/data/`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sshBin, err := exec.LookPath("ssh")
			if err != nil {
				return interactive(cmd.Context(), args[0], "")
			}
			_ = os.MkdirAll(filepath.Dir(knownHosts()), 0o700)
			sargs := []string{"-o", "ProxyCommand=" + proxyCommand(args[0]), "-o", "UserKnownHostsFile=" + knownHosts(),
				"-o", "StrictHostKeyChecking=accept-new", "-o", "LogLevel=ERROR", "root@cfy-" + args[0]}
			sargs = append(sargs, args[1:]...)
			c := exec.CommandContext(cmd.Context(), sshBin, sargs...)
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			if err := c.Run(); err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					os.Exit(ee.ExitCode())
				}
				return err
			}
			return nil
		},
	}
}

func sshConfigCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ssh-config [pod...]",
		Short: "Print ~/.ssh/config entries (cfy-<pod>) for ssh, scp, sftp, rsync and VS Code",
		RunE: func(cmd *cobra.Command, args []string) error {
			pods := args
			if len(pods) == 0 {
				c, err := client()
				if err != nil {
					return err
				}
				var res struct {
					Pods []podView `json:"pods"`
				}
				if err := c.Do(cmd.Context(), "GET", "/pods", nil, &res); err != nil {
					return err
				}
				for _, p := range res.Pods {
					pods = append(pods, p.Name)
				}
			}
			var b strings.Builder
			for _, p := range pods {
				fmt.Fprintf(&b, "Host cfy-%s\n  User root\n  ProxyCommand %s\n  UserKnownHostsFile %s\n  StrictHostKeyChecking accept-new\n\n",
					p, proxyCommand(p), knownHosts())
			}
			fmt.Print(b.String())
			return nil
		},
	}
}
