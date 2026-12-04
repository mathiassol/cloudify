package fsutil

import (
	"errors"
	"runtime"
	"syscall"
)

// isUnsupported: directories cannot be fsynced on Windows (development only).
func isUnsupported(err error) bool {
	var errno syscall.Errno
	return runtime.GOOS == "windows" || (errors.As(err, &errno) && errno == syscall.EINVAL)
}
