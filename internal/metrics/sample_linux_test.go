package metrics

import (
	"os"
	"testing"
	"time"
)

func TestReadHost(t *testing.T) {
	a, err := readHost(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	b, _ := readHost(os.TempDir())
	if a.memTotal == 0 || a.memUsed == 0 || a.memUsed > a.memTotal {
		t.Fatalf("memory %d of %d", a.memUsed, a.memTotal)
	}
	if a.diskTotal == 0 || a.diskUsed > a.diskTotal {
		t.Fatalf("disk %d of %d", a.diskUsed, a.diskTotal)
	}
	if b.cpuTotal <= a.cpuTotal || b.cpuIdle < a.cpuIdle {
		t.Fatalf("cpu counters did not advance: %+v -> %+v", a, b)
	}
	if numCPU() < 1 {
		t.Fatal("numCPU")
	}
	t.Logf("mem %d/%d MB, disk %d/%d GB, rx %d tx %d, load %.2f, cpus %d", a.memUsed>>20, a.memTotal>>20, a.diskUsed>>30, a.diskTotal>>30, a.rx, a.tx, a.load1, numCPU())
}
