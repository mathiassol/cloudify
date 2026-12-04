package imageupdates

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/snapshots"
	"github.com/mathiassol/cloudify/internal/store"
)

// fake is the pods module, the runtime's image store and snapshots at once.
type fake struct {
	mu       sync.Mutex
	pod      pods.Pod
	local    string // digest the tag points at
	remote   string // digest in the registry
	pins     map[string]string
	acts     []string
	restored []string
	// badDigest crashes the pod when it runs this image.
	badDigest string
}

func (f *fake) Get(name string) (pods.Pod, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pod, name == f.pod.Name
}
func (f *fake) List() []pods.Pod { p, _ := f.Get(f.pod.Name); return []pods.Pod{p} }
func (f *fake) Act(_, action string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acts = append(f.acts, action)
	f.pod.Generation++
	f.start()
	return nil
}

// start simulates the reconciler bringing the pod up on the local image.
func (f *fake) start() {
	f.pod.Status.ObservedGeneration = f.pod.Generation
	f.pod.Status.UpdatedAt = time.Now()
	if f.local == f.badDigest {
		f.pod.Status.ObservedGeneration-- // as the real reconciler does on a failed start
		f.pod.Status.Phase, f.pod.Status.Message = pods.PhaseFailed, "exec: no such file"
	} else {
		f.pod.Status.Phase, f.pod.Status.Message = pods.PhaseRunning, ""
	}
}
func (f *fake) ImageRuntime(string) (rt.Images, bool) { return f, true }

func (f *fake) ImageDigest(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.local, nil
}
func (f *fake) PullImage(context.Context, string, rt.RegistryAuth) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.local = f.remote
	return f.local, nil
}
func (f *fake) PinImage(_ context.Context, _, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pins[key] = f.local
	return nil
}
func (f *fake) RestoreImage(_ context.Context, _, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pins[key] == "" {
		return fmt.Errorf("nothing pinned as %s", key)
	}
	f.local = f.pins[key]
	return nil
}
func (f *fake) UnpinImage(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.pins, key)
	return nil
}
func (f *fake) MovePin(_ context.Context, from, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pins[from] == "" {
		return fmt.Errorf("no pin %s", from)
	}
	f.pins[to] = f.pins[from]
	delete(f.pins, from)
	return nil
}

func (f *fake) Take(_ context.Context, pod, reason string) (*snapshots.Snapshot, error) {
	return &snapshots.Snapshot{ID: "snap-1", Pod: pod}, nil
}
func (f *fake) Restore(_ context.Context, id string) (*pods.Pod, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restored = append(f.restored, id)
	f.pod.Generation++
	f.start()
	p := f.pod
	return &p, nil
}

