package metrics

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// hostSample is one reading of the server's counters.
type hostSample struct {
	cpuTotal, cpuIdle   uint64 // jiffies, cumulative
	memTotal, memUsed   uint64 // bytes
	diskTotal, diskUsed uint64
	rx, tx              uint64 // bytes, cumulative, physical interfaces
	load1               float64
}

func readHost(dataDir string) (hostSample, error) {
	var s hostSample
	f, err := os.Open("/proc/stat")
	if err != nil {
		return s, err
	}
	sc := bufio.NewScanner(f)
	if sc.Scan() {
		fields := strings.Fields(sc.Text()) // cpu user nice system idle iowait irq softirq steal ...
		for i, v := range fields[1:] {
			n, _ := strconv.ParseUint(v, 10, 64)
			if i >= 8 {
				break // guest time is already counted in user
			}
			s.cpuTotal += n
			if i == 3 || i == 4 {
				s.cpuIdle += n // idle + iowait
			}
		}
	}
	f.Close()
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		var total, avail uint64
		for _, line := range strings.Split(string(b), "\n") {
			fs := strings.Fields(line)
			if len(fs) < 2 {
				continue
			}
			kb, _ := strconv.ParseUint(fs[1], 10, 64)
			switch fs[0] {
			case "MemTotal:":
				total = kb * 1024
			case "MemAvailable:":
				avail = kb * 1024
			}
		}
		s.memTotal = total
		if total > avail {
			s.memUsed = total - avail
		}
	}
	var st syscall.Statfs_t
	if syscall.Statfs(dataDir, &st) == nil {
		s.diskTotal = st.Blocks * uint64(st.Bsize)
		s.diskUsed = (st.Blocks - st.Bfree) * uint64(st.Bsize)
	}
	s.rx, s.tx = netBytes()
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		if fs := strings.Fields(string(b)); len(fs) > 0 {
			s.load1, _ = strconv.ParseFloat(fs[0], 64)
		}
	}
	return s, nil
}

// netBytes sums traffic of physical interfaces (those backed by a device),
// so pod bridges, veths and the WireGuard mesh are not counted twice.
func netBytes() (rx, tx uint64) {
	ents, _ := os.ReadDir("/sys/class/net")
	for _, e := range ents {
		base := filepath.Join("/sys/class/net", e.Name())
		if _, err := os.Stat(filepath.Join(base, "device")); err != nil {
			continue
		}
		rx += readUint(filepath.Join(base, "statistics", "rx_bytes"))
		tx += readUint(filepath.Join(base, "statistics", "tx_bytes"))
	}
	return
}

func readUint(p string) uint64 {
	b, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	return n
}

func numCPU() int {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 1
	}
	n := 0
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "cpu") && len(l) > 3 && l[3] >= '0' && l[3] <= '9' {
			n++
		}
	}
	return max(n, 1)
}
