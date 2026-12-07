package pods

import (
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/store"
)

// replicaModule is a pods module on server "n1" of three servers.
func replicaModule(t *testing.T) *Module {
	t.Helper()
	st, err := store.OpenMemory(fmt.Sprint("n1-", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	c := core.New(core.Config{NodeID: "n1", NodeName: "n1", DataDir: t.TempDir()}, st, nil)
	nm := nodes.New()
	if err := nm.Init(c); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"n1", "n2", "n3"} {
		n := nodes.Node{ID: id, Name: id, LastSeen: time.Now()}
		n.Hardware.Runtimes.Container = true
		n.Hardware.MemoryMB = 4096
		_ = nm.Collection().Put(id, n)
	}
	m := &Module{c: c, pods: store.NewCollection[Pod](st, colPods), nodes: nm, log: c.Log}
	return m
}

func running(p Pod) Pod {
	p.ID, p.Desired, p.Generation, p.Restart = p.Name, DesiredRunning, 1, RestartAlways
	p.Status = Status{Phase: PhaseRunning, ObservedGeneration: 1, IP: "10.89.1.2"}
	return p
}

func instancesBy(m *Module, name string) map[string]int {
	out := map[string]int{}
	for _, p := range m.Instances(name) {
		out[p.Node]++
	}
	return out
}

func TestReplicasCreateAndSpread(t *testing.T) {
	m := replicaModule(t)
	orig := running(Pod{Name: "api", Image: "whoami", Isolation: "container", Node: "n1", Replicas: 3})
	_ = m.pods.Put("api", orig)
	m.reconcileReplicas(time.Now())
	if got := instancesBy(m, "api"); len(got) != 3 {
		t.Fatalf("copies not spread over 3 servers: %v", got)
	}
}

func TestReplicasRebalance(t *testing.T) {
	m := replicaModule(t)
	orig := running(Pod{Name: "api", Image: "whoami", Isolation: "container", Node: "n3", Replicas: 3})
	_ = m.pods.Put("api", orig)
	for _, name := range []string{"api-r2", "api-r3"} {
		c := running(copyOf(orig, name, nil))
		c.Node = "n3"
		_ = m.pods.Put(name, c)
	}
	for i := 0; i < 4; i++ {
		m.reconcileReplicas(time.Now())
		// Moved copies come up on their new server.
		for _, p := range m.Instances("api") {
			if p.Status.Phase != PhaseRunning || p.Status.ObservedGeneration != p.Generation {
				p.Status = Status{Phase: PhaseRunning, ObservedGeneration: p.Generation, IP: "10.89.2.2"}
				_ = m.pods.Put(p.Name, p)
			}
		}
	}
	if got := instancesBy(m, "api"); len(got) != 3 {
		t.Fatalf("copies did not spread out again: %v", got)
	}
}
