//go:build !windows

package migrate

import (
	"os"
	"syscall"
)

// chownAs gives name (inside root) the owner in info.
func chownAs(root *os.Root, name string, info os.FileInfo) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		_ = root.Lchown(name, int(st.Uid), int(st.Gid))
	}
}
