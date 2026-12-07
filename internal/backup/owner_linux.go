//go:build linux

package backup

import "os"

func lchown(path string, uid, gid int) { _ = os.Lchown(path, uid, gid) }
