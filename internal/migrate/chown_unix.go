//go:build !windows

package migrate

import (
	"os"
	"syscall"
)

func lchown(path string, uid, gid int) { _ = os.Lchown(path, uid, gid) }

// chownAs gives path the owner in info.
func chownAs(path string, info os.FileInfo) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		_ = os.Lchown(path, int(st.Uid), int(st.Gid))
	}
}
