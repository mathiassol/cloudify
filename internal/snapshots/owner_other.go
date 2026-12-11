//go:build !linux

package snapshots

import (
	"archive/tar"
	"os"
)

func setOwner(*tar.Header, os.FileInfo) {}

func fileIDs(os.FileInfo) (uid, gid int, ino uint64) { return 0, 0, 0 }
func lchown(*os.Root, string, int, int)              {}
