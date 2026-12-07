package pods

import (
	"strings"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/nodes"
)

func TestQuotas(t *testing.T) {
	m := testModule(t)
	put := func(p Pod) {
		p.ID = p.Name
		if err := m.pods.Put(p.Name, p); err != nil {
			t.Fatal(err)
		}
	}
	put(Pod{Name: "a", CreatedBy: "u1", CPU: 1, MemoryMB: 512, Replicas: 2})
	put(Pod{Name: "a-r2", CreatedBy: "u1", CPU: 1, MemoryMB: 512, ReplicaOf: "a"}) // counted through a
	put(Pod{Name: "b", CreatedBy: "u2", Project: "shop", CPU: 0.5, MemoryMB: 256})
	if u := m.usageOf("user:u1", ""); u.Pods != 2 || u.CPU != 2 || u.MemoryMB != 1024 {
		t.Fatalf("usage u1 = %+v", u)
	}
	_ = m.quotas().Put("user:u1", Quota{ID: "user:u1", Pods: 3, CPU: 2.5, MemoryMB: 2048})
	_ = m.quotas().Put("project:shop", Quota{ID: "project:shop", MemoryMB: 300})

	cases := []struct {
		name string
		next Pod
		old  *Pod
		want string // "" = allowed
	}{
		{"fits", Pod{Name: "c", CreatedBy: "u1", CPU: 0.5, MemoryMB: 256}, nil, ""},
		{"too much cpu", Pod{Name: "c", CreatedBy: "u1", CPU: 1, MemoryMB: 256}, nil, "CPU"},
		{"needs a cpu limit", Pod{Name: "c", CreatedBy: "u1", MemoryMB: 256}, nil, "give the pod a CPU limit"},
		{"copies count", Pod{Name: "c", CreatedBy: "u1", CPU: 0.25, MemoryMB: 64, Replicas: 2}, nil, "pods"},
		{"no quota", Pod{Name: "c", CreatedBy: "u3", CPU: 64}, nil, ""},
		{"project quota", Pod{Name: "c", CreatedBy: "u3", Project: "shop", MemoryMB: 100}, nil, "project shop"},
		{"shrinking passes", Pod{Name: "a", CreatedBy: "u1", CPU: 1, MemoryMB: 256, Replicas: 2},
			&Pod{Name: "a", CreatedBy: "u1", CPU: 1, MemoryMB: 512, Replicas: 2}, ""},
		{"growing an existing pod", Pod{Name: "a", CreatedBy: "u1", CPU: 2, MemoryMB: 512, Replicas: 2},
			&Pod{Name: "a", CreatedBy: "u1", CPU: 1, MemoryMB: 512, Replicas: 2}, "CPU"},
	}
	for _, c := range cases {
		err := m.checkQuotas(c.next, c.old)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: got %v, want an error about %q", c.name, err, c.want)
		}
	}
}

func TestPlacementPick(t *testing.T) {
	now := time.Now()
	ns := []nodes.Node{
		{ID: "a", LastSeen: now, Labels: map[string]string{"disk": "hdd"}},
		{ID: "b", LastSeen: now, Labels: map[string]string{"disk": "ssd"}},
		{ID: "c", LastSeen: now, Labels: map[string]string{"disk": "ssd", "gpu": "yes"}},
	}
	for i := range ns {
		ns[i].Hardware.Runtimes.Container = true
		ns[i].Hardware.MemoryMB = 4096
	}
	ssd := &Placement{Labels: map[string]string{"disk": "ssd"}}
	for i := 0; i < 20; i++ {
		id, err := Pick(Spec{Isolation: "container", Placement: ssd}, ns, map[string]int{"c": 1}, now)
		if err != nil || id != "b" {
			t.Fatalf("pick ssd = %q %v, want b (most free memory among ssd servers)", id, err)
		}
	}
	if _, err := Pick(Spec{Isolation: "container", Placement: &Placement{Labels: map[string]string{"gpu": "no"}}}, ns, nil, now); err == nil {
		t.Fatal("no server has gpu=no, yet one was picked")
	}
	if _, err := Pick(Spec{Isolation: "container", Node: "a", Placement: ssd}, ns, nil, now); err == nil {
		t.Fatal("explicit server without the label accepted")
	}
	// Spread: the server with fewest pods of the group wins over free memory.
	id, err := PickSpread(Spec{Isolation: "container"}, ns, map[string]int{"a": 3000}, map[string]int{"b": 1, "c": 1}, now)
	if err != nil || id != "a" {
		t.Fatalf("spread pick = %q %v, want a", id, err)
	}
}
