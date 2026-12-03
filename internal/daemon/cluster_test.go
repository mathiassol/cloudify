package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/mesh"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/snapshots"
)

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

type testNode struct {
	n    *Node
	cfg  core.Config
	stop context.CancelFunc
}

func startNode(t *testing.T, cfg core.Config) *testNode {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	n, err := Build(cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Core.Init(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := n.Core.Start(ctx); err != nil {
		t.Fatal(err)
	}
	tn := &testNode{n: n, cfg: cfg, stop: cancel}
	t.Cleanup(func() { tn.shutdown() })
	return tn
}

func (tn *testNode) shutdown() {
	if tn.stop == nil {
		return
	}
	tn.stop()
	ctx, c := context.WithTimeout(context.Background(), 5*time.Second)
	defer c()
	tn.n.Core.Stop(ctx)
	tn.n.Core.Store.Close()
	tn.stop = nil
}

func nodeCfg(t *testing.T, id string) core.Config {
	peer := freeAddr(t)
	return core.Config{NodeID: id, NodeName: id, DataDir: filepath.Join(t.TempDir(), id), Listen: freeAddr(t),
		PeerListen: peer, AdvertiseAddrs: []string{peer}}
}

func joinToken(t *testing.T, n *Node) string {
	tok := ids.Secret(cluster.JoinTokenPrefix, 20)
	cm := n.Core.Module("cluster").(*cluster.Module)
	_ = cm
	if err := n.Core.Store.Put("join_tokens", tokenHash(tok), map[string]any{
		"id": tokenHash(tok), "createdAt": time.Now().UTC(), "expiresAt": time.Now().Add(time.Hour).UTC()}); err != nil {
		t.Fatal(err)
	}
	return tok
}

func joinNode(t *testing.T, via *testNode, id string) *testNode {
	t.Helper()
	cfg := nodeCfg(t, id)
	cm := via.n.Core.Module("cluster").(*cluster.Module)
	wgPub, err := mesh.PrepareJoin(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cluster.Join(context.Background(), cluster.JoinOptions{Token: joinToken(t, via.n), CAFP: cm.PKI().CAFingerprint(),
		Peers: []string{via.cfg.PeerListen}, NodeID: id, Name: id, Addresses: cfg.AdvertiseAddrs, WGPublicKey: wgPub})
	if err != nil {
		t.Fatalf("join %s: %v", id, err)
	}
	keys := filepath.Join(cfg.DataDir, "keys")
	b := res.Bundle
	if err := cluster.WriteJoined(keys, []byte(b.CACert), []byte(b.CAKey), []byte(b.NodeCert), res.NodeKey); err != nil {
		t.Fatal(err)
	}
	mk, _ := base64.StdEncoding.DecodeString(b.MasterKey)
	if err := keyring.Save(filepath.Join(keys, "master.key"), mk); err != nil {
		t.Fatal(err)
	}
	if n, ok := via.n.Core.Module("nodes").(*nodes.Module).Get(id); !ok || n.WGPublicKey != wgPub {
		t.Fatalf("join did not record the mesh key: %+v", n)
	}
	cfg.SubnetIndex = b.SubnetIndex
	return startNode(t, cfg)
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func hasUser(n *Node, name string) bool {
	l, _ := n.Core.Store.FindBy("users", "username", name)
	return len(l) == 1
}

func TestClusterJoinReplicateSurviveNodeLoss(t *testing.T) {
	if testing.Short() {
		t.Skip("cluster integration test")
	}
	a := startNode(t, nodeCfg(t, "nodea"))
	if _, err := a.n.Auth.CreateUser(auth.CreateUserInput{Username: "owner", Password: "correct horse battery", Owner: true}); err != nil {
		t.Fatal(err)
	}
	b := joinNode(t, a, "nodeb")
	waitFor(t, "owner replicated to b", 15*time.Second, func() bool { return hasUser(b.n, "owner") })

	// Writes on b reach a.
	if _, err := b.n.Auth.CreateUser(auth.CreateUserInput{Username: "friend", Password: "0123456789ab"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "friend replicated to a", 15*time.Second, func() bool { return hasUser(a.n, "friend") })

	// Third node joins through b; everyone converges.
	c := joinNode(t, b, "nodec")
	waitFor(t, "state on c", 15*time.Second, func() bool { return hasUser(c.n, "owner") && hasUser(c.n, "friend") })
	waitFor(t, "c known to a", 15*time.Second, func() bool { _, ok, _ := a.n.Core.Store.GetRaw("nodes", "nodec"); return ok })

	// Subnets are unique.
	seen := map[string]bool{}
	for _, tn := range []*testNode{a, b, c} {
		raw, _, _ := tn.n.Core.Store.GetRaw("nodes", tn.cfg.NodeID)
		_ = raw
	}
	for _, id := range []string{"nodea", "nodeb", "nodec"} {
		var idx struct {
			SubnetIndex int `json:"subnetIndex"`
		}
		raw, _, _ := a.n.Core.Store.GetRaw("nodes", id)
		jsonDecode(raw, &idx)
		key := string(rune('0' + idx.SubnetIndex))
		if seen[key] || idx.SubnetIndex == 0 {
			t.Fatalf("duplicate/zero subnet for %s: %d", id, idx.SubnetIndex)
		}
		seen[key] = true
	}

	// Pull the plug on the original node: b and c keep replicating.
	a.shutdown()
	if _, err := c.n.Auth.CreateUser(auth.CreateUserInput{Username: "after-a-died", Password: "0123456789ab"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "write after node loss reaches b", 15*time.Second, func() bool { return hasUser(b.n, "after-a-died") })

	// The original node comes back and catches up.
	a2 := startNode(t, a.cfg)
	waitFor(t, "restarted a catches up", 20*time.Second, func() bool { return hasUser(a2.n, "after-a-died") })
}

func tokenHash(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

func jsonDecode(b []byte, v any) { _ = json.Unmarshal(b, v) }

func TestSnapshotRestoreOnPeer(t *testing.T) {
	if testing.Short() {
		t.Skip("cluster integration test")
	}
	a := startNode(t, nodeCfg(t, "snapa"))
	b := joinNode(t, a, "snapb")
	cb := b.n.Core.Module("cluster").(*cluster.Module)
	waitFor(t, "b connected to a", 15*time.Second, func() bool { return cb.Connected("snapa") })

	pb := b.n.Core.Module("pods").(*pods.Module)
	pod := pods.Pod{ID: "game", Name: "game", Node: "snapb", Image: "x", Isolation: "container", Desired: "stopped",
		Volumes: []rt.Volume{{Name: "data", Path: "/data"}}, Generation: 1}
	if err := pb.Restore(pod); err != nil {
		t.Fatal(err)
	}
	vol := filepath.Join(b.cfg.DataDir, "pods", "game", "volumes", "data", "world")
	if err := os.MkdirAll(vol, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(vol, "level.dat"), []byte("precious world"), 0o644)

	sb := b.n.Core.Module("snapshots").(*snapshots.Module)
	snap, err := sb.Take(context.Background(), "game", "manual")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Locations) != 2 {
		t.Fatalf("snapshot not copied to peer: %v", snap.Locations)
	}
	waitFor(t, "snapshot record on a", 15*time.Second, func() bool { _, ok, _ := a.n.Core.Store.GetRaw("snapshots", snap.ID); return ok })

	// Server b dies; restore the pod on a.
	b.shutdown()
	sa := a.n.Core.Module("snapshots").(*snapshots.Module)
	restored, err := sa.Restore(context.Background(), snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Node != "snapa" || restored.Desired != "running" {
		t.Fatalf("restored pod %+v", restored)
	}
	got, err := os.ReadFile(filepath.Join(a.cfg.DataDir, "pods", "game", "volumes", "data", "world", "level.dat"))
	if err != nil || string(got) != "precious world" {
		t.Fatalf("restored data: %q %v", got, err)
	}
}

func TestReplicationLatency(t *testing.T) {
	if testing.Short() {
		t.Skip("cluster integration test")
	}
	a := startNode(t, nodeCfg(t, "lata"))
	b := joinNode(t, a, "latb")
	ca := a.n.Core.Module("cluster").(*cluster.Module)
	waitFor(t, "link", 15*time.Second, func() bool { return ca.Connected("latb") })
	time.Sleep(time.Second)
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("quick%d", i)
		start := time.Now()
		if err := a.n.Core.Store.Put("users", name, map[string]any{"username": name}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "replicate "+name, 3*time.Second, func() bool { return hasUser(b.n, name) })
		t.Logf("%s replicated in %s", name, time.Since(start))
	}
}

func TestReplicationAfterBurst(t *testing.T) {
	if testing.Short() {
		t.Skip("cluster integration test")
	}
	a := startNode(t, nodeCfg(t, "bura"))
	b := joinNode(t, a, "burb")
	ca := a.n.Core.Module("cluster").(*cluster.Module)
	waitFor(t, "link", 15*time.Second, func() bool { return ca.Connected("burb") })
	for i := 0; i < 600; i++ { // a burst like pod creation + status churn
		_ = a.n.Core.Store.Put("burst", fmt.Sprint(i), map[string]any{"v": i})
	}
	start := time.Now()
	_ = a.n.Core.Store.Put("users", "last-write", map[string]any{"username": "last-write"})
	waitFor(t, "last write after burst", 2*time.Second, func() bool { return hasUser(b.n, "last-write") })
	t.Logf("last write replicated %s after a 600-write burst", time.Since(start))
}
