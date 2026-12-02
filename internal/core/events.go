package core

import (
	"strings"
	"sync"
	"time"
)

// Event is a node-local notification (pod lifecycle, node health, ...).
type Event struct {
	Type string    `json:"type"` // e.g. "pod.started"
	Time time.Time `json:"time"`
	// Resource the event is about, e.g. "pod:mc" (used for permission filtering).
	Resource string `json:"resource,omitempty"`
	Data     any    `json:"data,omitempty"`
}

// Bus is a fan-out pub/sub for Events. Slow subscribers drop events.
type Bus struct {
	mu   sync.Mutex
	next int
	subs map[int]sub
}

type sub struct {
	prefix string
	ch     chan Event
}

// NewBus returns an empty bus.
func NewBus() *Bus { return &Bus{subs: map[int]sub{}} }

// Publish delivers e to subscribers whose prefix matches e.Type.
func (b *Bus) Publish(e Event) {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.subs {
		if strings.HasPrefix(e.Type, s.prefix) {
			select {
			case s.ch <- e:
			default:
			}
		}
	}
}

// Subscribe receives events whose type starts with prefix ("" = all).
func (b *Bus) Subscribe(prefix string) (<-chan Event, func()) {
	ch := make(chan Event, 256)
	b.mu.Lock()
	id := b.next
	b.next++
	b.subs[id] = sub{prefix: prefix, ch: ch}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if s, ok := b.subs[id]; ok {
			delete(b.subs, id)
			close(s.ch)
		}
		b.mu.Unlock()
	}
}
