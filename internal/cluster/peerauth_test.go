package cluster

import (
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/mathiassol/cloudify/internal/nodes"
)

func TestPeerAllowed(t *testing.T) {
	const pin, other = "aaaa", "bbbb"
	cases := []struct {
		name        string
		n           nodes.Node
		known, boot bool
		pin         string
		ok          bool
	}{
		{"member with matching pin", nodes.Node{ID: "a", CertKey: pin}, true, false, pin, true},
		{"member of an older version (no pin)", nodes.Node{ID: "a"}, true, false, other, true},
		{"key differs from the pin", nodes.Node{ID: "a", CertKey: pin}, true, false, other, false},
		{"removed", nodes.Node{ID: "a", CertKey: pin, Removed: true}, true, false, pin, false},
		{"removed, older record", nodes.Node{ID: "a", Removed: true}, true, false, pin, false},
		{"unknown id (minted with the CA key)", nodes.Node{}, false, false, pin, false},
		{"unknown id while this server bootstraps", nodes.Node{}, false, true, pin, true},
		{"removed while bootstrapping is still refused", nodes.Node{ID: "a", Removed: true}, true, true, pin, false},
	}
	for _, c := range cases {
		err := peerAllowed("a", c.pin, c.n, c.known, c.boot)
		if (err == nil) != c.ok {
			t.Errorf("%s: got %v", c.name, err)
		}
	}
}

// TestKeyPinMatchesJoin: the pin recorded at join (from the bare public
// key) equals the pin of the certificate issued for that key, and the
// node's own pin.
func TestKeyPinMatchesJoin(t *testing.T) {
	keys := t.TempDir()
	if err := Bootstrap(keys, "n1", "test"); err != nil {
		t.Fatal(err)
	}
	p, err := LoadPKI(keys, "n1")
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := NewNodeKey()
	if err != nil {
		t.Fatal(err)
	}
	certPEM, err := IssueNodeCert(p.CACert, p.CAKey, "n2", pub, nil)
	if err != nil {
		t.Fatal(err)
	}
	blk, _ := pem.Decode(certPEM)
	cert, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := KeyPin(cert), publicKeyPin(pub); got == "" || got != want {
		t.Fatalf("pin of the certificate %q, of the key %q", got, want)
	}
	own := p.OwnKeyPin()
	if own == "" || own == KeyPin(cert) {
		t.Fatalf("own pin %q", own)
	}
}
