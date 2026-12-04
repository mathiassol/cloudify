//go:build !linux && !darwin

package fsutil

// SyncAll is a no-op where sync(2) does not exist.
func SyncAll() {}
