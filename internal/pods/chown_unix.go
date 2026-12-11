//go:build !windows

package pods

import (
	"os"
	"syscall"
)

// chownLike gives name (inside root) the owner of root's folder.
func chownLike(root *os.Root, name string) {
	if st, err := root.Stat("."); err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			_ = root.Lchown(name, int(sys.Uid), int(sys.Gid))
		}
	}
}
