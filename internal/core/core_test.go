package core

import (
	"context"
	"testing"

	"github.com/mathiassol/cloudify/internal/store"
)

type rec struct {
	name string
	log  *[]string
}

func (r rec) Name() string                { return r.name }
func (r rec) Init(*Core) error            { *r.log = append(*r.log, "init:"+r.name); return nil }
func (r rec) Start(context.Context) error { *r.log = append(*r.log, "start:"+r.name); return nil }
func (r rec) Stop(context.Context) error  { *r.log = append(*r.log, "stop:"+r.name); return nil }

func TestModuleLifecycleOrder(t *testing.T) {
	st, err := store.OpenMemory("lifecycle")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var log []string
	c := New(Config{NodeID: "n1"}, st, nil)
	c.Register(rec{"a", &log}, rec{"b", &log})
	if err := c.Init(); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.Stop(context.Background())
	want := "[init:a init:b start:a start:b stop:b stop:a]"
	if got := fmtSlice(log); got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func fmtSlice(s []string) string {
	out := "["
	for i, x := range s {
		if i > 0 {
			out += " "
		}
		out += x
	}
	return out + "]"
}

func TestBusPrefix(t *testing.T) {
	b := NewBus()
	ch, cancel := b.Subscribe("pod.")
	defer cancel()
	b.Publish(Event{Type: "node.up"})
	b.Publish(Event{Type: "pod.started"})
	e := <-ch
	if e.Type != "pod.started" {
		t.Fatalf("got %s", e.Type)
	}
}
