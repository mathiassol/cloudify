//go:build linux || darwin

package fsutil

import "syscall"

// SyncAll flushes every filesystem (after changes made by other tools, such
// as systemctl enable creating symlinks).
func SyncAll() { syscall.Sync() }
