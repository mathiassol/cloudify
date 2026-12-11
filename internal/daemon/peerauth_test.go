package daemon

import (
	"crypto/tls"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/nodes"
)

// TestRemovedServerIsRefused: a removed server still holds the cluster CA
// key; neither its own certificate nor one it mints for a new id (or for
// another member's id) gets it back in.
func TestRemovedServerIsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("cluster integration test")
	}
	a := startNode(t, nodeCfg(t, "pina"))
	b := joinNode(t, a, "pinb")
	ca := a.n.Core.Module("cluster").(*cluster.Module)
	waitFor(t, "b connected to a", 15*time.Second, func() bool { return ca.Connected("pinb") })
	an := a.n.Core.Module("nodes").(*nodes.Module)
	bPin := b.n.Core.Module("cluster").(*cluster.Module).PKI().OwnKeyPin()
	if n, _ := an.Get("pinb"); n.CertKey == "" || n.CertKey != bPin {
		t.Fatalf("pin of b on a: %q, b's own: %q", n.CertKey, bPin)
	}

	keys := filepath.Join(b.cfg.DataDir, "keys")
	read := func(n string) []byte {
		raw, err := os.ReadFile(filepath.Join(keys, n))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	pki := b.n.Core.Module("cluster").(*cluster.Module).PKI()
	mint := func(id string) tls.Certificate {
		keyPEM, pub, err := cluster.NewNodeKey()
		if err != nil {
			t.Fatal(err)
		}
		certPEM, err := cluster.IssueNodeCert(pki.CACert, pki.CAKey, id, pub, nil)
		if err != nil {
			t.Fatal(err)
		}
		c, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	own, err := tls.X509KeyPair(read("node.crt"), read("node.key"))
	if err != nil {
		t.Fatal(err)
	}
	status := func(c tls.Certificate) int {
		cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, Certificates: []tls.Certificate{c}, MinVersion: tls.VersionTLS13}}}
		resp, err := cl.Post("https://"+a.cfg.PeerListen+"/peer/dial", "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if s := status(own); s == http.StatusForbidden {
		t.Fatal("a member was refused")
	}
	if s := status(mint("pinb")); s != http.StatusForbidden {
		t.Fatalf("a certificate with another key for b: %d", s)
	}
	if err := an.Collection().Patch("pinb", map[string]any{"removed": true}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []tls.Certificate{own, mint("pinx"), mint("pina")} {
		if s := status(c); s != http.StatusForbidden {
			t.Fatalf("removed server got in: %d", s)
		}
	}
}
