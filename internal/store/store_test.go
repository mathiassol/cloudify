package store

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

type user struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
	Age   int    `json:"age,omitempty"`
}

func mem(t *testing.T, id string) *Store {
	t.Helper()
	s, err := OpenMemory(id + fmt.Sprint(rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	s.nodeID = id
	t.Cleanup(func() { s.Close() })
	return s
}

// sync pulls everything b has that a lacks.
func syncInto(t *testing.T, a, b *Store) {
	t.Helper()
	vv, err := a.VersionVector()
	if err != nil {
		t.Fatal(err)
	}
	ch, err := b.ChangesSince(vv, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Apply(ch); err != nil {
		t.Fatal(err)
	}
}

func TestPutGet(t *testing.T) {
	s := mem(t, "a")
	users := NewCollection[user](s, "users")
	if err := users.Put("u1", user{ID: "u1", Name: "alex", Email: "a@x"}); err != nil {
		t.Fatal(err)
	}
	u, ok, err := users.Get("u1")
	if err != nil || !ok || u.Name != "alex" || u.Email != "a@x" {
		t.Fatalf("got %+v %v %v", u, ok, err)
	}
	// Removing a field clears it.
	if err := users.Put("u1", user{ID: "u1", Name: "alex"}); err != nil {
		t.Fatal(err)
	}
	u, _, _ = users.Get("u1")
	if u.Email != "" {
		t.Fatalf("email not cleared: %+v", u)
	}
	found, err := users.FindBy("name", "alex")
	if err != nil || len(found) != 1 {
		t.Fatalf("findby: %v %v", found, err)
	}
}

func TestLWWPerField(t *testing.T) {
	a, b := mem(t, "a"), mem(t, "b")
	ua, ub := NewCollection[user](a, "users"), NewCollection[user](b, "users")
	ua.Put("u1", user{ID: "u1", Name: "alex", Age: 30})
	syncInto(t, b, a)
	// Concurrent edits to different fields both survive.
	ua.Patch("u1", map[string]any{"name": "alexander"})
	ub.Patch("u1", map[string]any{"age": 31})
	syncInto(t, a, b)
	syncInto(t, b, a)
	x, _, _ := ua.Get("u1")
	y, _, _ := ub.Get("u1")
	if x != y || x.Name != "alexander" || x.Age != 31 {
		t.Fatalf("diverged: %+v vs %+v", x, y)
	}
	// Concurrent edits to the same field: later HLC wins everywhere.
	ua.Patch("u1", map[string]any{"name": "first"})
	ub.Patch("u1", map[string]any{"name": "second"})
	syncInto(t, a, b)
	syncInto(t, b, a)
	x, _, _ = ua.Get("u1")
	y, _, _ = ub.Get("u1")
	if x.Name != y.Name {
		t.Fatalf("same-field conflict diverged: %q vs %q", x.Name, y.Name)
	}
}

func TestTombstone(t *testing.T) {
	a, b := mem(t, "a"), mem(t, "b")
	ua := NewCollection[user](a, "users")
	ua.Put("u1", user{ID: "u1", Name: "alex", Email: "old@x"})
	syncInto(t, b, a)
	ua.Delete("u1")
	syncInto(t, b, a)
	if _, ok, _ := NewCollection[user](b, "users").Get("u1"); ok {
		t.Fatal("delete not replicated")
	}
	if l, _ := ua.List(); len(l) != 0 {
		t.Fatal("deleted doc listed")
	}
	// Re-create with same id revives without stale fields.
	ua.Put("u1", user{ID: "u1", Name: "new"})
	syncInto(t, b, a)
	u, ok, _ := NewCollection[user](b, "users").Get("u1")
	if !ok || u.Name != "new" || u.Email != "" {
		t.Fatalf("revive: %+v %v", u, ok)
	}
}

func TestLocalNotReplicated(t *testing.T) {
	a, b := mem(t, "a"), mem(t, "b")
	a.Put("local.secrets", "s1", map[string]any{"v": "x"})
	a.Put("users", "u1", map[string]any{"name": "y"})
	syncInto(t, b, a)
	if _, ok, _ := b.GetRaw("local.secrets", "s1"); ok {
		t.Fatal("local collection replicated")
	}
	if _, ok, _ := b.GetRaw("users", "u1"); !ok {
		t.Fatal("cluster collection not replicated")
	}
	if _, err := b.Apply([]Change{{Col: "local.x", ID: "1", Field: "f", Value: json.RawMessage("1"), HLC: 1, Origin: "a"}}); err == nil {
		t.Fatal("remote write to local collection accepted")
	}
}

func TestSyncDelta(t *testing.T) {
	a, b := mem(t, "a"), mem(t, "b")
	for i := 0; i < 10; i++ {
		a.Put("users", fmt.Sprint(i), map[string]any{"n": i})
	}
	syncInto(t, b, a)
	vv, _ := b.VersionVector()
	ch, _ := a.ChangesSince(vv, 0)
	if len(ch) != 0 {
		t.Fatalf("expected empty delta, got %d", len(ch))
	}
	a.Put("users", "x", map[string]any{"n": 99})
	ch, _ = a.ChangesSince(vv, 0)
	if len(ch) != 1 {
		t.Fatalf("expected 1 change, got %d", len(ch))
	}
	// Limited batches are valid prefixes.
	c := mem(t, "c")
	for {
		vv, _ := c.VersionVector()
		ch, _ := a.ChangesSince(vv, 3)
		if len(ch) == 0 {
			break
		}
		c.Apply(ch)
	}
	if l, _ := c.ListRaw("users"); len(l) != 11 {
		t.Fatalf("batched sync got %d docs", len(l))
	}
}

// A background rewrite (re-seal after a key rotation) loses to a genuine
// edit made concurrently on another server, in either arrival order, and
// still replicates when nothing competes.
func TestSwapFieldsLosesToConcurrentEdits(t *testing.T) {
	a, b, c := mem(t, "a"), mem(t, "b"), mem(t, "c")
	a.Put("secrets", "s1", map[string]any{"sealed": "v1", "name": "x"})
	a.Put("secrets", "s2", map[string]any{"sealed": "w1"})
	syncInto(t, b, a)
	syncInto(t, c, a)
	old := func(s *Store, id string) json.RawMessage {
		raw, _, _ := s.GetRaw("secrets", id)
		var d map[string]json.RawMessage
		_ = json.Unmarshal(raw, &d)
		return d["sealed"]
	}
	// b rewrites both values; c edits s1 at the same moment.
	n, err := b.SwapFields([]Swap{{Col: "secrets", ID: "s1", Field: "sealed", Old: old(b, "s1"), New: "v1-resealed"},
		{Col: "secrets", ID: "s2", Field: "sealed", Old: old(b, "s2"), New: "w1-resealed"}})
	if err != nil || n != 2 {
		t.Fatalf("swap: %d %v", n, err)
	}
	// b's own clock did not move backwards: its next real write is newer.
	c.Put("secrets", "s1", map[string]any{"sealed": "v2-by-user"})
	syncInto(t, a, c)
	syncInto(t, a, b)
	syncInto(t, c, b)
	syncInto(t, b, c)
	for _, s := range []*Store{a, b, c} {
		var d struct{ Sealed string }
		raw, _, _ := s.GetRaw("secrets", "s1")
		_ = json.Unmarshal(raw, &d)
		if d.Sealed != "v2-by-user" {
			t.Fatalf("%s: the rewrite beat a real edit: %q", s.nodeID, d.Sealed)
		}
		raw, _, _ = s.GetRaw("secrets", "s2")
		_ = json.Unmarshal(raw, &d)
		if d.Sealed != "w1-resealed" {
			t.Fatalf("%s: the uncontested rewrite did not replicate: %q", s.nodeID, d.Sealed)
		}
	}
	// Even an edit with exactly the rewrite's timestamp wins the tie.
	h, _, _ := a.FieldHLC("secrets", "s2", "sealed")
	if _, err := a.Apply([]Change{{Col: "secrets", ID: "s2", Field: "sealed", Value: json.RawMessage(`"tie"`), HLC: h, Origin: "zz"}}); err != nil {
		t.Fatal(err)
	}
	if v := old(a, "s2"); string(v) != `"tie"` {
		t.Fatalf("tie went to the rewrite: %s", v)
	}
	// A later real write on b itself still wins over its own rewrite.
	b.Put("secrets", "s2", map[string]any{"sealed": "w2"})
	if v := old(b, "s2"); string(v) != `"w2"` {
		t.Fatalf("b's own edit lost: %s", v)
	}
}

func TestConvergenceRandomized(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	nodes := []*Store{mem(t, "n1"), mem(t, "n2"), mem(t, "n3")}
	cols := []string{"users", "pods"}
	fields := []string{"a", "b", "c"}
	for i := 0; i < 500; i++ {
		n := nodes[rng.Intn(len(nodes))]
		col := cols[rng.Intn(len(cols))]
		id := fmt.Sprint(rng.Intn(8))
		switch r := rng.Intn(10); {
		case r == 0:
			n.Delete(col, id)
		case r < 8:
			n.Put(col, id, map[string]any{fields[rng.Intn(3)]: rng.Intn(1000)})
		default:
			// random partial sync between two nodes, possibly with small batches
			x, y := nodes[rng.Intn(3)], nodes[rng.Intn(3)]
			if x != y {
				vv, _ := x.VersionVector()
				ch, _ := y.ChangesSince(vv, 1+rng.Intn(5))
				x.Apply(ch)
			}
		}
	}
	for round := 0; round < 2; round++ {
		for _, x := range nodes {
			for _, y := range nodes {
				if x != y {
					syncInto(t, x, y)
				}
			}
		}
	}
	for _, col := range cols {
		ref, _ := nodes[0].ListRaw(col)
		for _, n := range nodes[1:] {
			got, _ := n.ListRaw(col)
			if fmt.Sprint(docsStr(ref)) != fmt.Sprint(docsStr(got)) {
				t.Fatalf("%s diverged:\n%v\n%v", col, docsStr(ref), docsStr(got))
			}
		}
	}
}

func docsStr(d []Doc) []string {
	out := make([]string, len(d))
	for i, x := range d {
		out[i] = x.ID + "=" + string(x.JSON)
	}
	return out
}

func TestHLCMonotonic(t *testing.T) {
	c := &Clock{now: func() int64 { return 1000 }}
	a := c.Now()
	b := c.Now()
	if b <= a {
		t.Fatal("not monotonic")
	}
	c.Observe(makeHLC(5000, 3))
	if d := c.Now(); d <= makeHLC(5000, 3) {
		t.Fatal("observe ignored")
	}
}

// A background write after a delete must not bring the document back, on
// this node or on a peer that receives both changes.
func TestPatchLiveDoesNotRevive(t *testing.T) {
	a, b := mem(t, "a"), mem(t, "b")
	users := NewCollection[user](a, "users")
	if err := users.Put("u1", user{ID: "u1", Name: "x"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := users.PatchLive("u1", map[string]any{"age": 3}); err != nil || !ok {
		t.Fatalf("patch live doc: %v %v", ok, err)
	}
	if err := users.Delete("u1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := users.PatchLive("u1", map[string]any{"age": 4}); err != nil || ok {
		t.Fatalf("patched a deleted doc: %v %v", ok, err)
	}
	if ok, _ := users.PatchLive("nope", map[string]any{"age": 1}); ok {
		t.Fatal("patched a missing doc")
	}
	if _, ok, _ := users.Get("u1"); ok {
		t.Fatal("deleted doc came back")
	}
	syncInto(t, b, a)
	if _, ok, _ := NewCollection[user](b, "users").Get("u1"); ok {
		t.Fatal("peer sees the deleted doc")
	}
	// Large integers survive a round trip as raw JSON.
	users2 := NewCollection[map[string]any](a, "big")
	_ = users2.Put("x", map[string]any{"id": "x"})
	if _, err := users2.PatchLive("x", map[string]any{"gen": json.RawMessage("117728408495980545")}); err != nil {
		t.Fatal(err)
	}
	raw, _, _ := a.GetRaw("big", "x")
	var v struct {
		Gen int64 `json:"gen"`
	}
	_ = json.Unmarshal(raw, &v)
	if v.Gen != 117728408495980545 {
		t.Fatalf("gen = %d", v.Gen)
	}
}

func TestExportImportDocs(t *testing.T) {
	a, b := mem(t, "a"), mem(t, "b")
	users := NewCollection[user](a, "users")
	_ = users.Put("u1", user{ID: "u1", Name: "Ann", Age: 3})
	_ = users.Put("u2", user{ID: "u2", Name: "Bob"})
	_ = users.Delete("u2")
	_ = a.Put("local.x", "k", map[string]any{"v": 1})
	_ = a.Put("big", "x", map[string]any{"gen": json.RawMessage("117728408495980545")})
	docs, err := a.ExportDocs(func(col string) bool { return col != "local.x" })
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 2 {
		t.Fatalf("exported %d docs, want 2 (deleted and excluded left out): %+v", len(docs), docs)
	}
	for _, d := range docs {
		if err := b.ImportDoc(d.Col, d.ID, d.JSON); err != nil {
			t.Fatal(err)
		}
	}
	u, ok, _ := NewCollection[user](b, "users").Get("u1")
	if !ok || u.Name != "Ann" || u.Age != 3 {
		t.Fatalf("imported user %+v %v", u, ok)
	}
	raw, _, _ := b.GetRaw("big", "x")
	if !strings.Contains(string(raw), "117728408495980545") {
		t.Fatalf("number changed: %s", raw)
	}
}
