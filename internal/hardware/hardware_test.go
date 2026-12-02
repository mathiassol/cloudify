package hardware

import (
	"strings"
	"testing"
)

const cpuinfo = `processor	: 0
model name	: AMD Ryzen 9 9950X 16-Core Processor
physical id	: 0
core id		: 0
flags		: fpu vme svm sse
processor	: 1
model name	: AMD Ryzen 9 9950X 16-Core Processor
physical id	: 0
core id		: 0
flags		: fpu vme svm sse
processor	: 2
physical id	: 0
core id		: 1
`

func TestParseCPUInfo(t *testing.T) {
	c := ParseCPUInfo(strings.NewReader(cpuinfo))
	if c.Threads != 3 || c.Cores != 2 || !strings.Contains(c.Model, "9950X") || !strings.Contains(c.Flags, " svm") {
		t.Fatalf("%+v", c)
	}
}

func TestParseMemInfo(t *testing.T) {
	tot, av := ParseMemInfo(strings.NewReader("MemTotal:       16384000 kB\nMemFree: 1 kB\nMemAvailable:    8192000 kB\n"))
	if tot != 16000 || av != 8000 {
		t.Fatalf("%d %d", tot, av)
	}
}
