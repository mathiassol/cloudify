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

func chown(path string, hdr *tar.Header) { _ = os.Lchown(path, hdr.Uid, hdr.Gid) }
