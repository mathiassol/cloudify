//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
)

// podInit runs inside sandbox pods as /.cloudify/init: it points stdout and
// stderr at the console log and execs the real entrypoint. Invoked before
// cobra so it stays tiny and dependency free:
//
//	/.cloudify/init pod-init [--log <file>] [--stdin <fifo>] [--reap] -- <command> [args...]
//
// With --stdin the program reads its standard input from a named pipe the
// server writes console commands to.
//
// With --reap it stays as process 1: it runs the command as a child, passes
// signals on and reaps orphaned processes (what Docker's --init does).
func podInit(args []string) {
	logPath, stdinPath, reap := "", "", false
	for len(args) > 0 && args[0] != "--" {
		if args[0] == "--log" && len(args) > 1 {
			logPath = args[1]
			args = args[2:]
			continue
		}
		if args[0] == "--stdin" && len(args) > 1 {
			stdinPath = args[1]
			args = args[2:]
			continue
		}
		if args[0] == "--reap" {
			reap = true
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
	if stdinPath != "" {
		_ = syscall.Mkfifo(stdinPath, 0o666)
		// Read-write: the pipe never reports end of input when a writer closes.
		if f, err := os.OpenFile(stdinPath, os.O_RDWR, 0); err == nil {
			_ = syscall.Dup3(int(f.Fd()), 0, 0)
			f.Close()
		} else {
			fmt.Fprintf(os.Stderr, "pod-init: console: %v\n", err)
		}
	} else if logPath != "" {
		if devnull, err := os.Open("/dev/null"); err == nil {
			_ = syscall.Dup3(int(devnull.Fd()), 0, 0)
			devnull.Close()
		}
	}
	if reap {
		os.Exit(reapRun(args))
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

// reapRun runs args as a child of process 1 and returns its exit code.
func reapRun(args []string) int {
	sigs := make(chan os.Signal, 32)
	signal.Notify(sigs)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "pod-init: start %s: %v\n", args[0], err)
		return 127
	}
	child := cmd.Process.Pid
	go func() {
		for sig := range sigs {
			if sig == syscall.SIGCHLD || sig == syscall.SIGURG {
				continue
			}
			_ = syscall.Kill(child, sig.(syscall.Signal))
		}
	}()
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return 0
		}
		if pid != child {
			continue // an orphan: reaped
		}
		switch {
		case ws.Exited():
			return ws.ExitStatus()
		case ws.Signaled():
			return 128 + int(ws.Signal())
		}
		return 1
	}
}
