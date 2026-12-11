//go:build linux

package snapshots

import (
	"archive/tar"
	"os"
	"syscall"
)

func setOwner(hdr *tar.Header, fi os.FileInfo) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		hdr.Uid, hdr.Gid = int(st.Uid), int(st.Gid)
	}
}

// fileIDs returns a file's owner and inode number.
func fileIDs(fi os.FileInfo) (uid, gid int, ino uint64) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid), int(st.Gid), st.Ino
	}
	return 0, 0, 0
}

// lchown sets the owner of name inside root (a link itself, not its target).
func lchown(root *os.Root, name string, uid, gid int) { _ = root.Lchown(name, uid, gid) }
