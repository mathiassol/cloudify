package store

import (
	"fmt"
	"sync"
	"time"
)

// HLC is a hybrid logical clock timestamp: the upper 48 bits hold wall-clock
// milliseconds, the lower 16 bits a logical counter. HLCs from different nodes
// are totally ordered by (HLC, origin node id).
type HLC uint64

const counterBits = 16
const counterMask = (1 << counterBits) - 1

// Millis returns the wall-clock component.
func (h HLC) Millis() int64 { return int64(h >> counterBits) }

// Counter returns the logical component.
func (h HLC) Counter() uint16 { return uint16(h & counterMask) }

// Time converts the wall component to a time.Time.
func (h HLC) Time() time.Time { return time.UnixMilli(h.Millis()) }

func (h HLC) String() string { return fmt.Sprintf("%d.%d", h.Millis(), h.Counter()) }

func makeHLC(ms int64, c uint16) HLC { return HLC(uint64(ms)<<counterBits | uint64(c)) }

// Clock issues monotonically increasing HLCs and absorbs remote timestamps so
// that causally later writes always carry larger timestamps.
type Clock struct {
	mu   sync.Mutex
	last HLC
	now  func() int64
}

// NewClock returns a clock reading wall time from the system.
func NewClock() *Clock { return &Clock{now: func() int64 { return time.Now().UnixMilli() }} }

// Now returns a fresh timestamp strictly greater than any previously issued or observed.
func (c *Clock) Now() HLC {
	c.mu.Lock()
	defer c.mu.Unlock()
	wall := c.now()
	if wall > c.last.Millis() {
		c.last = makeHLC(wall, 0)
	} else if c.last.Counter() < counterMask {
		c.last++
	} else {
		c.last = makeHLC(c.last.Millis()+1, 0)
	}
	return c.last
}

// Observe merges a remote timestamp so future Now() values exceed it.
func (c *Clock) Observe(h HLC) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if h > c.last {
		c.last = h
	}
}

// After reports whether (a, ao) is ordered after (b, bo).
func After(a HLC, ao string, b HLC, bo string) bool {
	if a != b {
		return a > b
	}
	return ao > bo
}
