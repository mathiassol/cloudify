package recovery

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/store"
)

func sample() *Bundle {
	return &Bundle{Format: 1, CreatedAt: time.Now().UTC(), ClusterName: "home", MasterKey: []byte("0123456789abcdef0123456789abcdef"),
		CACert: []byte("cert"), CAKey: []byte("key"),
		Docs:    []store.ExportedDoc{{Col: "users", ID: "u1", JSON: json.RawMessage(`{"id":"u1","gen":117728408495980545}`)}},
		Servers: []Server{{ID: "n1", Name: "a"}}}
}

func TestSealOpen(t *testing.T) {
	data, err := Seal(sample(), "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Open(data, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if b.ClusterName != "home" || len(b.Docs) != 1 || string(b.Docs[0].JSON) != `{"id":"u1","gen":117728408495980545}` {
		t.Fatalf("round trip: %+v", b)
	}
	if _, err := Open(data, "wrong horse battery"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	tampered := append([]byte(nil), data...)
	tampered[len(tampered)-5] ^= 1
	if _, err := Open(tampered, "correct horse battery"); err == nil {
		t.Fatal("tampered file opened")
	}
	// The header is authenticated too.
	hdr := append([]byte(nil), data...)
	i := len(magic) + 10
	hdr[i] ^= 1
	if _, err := Open(hdr, "correct horse battery"); err == nil {
		t.Fatal("file with a changed header opened")
	}
	if _, err := Open([]byte("hello"), "x"); err == nil {
		t.Fatal("garbage accepted")
	}
	if _, err := Seal(sample(), "short"); err == nil {
		t.Fatal("short passphrase accepted")
	}
}

// A recovery file carries every key generation: the rebuilt cluster opens
// values sealed before and after a rotation.
func TestRecoveryCarriesKeyGenerations(t *testing.T) {
	k, _ := keyring.New(keyring.Generate())
	old, _ := k.Seal([]byte("before"), []byte("ad"))
	_ = k.AddPending(2, keyring.Generate())
	_ = k.Promote(2)
	cur, _ := k.Seal([]byte("after"), []byte("ad"))
	// A rotation in progress: other servers may already seal with 3.
	g3 := keyring.Generate()
	_ = k.AddPending(3, g3)
	elsewhere, _ := keyring.New(keyring.Generate())
	_ = elsewhere.AddPending(3, g3)
	_ = elsewhere.Promote(3)
	pend, _ := elsewhere.Seal([]byte("pending"), []byte("ad"))
	b := sample()
	ca := t.TempDir()
	if err := cluster.Bootstrap(ca, "n1", "home"); err != nil {
		t.Fatal(err)
	}
	b.CACert, _ = os.ReadFile(filepath.Join(ca, "ca.crt"))
	b.CAKey, _ = os.ReadFile(filepath.Join(ca, "ca.key"))
	ks := k.Export()
	b.Keys, b.MasterKey, b.Format = &ks, k.Master(), FormatFor(ks)
	if b.Format != 2 || FormatFor(keyring.Export{Generations: ks.Generations[:1]}) != 1 {
		t.Fatal("a file with several generations must use format 2 (older versions refuse it)")
	}
	data, err := Seal(b, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Open(data, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := WriteKeys(got, dir); err != nil {
		t.Fatal(err)
	}
	r, err := keyring.LoadOrCreate(filepath.Join(dir, "keys", "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	for sealed, want := range map[string]string{old: "before", cur: "after", pend: "pending"} {
		if p, err := r.Open(sealed, []byte("ad")); err != nil || string(p) != want {
			t.Fatalf("restored keyring: %q %v", p, err)
		}
	}
	if g, _ := r.Current(); g != 2 {
		t.Fatalf("restored current generation %d", g)
	}
	if p, _ := r.Pending(); p != 0 {
		t.Fatal("the rebuilt cluster must not keep a rotation's pending key as pending")
	}
	if !Keep("users") || Keep("key_rotations") || Keep("key_rotation_requests") || Keep("key_deliveries") {
		t.Fatal("rotation progress must not be restored")
	}
}

func TestKeep(t *testing.T) {
	for col, want := range map[string]bool{"users": true, "pods": true, "secrets": true, "backup_destinations": true,
		"settings": true, "local.secrets": false, "nodes": false, "join_tokens": false, "snapshots": false} {
		if Keep(col) != want {
			t.Errorf("Keep(%q) = %v", col, !want)
		}
	}
}
