//go:build !linux

package snapshots

import (
	"archive/tar"
	"os"
)

func setOwner(*tar.Header, os.FileInfo) {}
func chown(string, *tar.Header)         {}
