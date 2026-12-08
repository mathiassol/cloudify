package notify

import (
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/nodes"
)

func TestOutsider(t *testing.T) {
	e := newEnv(t)
	nm := e.c.Module("nodes").(*nodes.Module)
	put := func(n nodes.Node) {
		if n.LastSeen.IsZero() {
			n.LastSeen = time.Now()
		}
		_ = nm.Collection().Put(n.ID, n)
	}
	put(nodes.Node{ID: "n1", Name: "home", PublicIP: "198.51.100.1"})
	put(nodes.Node{ID: "n2", Name: "home2", PublicIP: "198.51.100.1"}) // same router: no use
	put(nodes.Node{ID: "n3", Name: "vps", PublicIP: "203.0.113.5"})    // outside
	put(nodes.Node{ID: "n4", Name: "gone", PublicIP: "203.0.113.9", LastSeen: time.Now().Add(-time.Hour)})
	if id, ok := e.m.outsider("198.51.100.1"); !ok || id != "n3" {
		t.Fatalf("outsider = %q %v, want n3", id, ok)
	}
	n3, _ := nm.Get("n3")
	n3.LastSeen = time.Now().Add(-time.Hour)
	_ = nm.Collection().Put("n3", n3)
	if id, ok := e.m.outsider("198.51.100.1"); ok {
		t.Fatalf("an offline or same-router server was chosen: %q", id)
	}
}
