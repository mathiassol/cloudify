//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// podInit runs inside sandbox pods as /.cloudify/init: it points stdout and
// stderr at the console log and execs the real entrypoint. Invoked before
// cobra so it stays tiny and dependency free:
//
//	/.cloudify/init pod-init --log <file> -- <command> [args...]
func podInit(args []string) {
	logPath := ""
	for len(args) > 0 && args[0] != "--" {
		if args[0] == "--log" && len(args) > 1 {
			logPath = args[1]
			args = args[2:]
			continue
		}
		args = args[1:]
	}
	if len(args) > 0 {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "pod-init: no command")
		os.Exit(127)
	}
	if logPath != "" {
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o666); err == nil {
			_ = syscall.Dup3(int(f.Fd()), 1, 0)
			_ = syscall.Dup3(int(f.Fd()), 2, 0)
			f.Close()
		}
	}
	if devnull, err := os.Open("/dev/null"); err == nil {
		_ = syscall.Dup3(int(devnull.Fd()), 0, 0)
		devnull.Close()
	}
	bin := args[0]
	if !strings.Contains(bin, "/") {
		if p, err := exec.LookPath(bin); err == nil {
			bin = p
		}
	}
	err := syscall.Exec(bin, args, os.Environ())
	fmt.Fprintf(os.Stderr, "pod-init: exec %s: %v\n", args[0], err)
	os.Exit(127)
}
