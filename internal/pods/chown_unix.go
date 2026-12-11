//go:build !windows

package pods

import (
	"os"
	"syscall"
)

// chownLike gives path the owner of ref.
func chownLike(path, ref string) {
	if st, err := os.Stat(ref); err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			_ = os.Lchown(path, int(sys.Uid), int(sys.Gid))
		}
	}
}
