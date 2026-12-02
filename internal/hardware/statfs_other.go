//go:build !linux

package hardware

func statfs(string) (float64, float64) { return 0, 0 }
