package recovery

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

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

func TestKeep(t *testing.T) {
	for col, want := range map[string]bool{"users": true, "pods": true, "secrets": true, "backup_destinations": true,
		"settings": true, "local.secrets": false, "nodes": false, "join_tokens": false, "snapshots": false} {
		if Keep(col) != want {
			t.Errorf("Keep(%q) = %v", col, !want)
		}
	}
}
