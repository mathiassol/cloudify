//go:build linux

package hardware

import "syscall"

func statfs(path string) (totalGB, freeGB float64) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, 0
	}
	bs := float64(s.Bsize)
	return float64(s.Blocks) * bs / 1e9, float64(s.Bavail) * bs / 1e9
}
