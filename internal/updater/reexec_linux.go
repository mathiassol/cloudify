//go:build linux

package updater

import (
	"os"
	"syscall"
)

func reexec(bin string) error { return syscall.Exec(bin, os.Args, os.Environ()) }
