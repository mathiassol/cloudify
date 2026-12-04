//go:build !unix

package logs

import "os"

// Without inodes a replaced file is only noticed when it is smaller.
func inodeOf(os.FileInfo) uint64 { return 1 }
