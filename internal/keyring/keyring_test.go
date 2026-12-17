package keyring

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealOpen(t *testing.T) {
	k, _ := New(Generate())
	s, err := k.Seal([]byte("hunter2"), []byte("secret:db"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := k.Open(s, []byte("secret:db"))
	if err != nil || string(p) != "hunter2" {
		t.Fatalf("%q %v", p, err)
	}
	if _, err := k.Open(s, []byte("secret:other")); err == nil {
		t.Fatal("AD not bound")
	}
	k2, _ := New(Generate())
	if _, err := k2.Open(s, []byte("secret:db")); err == nil {
		t.Fatal("wrong key opened")
	}
	if !k.Verify([]byte("x"), k.MAC([]byte("x"))) || k.Verify([]byte("y"), k.MAC([]byte("x"))) {
		t.Fatal("mac")
	}
}

// Generation 1 output keeps the format older versions read: untagged base64.
func TestGenerationOneIsUntagged(t *testing.T) {
	k, _ := New(Generate())
	s, _ := k.Seal([]byte("v"), nil)
	if strings.Contains(s, ".") || GenOf(s) != 1 {
		t.Fatalf("generation 1 value %q tagged", s)
	}
}

func TestGenerationsSealOpenAndMACTransition(t *testing.T) {
	dir := t.TempDir()
	k, err := LoadOrCreate(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	old, _ := k.Seal([]byte("old secret"), []byte("ad"))
	oldMAC := k.MAC([]byte("tok"))

	next := Generate()
	if err := k.SetPending(2); err == nil {
		t.Fatal("a generation that is not held became pending")
	}
	if err := k.AddPending(2, next); err != nil {
		t.Fatal(err)
	}
	// Pending: still sealing and signing with generation 1, accepting both.
	if s, _ := k.Seal([]byte("x"), nil); GenOf(s) != 1 {
		t.Fatal("pending generation used for sealing")
	}
	other, _ := New(next)
	if !k.Verify([]byte("tok"), other.MAC([]byte("tok"))) {
		t.Fatal("pending generation's MAC refused")
	}
	if err := k.Promote(2); err != nil {
		t.Fatal(err)
	}
	s2, _ := k.Seal([]byte("new secret"), []byte("ad"))
	if GenOf(s2) != 2 || !strings.HasPrefix(s2, "g2.") {
		t.Fatalf("new value %q not tagged with generation 2", s2)
	}
	for _, c := range []struct{ sealed, want string }{{old, "old secret"}, {s2, "new secret"}} {
		if p, err := k.Open(c.sealed, []byte("ad")); err != nil || string(p) != c.want {
			t.Fatalf("open %q: %q %v", c.sealed, p, err)
		}
	}
	// Transition: both MAC generations verify.
	if !k.Verify([]byte("tok"), oldMAC) || !k.Verify([]byte("tok"), k.MAC([]byte("tok"))) {
		t.Fatal("transition must accept both generations")
	}
	if err := k.SetFloor(2); err != nil {
		t.Fatal(err)
	}
	if k.Verify([]byte("tok"), oldMAC) {
		t.Fatal("old generation's MAC still accepted after the transition")
	}
	if p, err := k.Open(old, []byte("ad")); err != nil || string(p) != "old secret" {
		t.Fatal("old data must stay readable")
	}

	// Everything persists: a restart loads both generations and the state.
	k2, err := LoadOrCreate(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := k2.Current(); g != 2 || k2.MACFloor() != 2 {
		t.Fatalf("reloaded current %d floor %d", g, k2.MACFloor())
	}
	if p, err := k2.Open(old, []byte("ad")); err != nil || string(p) != "old secret" {
		t.Fatal("reloaded keyring cannot open generation 1")
	}
	if k2.Verify([]byte("tok"), oldMAC) {
		t.Fatal("reloaded keyring accepts the old MAC")
	}
	if fi, err := os.Stat(filepath.Join(dir, "master-2.key")); err != nil || (fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/') {
		t.Fatalf("generation file: %v %v", fi, err)
	}

	// Export/WriteExport rebuilds the same keyring elsewhere (join, recovery).
	dir3 := t.TempDir()
	if err := WriteExport(dir3, k2.Export()); err != nil {
		t.Fatal(err)
	}
	k3, err := LoadOrCreate(filepath.Join(dir3, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := k3.Open(old, []byte("ad")); err != nil || string(p) != "old secret" {
		t.Fatal("exported keyring cannot open generation 1")
	}
	if !bytes.Equal(k3.Master(), next) || !bytes.Equal(k3.Root(), k.Root()) {
		t.Fatal("exported keyring differs")
	}
}

// A generation number never changes its key; a restarted rotation takes a
// higher number and the abandoned pending key no longer verifies MACs.
func TestGenerationNeverReusedAndAbandonedPending(t *testing.T) {
	k, _ := New(Generate())
	a, b, c := Generate(), Generate(), Generate()
	if err := k.AddPending(2, a); err != nil {
		t.Fatal(err)
	}
	if err := k.Hold(2, b); err != ErrGenerationConflict {
		t.Fatalf("another key for generation 2: %v", err)
	}
	if err := k.AddPending(2, b); err != ErrGenerationConflict {
		t.Fatalf("another pending key for generation 2: %v", err)
	}
	if err := k.Hold(2, a); err != nil {
		t.Fatalf("holding the same key again: %v", err)
	}
	ka, _ := New(a)
	if !k.Verify([]byte("m"), ka.MAC([]byte("m"))) {
		t.Fatal("pending key not accepted")
	}
	// Restart at generation 3: 2 is abandoned, held for Open only.
	if err := k.AddPending(3, c); err != nil {
		t.Fatal(err)
	}
	if k.Verify([]byte("m"), ka.MAC([]byte("m"))) {
		t.Fatal("abandoned pending key still accepted for MACs")
	}
	if err := k.Promote(3); err != nil {
		t.Fatal(err)
	}
	if k.Verify([]byte("m"), ka.MAC([]byte("m"))) {
		t.Fatal("abandoned key accepted after the switch (it was never current here)")
	}
	if err := k.Promote(2); err == nil {
		t.Fatal("went back to a lower generation")
	}
	if h, _ := k.Highest(); h != 3 {
		t.Fatalf("highest %d", h)
	}
	// Data sealed with generation 2 elsewhere (a split cluster) still opens.
	ka2, _ := New(Generate())
	_ = ka2.AddPending(2, a)
	_ = ka2.Promote(2)
	s, _ := ka2.Seal([]byte("split"), nil)
	if p, err := k.Open(s, nil); err != nil || string(p) != "split" {
		t.Fatalf("held generation 2 does not open: %q %v", p, err)
	}
}

// Any key change moves the epoch, so cached derived keys (mesh disco) follow.
func TestEpochOnEveryChange(t *testing.T) {
	k, _ := New(Generate())
	steps := []func() error{
		func() error { return k.Hold(2, Generate()) },
		func() error { return k.SetPending(2) },
		func() error { return k.AddPending(3, Generate()) },
		func() error { return k.Promote(3) },
		func() error { return k.SetFloor(3) },
	}
	for i, step := range steps {
		e := k.Epoch()
		if err := step(); err != nil {
			t.Fatal(i, err)
		}
		if k.Epoch() == e {
			t.Fatalf("step %d did not move the epoch", i)
		}
	}
}

func TestUnknownGeneration(t *testing.T) {
	other, _ := New(Generate())
	_ = other.AddPending(2, Generate())
	_ = other.Promote(2)
	s, _ := other.Seal([]byte("x"), nil)
	k2, _ := New(Generate())
	if _, err := k2.Open(s, nil); err != ErrUnknownGeneration {
		t.Fatalf("unknown generation: %v", err)
	}
	if _, err := k2.Open("g1.abc", nil); err == nil {
		t.Fatal("malformed tag accepted")
	}
}

func TestBoxKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "box.key")
	a, err := LoadOrCreateBoxKey(p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrCreateBoxKey(p)
	if err != nil || a.Public != b.Public || a.Private != b.Private {
		t.Fatal("box key not persisted")
	}
}
