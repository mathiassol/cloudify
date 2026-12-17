package cluster

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/nacl/box"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/store"
)

// rotHarness is one real server ("n1", the coordinator: lowest id) driven
// tick by tick, and simulated peers whose node records and keyrings the test
// controls, so races can be staged exactly.
type rotHarness struct {
	t     *testing.T
	c     *core.Core
	cm    *Module
	nm    *nodes.Module
	peers map[string]*fakePeer
}

type fakePeer struct {
	id   string
	box  *keyring.BoxKey
	keys *keyring.Keyring
}

func newRotHarness(t *testing.T) *rotHarness {
	t.Helper()
	old := RotationSettle
	RotationSettle = 0
	t.Cleanup(func() { RotationSettle = old })
	dir := t.TempDir()
	st, err := store.OpenMemory("n1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	keys, err := keyring.LoadOrCreate(filepath.Join(dir, "keys", "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{NodeID: "n1", NodeName: "n1", DataDir: dir}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.Keys = keys
	nm, cm := nodes.New(), New()
	c.Register(nm, cm)
	if err := c.Init(); err != nil {
		t.Fatal(err)
	}
	if err := nm.Collection().Put("n1", nodes.Node{ID: "n1", Name: "n1", LastSeen: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	h := &rotHarness{t: t, c: c, cm: cm, nm: nm, peers: map[string]*fakePeer{}}
	h.tick()
	return h
}

func (h *rotHarness) addPeer(id string) *fakePeer {
	h.t.Helper()
	bk, err := keyring.LoadOrCreateBoxKey(filepath.Join(h.t.TempDir(), "box.key"))
	if err != nil {
		h.t.Fatal(err)
	}
	k, _ := keyring.New(h.c.Keys.Root())
	p := &fakePeer{id: id, box: bk, keys: k}
	h.peers[id] = p
	_ = h.nm.Collection().Put(id, nodes.Node{ID: id, Name: id, LastSeen: time.Now().UTC(),
		BoxKey: base64.StdEncoding.EncodeToString(bk.Public[:])})
	h.report(p)
	return p
}

// report publishes a peer's keyring in its node record, as the real server
// would.
func (h *rotHarness) report(p *fakePeer) {
	g, id := p.keys.Highest()
	cur, _ := p.keys.Current()
	_, _ = h.nm.Collection().PatchLive(p.id, map[string]any{"keyGen": g, "keyId": id, "keyCurrent": cur,
		"keyResealed": cur, "lastSeen": time.Now().UTC()})
}

// follow is a peer doing what followRotation does.
func (h *rotHarness) follow(p *fakePeer) {
	st, has, auth := h.cm.loadRotation()
	ds, _ := store.NewCollection[keyDelivery](h.c.Store, colDelivery).FindBy("node", p.id)
	for _, d := range ds {
		if auth[d.Gen] != d.KeyID {
			continue
		}
		if _, _, ok := p.keys.Key(d.Gen); ok {
			continue
		}
		raw, _ := base64.StdEncoding.DecodeString(d.Sealed)
		plain, ok := box.OpenAnonymous(nil, raw, &p.box.Public, &p.box.Private)
		if !ok {
			h.t.Fatalf("%s cannot open its delivery", p.id)
		}
		key := plain[strings.Index(string(plain), `"key":"`)+7:]
		key = key[:strings.IndexByte(string(key), '"')]
		k, _ := base64.StdEncoding.DecodeString(string(key))
		if err := p.keys.Hold(d.Gen, k); err != nil {
			h.t.Fatalf("%s: %v", p.id, err)
		}
	}
	if has {
		if _, id, ok := p.keys.Key(st.Gen); ok && id == st.KeyID {
			cur, _ := p.keys.Current()
			if st.Gen > cur {
				_ = p.keys.SetPending(st.Gen)
				if st.rank() >= rankOf(phaseSwitched) {
					_ = p.keys.Promote(st.Gen)
				}
			}
		}
	}
	h.report(p)
}

func (h *rotHarness) tick() { h.cm.rotationTick(context.Background()) }

// run lets the coordinator and every peer take turns.
func (h *rotHarness) run(rounds int) {
	for i := 0; i < rounds; i++ {
		h.tick()
		for _, p := range h.peers {
			h.follow(p)
		}
	}
}

func (h *rotHarness) state() rotationState {
	st, _, _ := h.cm.loadRotation()
	return st
}

func (h *rotHarness) deliveries(gen int) map[string]string {
	out := map[string]string{}
	l, _ := store.NewCollection[keyDelivery](h.c.Store, colDelivery).List()
	for _, d := range l {
		if d.Gen == gen {
			out[d.Node] = d.KeyID
		}
	}
	return out
}

func TestRotationCompletesWithPeers(t *testing.T) {
	h := newRotHarness(t)
	h.addPeer("n2")
	h.addPeer("n3")
	if err := h.cm.RequestRotation("test"); err != nil {
		t.Fatal(err)
	}
	h.run(8)
	st := h.state()
	if st.Gen != 2 || st.Phase != phaseResealed {
		t.Fatalf("state %+v", st)
	}
	for _, p := range h.peers {
		if g, _ := p.keys.Current(); g != 2 {
			t.Fatalf("%s at %d", p.id, g)
		}
	}
	if g, _ := h.c.Keys.Current(); g != 2 || h.c.Keys.MACFloor() != 2 {
		t.Fatalf("coordinator at %d floor %d", g, h.c.Keys.MACFloor())
	}
	if len(h.cm.pendingRequests(st)) != 0 {
		t.Fatal("served request left pending")
	}
}

// Finding 1 and 5: two coordinators start generation 2 with different keys.
// The number is never switched with a key some server lacks; the rotation
// restarts with a new number, and no delivery of generation 2 is deleted.
func TestConcurrentStartsRestartWithNewGeneration(t *testing.T) {
	h := newRotHarness(t)
	n2 := h.addPeer("n2")
	h.addPeer("n3")
	_ = h.cm.RequestRotation("first")
	h.tick() // n1 starts generation 2 with KA
	h.follow(n2)
	ka := h.state().KeyID
	if _, id, _ := n2.keys.Key(2); id != ka {
		t.Fatal("n2 did not take KA")
	}
	// Another coordinator (stale view) started generation 2 with KB, and its
	// write won last-writer-wins on the distributing field.
	kb := keyring.Generate()
	kbID := keyring.KeyID(kb)
	for _, n := range h.nm.List() {
		if err := h.cm.deliver(n, 2, kbID, kb); err != nil {
			t.Fatal(err)
		}
	}
	_ = h.cm.savePhase(2, phaseDistributing, phaseRec{KeyID: kbID, At: time.Now().UTC(), By: "n9", Floor: 1})
	h.tick()
	st := h.state()
	if st.Gen != 3 || st.Phase != phaseDistributing {
		t.Fatalf("no restart with a new number: %+v", st)
	}
	d2 := h.deliveries(2)
	if len(d2) == 0 {
		t.Fatal("deliveries of generation 2 were deleted")
	}
	h.run(8)
	st = h.state()
	if st.Gen != 3 || st.Phase != phaseResealed {
		t.Fatalf("restarted rotation did not finish: %+v", st)
	}
	for _, k := range []*keyring.Keyring{h.c.Keys, n2.keys, h.peers["n3"].keys} {
		if g, _ := k.Current(); g != 3 {
			t.Fatalf("server at generation %d", g)
		}
	}
	// Nobody ever made generation 2 current.
	if _, id, _ := h.c.Keys.Key(2); id != ka {
		t.Fatal("coordinator's generation 2 key changed")
	}
}

// Phases are separate fields: a stale "distributing" write for the same
// generation never takes back a switch.
func TestPhasesAreMonotonic(t *testing.T) {
	h := newRotHarness(t)
	h.addPeer("n2")
	_ = h.cm.RequestRotation("test")
	h.run(2)
	st := h.state()
	if st.rank() < rankOf(phaseSwitched) {
		t.Fatalf("not switched: %+v", st)
	}
	_ = h.cm.savePhase(st.Gen, phaseDistributing, phaseRec{KeyID: keyring.KeyID(keyring.Generate()), At: time.Now().UTC(), By: "n9"})
	if s := h.state(); s.rank() < rankOf(phaseSwitched) || s.KeyID != st.KeyID {
		t.Fatalf("stale write undid the switch: %+v", s)
	}
}

// Finding 8: a server that already received the new key is removed (its
// request may have been lost): the rotation restarts without it.
func TestRemovedRecipientRestarts(t *testing.T) {
	h := newRotHarness(t)
	h.addPeer("n2")
	n3 := h.addPeer("n3")
	_ = h.cm.RequestRotation("first")
	h.tick()
	h.follow(n3)
	if _, ok := h.deliveries(2)["n3"]; !ok {
		t.Fatal("n3 got no delivery")
	}
	_ = h.nm.Collection().Patch("n3", map[string]any{"removed": true})
	delete(h.peers, "n3")
	h.tick()
	st := h.state()
	if st.Gen != 3 {
		t.Fatalf("no restart after a recipient was removed: %+v", st)
	}
	if _, ok := h.deliveries(3)["n3"]; ok {
		t.Fatal("the removed server got the restarted key")
	}
	h.run(8)
	if st := h.state(); st.Gen != 3 || st.Phase != phaseResealed {
		t.Fatalf("not finished: %+v", st)
	}
	if _, _, ok := n3.keys.Key(3); ok {
		t.Fatal("removed server holds the final key")
	}
}

// Finding 3: a server lacking a generation after distribution (joined
// through a server without it, or restored from an old disk) still gets it.
func TestHealAfterSwitch(t *testing.T) {
	h := newRotHarness(t)
	h.addPeer("n2")
	_ = h.cm.RequestRotation("test")
	h.run(8)
	st := h.state()
	if st.Phase != phaseResealed {
		t.Fatalf("not finished: %+v", st)
	}
	late := h.addPeer("n4") // reports generation 1 only
	h.tick()
	if kid := h.deliveries(st.Gen)["n4"]; kid != st.KeyID {
		t.Fatalf("no delivery for the late server: %q", kid)
	}
	h.follow(late)
	h.run(2)
	if g, _ := late.keys.Current(); g != st.Gen {
		t.Fatalf("late server at %d", g)
	}
	// A server that lost the key (old disk image) takes it back from its
	// delivery; without one it says what it waits for.
	k2, _ := keyring.New(h.c.Keys.Root())
	h.c.Keys = k2
	h.cm.followRotation(st, map[int]string{st.Gen: st.KeyID})
	if g, _ := k2.Current(); g != st.Gen {
		t.Fatalf("server did not recover the key from its delivery: at %d", g)
	}
	k3, _ := keyring.New(h.c.Keys.Root())
	h.c.Keys = k3
	_ = h.c.Store.Delete(colDelivery, deliveryID(st.Gen, st.KeyID, "n1"))
	h.cm.followRotation(st, map[int]string{st.Gen: st.KeyID})
	if !strings.Contains(h.cm.KeyStatus().Message, "lacks the key") {
		t.Fatalf("missing key not reported: %q", h.cm.KeyStatus().Message)
	}
}

// Finding 6: re-sealing does not wait for the server that wrote "done".
func TestAnyCoordinatorReseals(t *testing.T) {
	h := newRotHarness(t)
	h.addPeer("n2")
	_ = h.cm.RequestRotation("test")
	for i := 0; i < 8 && h.state().rank() < rankOf(phaseDone); i++ {
		h.tick()
		h.follow(h.peers["n2"])
	}
	st := h.state()
	if st.Phase != phaseDone {
		t.Fatalf("state %+v", st)
	}
	// "done" was written by n2, which is online but no longer coordinates.
	_ = h.cm.savePhase(st.Gen, phaseDone, phaseRec{KeyID: st.KeyID, At: time.Now().UTC(), By: "n2"})
	h.tick()
	if s := h.state(); s.Phase != phaseResealed {
		t.Fatalf("coordinator did not re-seal: %+v", s)
	}
}

// Finding 2: no rotation starts while an update runs; servers without box
// keys block it with a clear message.
func TestRotationWaitsForUpdatesAndOldServers(t *testing.T) {
	h := newRotHarness(t)
	h.addPeer("n2")
	busy := "update plan p1"
	h.cm.UpdateBusy = func() string { return busy }
	_ = h.cm.RequestRotation("test")
	h.run(2)
	if _, has, _ := h.cm.loadRotation(); has {
		t.Fatal("rotation started during an update")
	}
	if !strings.Contains(h.cm.KeyStatus().Message, "running update") {
		t.Fatalf("status: %+v", h.cm.KeyStatus())
	}
	busy = ""
	_ = h.nm.Collection().Put("old", nodes.Node{ID: "old", Name: "old", LastSeen: time.Now().UTC()})
	h.run(2)
	if _, has, _ := h.cm.loadRotation(); has {
		t.Fatal("rotation started with a server that cannot receive the key")
	}
	if !strings.Contains(h.cm.KeyStatus().Message, "update every server first") {
		t.Fatalf("status: %+v", h.cm.KeyStatus())
	}
	_ = h.nm.Collection().Patch("old", map[string]any{"removed": true})
	h.run(8)
	if st := h.state(); st.Phase != phaseResealed {
		t.Fatalf("rotation did not run once unblocked: %+v", st)
	}
	if rotated, busy := h.cm.Rotated(); !rotated || busy != "" {
		t.Fatalf("Rotated() = %v %q", rotated, busy)
	}
}

// Finding 3: joiners without key generations are refused as soon as a key is
// pending or any rotation exists, not only once the current generation moved.
func TestOldJoinerRefusedDuringRotation(t *testing.T) {
	h := newRotHarness(t)
	h.addPeer("n2")
	old := JoinRequest{NodeID: "x"}
	if err := h.cm.joinKeyGuard(old); err != nil {
		t.Fatalf("refused before any rotation: %v", err)
	}
	_ = h.cm.RequestRotation("test")
	h.tick() // distributing: a pending key exists, current is still 1
	if g, _ := h.c.Keys.Current(); g != 1 {
		t.Fatal("switched too early for this test")
	}
	if err := h.cm.joinKeyGuard(old); err == nil {
		t.Fatal("older joiner admitted while a key is pending")
	}
	if err := h.cm.joinKeyGuard(JoinRequest{NodeID: "y", KeyGenerations: true}); err != nil {
		t.Fatal(err)
	}
}

// Re-seal failures are reported, not hidden behind "done".
func TestResealFailuresReported(t *testing.T) {
	h := newRotHarness(t)
	sealed, _ := h.c.Keys.Seal([]byte("x"), []byte("secret:other-id"))
	_ = h.c.Store.Put("secrets", "s1", map[string]any{"id": "s1", "sealed": sealed})
	h.c.Register(resealSecrets{h.c})
	_ = h.cm.RequestRotation("test")
	h.run(8)
	ks := h.cm.KeyStatus()
	if ks.Phase != "done" || ks.Reseal == nil || ks.Reseal.Failed != 1 || !strings.Contains(ks.Warning, "could not be opened") {
		t.Fatalf("status %+v", ks)
	}
}

type resealSecrets struct{ c *core.Core }

func (resealSecrets) Name() string                { return "secrets-test" }
func (resealSecrets) Init(*core.Core) error       { return nil }
func (resealSecrets) Start(context.Context) error { return nil }
func (resealSecrets) Stop(context.Context) error  { return nil }
func (r resealSecrets) Reseal(ctx context.Context, shared bool) (core.ResealStats, error) {
	return r.c.ResealFields(ctx, shared, core.SealedField{Col: "secrets", Field: "sealed", AD: core.ADField("secret:", "id")})
}
