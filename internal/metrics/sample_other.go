//go:build !linux

package metrics

import "errors"

type hostSample struct {
	cpuTotal, cpuIdle   uint64
	memTotal, memUsed   uint64
	diskTotal, diskUsed uint64
	rx, tx              uint64
	load1               float64
}

func readHost(string) (hostSample, error) { return hostSample{}, errors.New("metrics: only on Linux") }

func numCPU() int { return 1 }
