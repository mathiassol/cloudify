//go:build !linux

package snapshots

import (
	"archive/tar"
	"os"
)

func setOwner(*tar.Header, os.FileInfo) {}
func chown(string, *tar.Header)         {}

func fileIDs(os.FileInfo) (uid, gid int, ino uint64) { return 0, 0, 0 }
func lchown(string, int, int)                        {}