func newMod(t *testing.T) (*Module, *fake) {
	st, err := store.OpenMemory(fmt.Sprintf("img%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	c := core.New(core.Config{NodeID: "n1"}, st, nil)
	m := New()
	if err := m.Init(c); err != nil {
		t.Fatal(err)
	}
	f := &fake{pod: pods.Pod{Name: "web", Node: "n1", Image: "nginx:1", Isolation: rt.IsolationContainer,
		Volumes: []rt.Volume{{Name: "data", Path: "/data"}}}, local: "sha256:aaa", remote: "sha256:aaa", pins: map[string]string{}}
	f.pod.Generation = 1
	f.start()
	m.pods, m.snaps = f, f
	m.resolve = func(context.Context, string) (string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.remote, nil
	}
	m.startTimeout, m.settle, m.poll = 2*time.Second, 50*time.Millisecond, 5*time.Millisecond
	return m, f
}

func TestCheckAndUpdate(t *testing.T) {
	m, f := newMod(t)
	ctx := context.Background()
	st, err := m.Check(ctx, "web")
	if err != nil || st.Available || st.Current != "sha256:aaa" {
		t.Fatalf("up to date: %+v %v", st, err)
	}
	f.remote = "sha256:bbb"
	st, _ = m.Check(ctx, "web")
	if !st.Available || st.Latest != "sha256:bbb" {
		t.Fatalf("new image not seen: %+v", st)
	}
	u, err := m.Update(ctx, "web", "manual", "u1")
	if err != nil || !u.OK || u.From != "sha256:aaa" || u.To != "sha256:bbb" || u.Snapshot != "snap-1" {
		t.Fatalf("update: %+v %v", u, err)
	}
	st, _, _ = m.status.Get("web")
	if st.Available || st.Current != "sha256:bbb" || st.Previous != "sha256:aaa" || st.Updating {
		t.Fatalf("status after update: %+v", st)
	}
	if len(f.acts) != 1 || f.acts[0] != "restart" || len(f.restored) != 0 {
		t.Fatalf("acts %v restored %v", f.acts, f.restored)
	}

	// Manual rollback switches back to the kept image without touching data.
	u, err = m.Rollback(ctx, "web", "u1")
	if err != nil || f.local != "sha256:aaa" || u.To != "sha256:aaa" {
		t.Fatalf("rollback: %+v %v local=%s", u, err, f.local)
	}
	if _, err := m.Rollback(ctx, "web", "u1"); err == nil {
		t.Fatal("second rollback without a kept image succeeded")
	}
}

func TestFailedUpdateRollsBack(t *testing.T) {
	m, f := newMod(t)
	f.remote, f.badDigest = "sha256:broken", "sha256:broken"
	_, _ = m.Check(context.Background(), "web")
	u, err := m.Update(context.Background(), "web", "auto", "")
	if err == nil || u.OK || !u.RolledBack || !strings.Contains(u.Message, "failed to start") {
		t.Fatalf("expected a rollback: %+v %v", u, err)
	}
	if f.local != "sha256:aaa" {
		t.Fatalf("image not restored: %s", f.local)
	}
	if len(f.restored) != 1 || f.restored[0] != "snap-1" {
		t.Fatalf("snapshot not restored: %v", f.restored)
	}
	if f.pod.Status.Phase != pods.PhaseRunning {
		t.Fatalf("pod not running after rollback: %+v", f.pod.Status)
	}
	st, _, _ := m.status.Get("web")
	if !st.Available || st.Current != "sha256:aaa" || st.LastUpdate == nil || st.LastUpdate.OK {
		t.Fatalf("status after rollback: %+v", st)
	}
	// The automatic loop does not retry the same broken image.
	_ = m.policies.Put("web", Policy{Pod: "web", Mode: ModeAuto})
	m.tick(context.Background())
	time.Sleep(100 * time.Millisecond)
	if len(f.acts) != 1 {
		t.Fatalf("retried a rolled-back image: %v", f.acts)
	}
}

func TestEligibility(t *testing.T) {
	m, f := newMod(t)
	f.pod.Image = "nginx@sha256:0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := m.Check(context.Background(), "web"); err == nil {
		t.Fatal("digest-pinned image checked")
	}
	f.pod.Image, f.pod.Isolation = "ubuntu-24.04", rt.IsolationVM
	if _, err := m.Check(context.Background(), "web"); err == nil {
		t.Fatal("VM checked")
	}
	f.pod.Isolation, f.pod.Node = rt.IsolationContainer, "n2"
	if _, err := m.Update(context.Background(), "web", "manual", ""); err == nil {
		t.Fatal("updated a pod on another server")
	}
}

func TestWindow(t *testing.T) {
	m, _ := newMod(t)
	now := time.Date(2026, 12, 4, 3, 30, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	pol := Policy{Pod: "web", Mode: ModeAuto, Window: "0 4 * * *"}
	if m.windowOpen(pol, now) {
		t.Fatal("open on first sight")
	}
	now = now.Add(20 * time.Minute) // 03:50
	if m.windowOpen(pol, now) {
		t.Fatal("open before 04:00")
	}
	now = now.Add(15 * time.Minute) // 04:05
	if !m.windowOpen(pol, now) {
		t.Fatal("closed at 04:05")
	}
	if m.windowOpen(pol, now.Add(time.Minute)) {
		t.Fatal("opened twice for one window")
	}
	if !m.windowOpen(Policy{Pod: "x", Mode: ModeAuto}, now) {
		t.Fatal("no window should mean any time")
	}
}

func TestRollbackAfterFailedUpdate(t *testing.T) {
	m, f := newMod(t)
	ctx := context.Background()
	f.remote = "sha256:bbb"
	if _, err := m.Update(ctx, "web", "manual", ""); err != nil {
		t.Fatal(err)
	}
	f.remote, f.badDigest = "sha256:bad", "sha256:bad"
	if _, err := m.Update(ctx, "web", "manual", ""); err == nil {
		t.Fatal("bad update succeeded")
	}
	if f.local != "sha256:bbb" {
		t.Fatalf("not back on bbb: %s", f.local)
	}
	if _, err := m.Rollback(ctx, "web", ""); err != nil || f.local != "sha256:aaa" {
		t.Fatalf("manual rollback went to %s (%v), want aaa", f.local, err)
	}
	if len(f.pins) != 0 {
		t.Fatalf("pins left: %v", f.pins)
	}
}
