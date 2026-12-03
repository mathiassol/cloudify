package mesh

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/curve25519"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/keyring"
)

func TestSTUNResponseParse(t *testing.T) {
	txid, req := stunRequest()
	if !isSTUN(req) || len(req) != 20 {
		t.Fatal("request is not STUN")
	}
	want := netip.MustParseAddrPort("203.0.113.7:40123")
	resp := make([]byte, 20+12)
	binary.BigEndian.PutUint16(resp[0:], 0x0101)
	binary.BigEndian.PutUint16(resp[2:], 12)
	binary.BigEndian.PutUint32(resp[4:], stunMagic)
	copy(resp[8:], txid[:])
	a := resp[20:]
	binary.BigEndian.PutUint16(a[0:], 0x0020)
	binary.BigEndian.PutUint16(a[2:], 8)
	a[5] = 0x01
	binary.BigEndian.PutUint16(a[6:], want.Port()^uint16(stunMagic>>16))
	ip := want.Addr().As4()
	var mc [4]byte
	binary.BigEndian.PutUint32(mc[:], stunMagic)
	for i := range ip {
		a[8+i] = ip[i] ^ mc[i]
	}
	gotTx, got, err := parseSTUNResponse(resp)
	if err != nil || gotTx != txid || got != want {
		t.Fatalf("parse = %v %v %v; want %v", gotTx == txid, got, err, want)
	}
	if _, _, err := parseSTUNResponse(req); err == nil {
		t.Fatal("a request parsed as a response")
	}
	if _, _, err := parseSTUNResponse(resp[:24]); err == nil {
		t.Fatal("truncated response accepted")
	}
}

func TestDiscoRoundTripAndMAC(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	d := disco{Type: discoPong, TxID: newTxID(), Sender: "node-a", Observed: netip.MustParseAddrPort("198.51.100.4:51820")}
	p := d.marshal(key)
	if !isDisco(p) || isSTUN(p) {
		t.Fatal("disco classification wrong")
	}
	got, err := parseDisco(p, key)
	if err != nil || got != d {
		t.Fatalf("roundtrip = %+v %v", got, err)
	}
	if _, err := parseDisco(p, []byte("another-cluster-key-another-key!")); err == nil {
		t.Fatal("foreign cluster key accepted")
	}
	p[10] ^= 1
	if _, err := parseDisco(p, key); err == nil {
		t.Fatal("tampered packet accepted")
	}
	ping := disco{Type: discoPing, TxID: newTxID(), Sender: "b"}
	if got, err := parseDisco(ping.marshal(key), key); err != nil || got != ping {
		t.Fatalf("ping roundtrip = %+v %v", got, err)
	}
}

func TestEndpointsFor(t *testing.T) {
	got := EndpointsFor([]string{"192.168.1.5:7443", "127.0.0.1:7443", "[fd00::1]:7443", "bad"}, 51820)
	if len(got) != 1 || got[0] != "192.168.1.5:51820" {
		t.Fatalf("got %v", got)
	}
}

func testModule(t *testing.T, id string, master []byte) *Module {
	t.Helper()
	k, err := keyring.New(master)
	if err != nil {
		t.Fatal(err)
	}
	m := New()
	m.c = &core.Core{NodeID: id, Keys: k}
	m.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	m.ctx = context.Background()
	return m
}

func TestRelayToken(t *testing.T) {
	master := keyring.Generate()
	a, b := testModule(t, "a", master), testModule(t, "b", master)
	tok := a.relayToken("a", "b", time.Now().Unix())
	if from, ok := b.verifyRelayToken(tok); !ok || from != "a" {
		t.Fatalf("valid token rejected: %q %v", from, ok)
	}
	if _, ok := a.verifyRelayToken(tok); ok {
		t.Fatal("token for b accepted by a")
	}
	if _, ok := b.verifyRelayToken(a.relayToken("a", "b", time.Now().Add(-10*time.Minute).Unix())); ok {
		t.Fatal("stale token accepted")
	}
	other := testModule(t, "a", keyring.Generate())
	if _, ok := b.verifyRelayToken(other.relayToken("a", "b", time.Now().Unix())); ok {
		t.Fatal("token from another cluster accepted")
	}
	if _, ok := b.verifyRelayToken("a.x.y"); ok {
		t.Fatal("garbage accepted")
	}
}

// TestRelayCarriesPackets runs the relay over a real WebSocket.
func TestRelayCarriesPackets(t *testing.T) {
	master := keyring.Generate()
	a, b := testModule(t, "a", master), testModule(t, "b", master)
	a.bind, b.bind = newBind(a), newBind(b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		a.runRelay(ctx, "b", ws)
	}))
	defer srv.Close()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	go b.runRelay(ctx, "a", ws)
	deadline := time.Now().Add(5 * time.Second)
	for {
		a.mu.Lock()
		ready := a.relays["b"] != nil
		a.mu.Unlock()
		b.mu.Lock()
		ready = ready && b.relays["a"] != nil
		b.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("relay did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, c := range []struct {
		from, to *Module
		peer     string
	}{{b, a, "a"}, {a, b, "b"}} {
		msg := []byte("wireguard-ciphertext-" + c.peer)
		if err := c.from.relaySend(c.peer, msg); err != nil {
			t.Fatal(err)
		}
		select {
		case p := <-c.to.bind.relayIn:
			if string(p.data) != string(msg) || p.from != c.from.c.NodeID {
				t.Fatalf("got %q from %q", p.data, p.from)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("packet not delivered over the relay")
		}
	}
}

// fakeEngine connects two binds: direct UDP on loopback, or a relay that
// hands packets straight to the other bind.
type fakeEngine struct {
	self, peer string
	other      *magicBind
	direct     atomic.Pointer[netip.AddrPort]
	relayed    atomic.Int64
	directSent atomic.Int64
}

func (e *fakeEngine) onSTUN([]byte)                            {}
func (e *fakeEngine) onDisco(netip.AddrPort, []byte)           {}
func (e *fakeEngine) endpointFor(netip.AddrPort) conn.Endpoint { return &peerEndpoint{id: e.peer} }
func (e *fakeEngine) directPath(string) (netip.AddrPort, bool) {
	if ap := e.direct.Load(); ap != nil {
		e.directSent.Add(1)
		return *ap, true
	}
	return netip.AddrPort{}, false
}
func (e *fakeEngine) relaySend(_ string, pkt []byte) error {
	e.relayed.Add(1)
	e.other.injectRelay(e.self, append([]byte(nil), pkt...))
	return nil
}

type wgNode struct {
	eng  *fakeEngine
	bind *magicBind
	dev  *device.Device
	net  *netstack.Net
	ip   netip.Addr
	priv [32]byte
}

func newWGNode(t *testing.T, id, peer, ip string) *wgNode {
	t.Helper()
	n := &wgNode{eng: &fakeEngine{self: id, peer: peer}, ip: netip.MustParseAddr(ip)}
	n.bind = newBind(n.eng)
	tdev, tnet, err := netstack.CreateNetTUN([]netip.Addr{n.ip}, nil, MTU)
	if err != nil {
		t.Fatal(err)
	}
	n.net = tnet
	n.dev = device.NewDevice(tdev, n.bind, device.NewLogger(device.LogLevelSilent, ""))
	t.Cleanup(n.dev.Close)
	k, err := LoadOrCreateKey(t.TempDir() + "/wg.key")
	if err != nil {
		t.Fatal(err)
	}
	n.priv = k
	if err := n.dev.IpcSet(fmt.Sprintf("private_key=%s\nlisten_port=0\n", hex.EncodeToString(k[:]))); err != nil {
		t.Fatal(err)
	}
	return n
}

func pubHex(priv [32]byte) string {
	var pub [32]byte
	curve25519.ScalarBaseMult(&pub, &priv)
	return hex.EncodeToString(pub[:])
}

func pairWG(t *testing.T, direct bool) (*wgNode, *wgNode) {
	a := newWGNode(t, "a", "b", "10.88.0.1")
	b := newWGNode(t, "b", "a", "10.88.0.2")
	a.eng.other, b.eng.other = b.bind, a.bind
	// Bring both devices up, then let one side initiate (enabling the
	// keepalive sends the first handshake). Two simultaneous initiations make
	// wireguard-go lose one exchange and wait for its 5 s retry; the mesh
	// staggers keepalives for the same reason (see ipcPeer).
	pairs := []struct{ n, p *wgNode }{{a, b}, {b, a}}
	for _, x := range pairs {
		cfg := fmt.Sprintf("public_key=%s\nallowed_ip=%s/32\nendpoint=peer:%s\n", pubHex(x.p.priv), x.p.ip, x.p.eng.self)
		if err := x.n.dev.IpcSet(cfg); err != nil {
			t.Fatal(err)
		}
	}
	for _, x := range pairs {
		if err := x.n.dev.Up(); err != nil {
			t.Fatal(err)
		}
	}
	if direct {
		// The sockets are certainly open now that both devices are up.
		loop := func(n *wgNode) *netip.AddrPort {
			n.bind.mu.Lock()
			port := n.bind.port
			n.bind.mu.Unlock()
			if port == 0 {
				t.Fatal("mesh socket not open after Up")
			}
			ap := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port)
			return &ap
		}
		a.eng.direct.Store(loop(b))
		b.eng.direct.Store(loop(a))
	}
	for _, x := range pairs[:1] {
		if err := x.n.dev.IpcSet(fmt.Sprintf("public_key=%s\npersistent_keepalive_interval=1\n", pubHex(x.p.priv))); err != nil {
			t.Fatal(err)
		}
	}
	return a, b
}

var echoPort atomic.Int32

// echo checks a TCP round trip from a to b through WireGuard.
func echo(t *testing.T, a, b *wgNode) {
	port := uint16(7000 + echoPort.Add(1))
	t.Helper()
	ln, err := b.net.ListenTCPAddrPort(netip.AddrPortFrom(b.ip, port))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = io.Copy(c, c)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // room for handshake retries on slow CI
	defer cancel()
	c, err := a.net.DialContextTCPAddrPort(ctx, netip.AddrPortFrom(b.ip, port))
	if err != nil {
		t.Fatalf("dial over mesh: %v", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	msg := "hello over the mesh"
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != msg {
		t.Fatalf("echo = %q %v", buf, err)
	}
}

func TestWireGuardOverRelay(t *testing.T) {
	a, b := pairWG(t, false)
	echo(t, a, b)
	if a.eng.relayed.Load() == 0 || b.eng.relayed.Load() == 0 {
		t.Fatal("expected traffic over the relay path")
	}
}

func TestWireGuardDirectAndFailover(t *testing.T) {
	a, b := pairWG(t, true)
	echo(t, a, b)
	if a.eng.relayed.Load() != 0 || a.eng.directSent.Load() == 0 {
		t.Fatalf("expected direct path only (relayed=%d direct=%d)", a.eng.relayed.Load(), a.eng.directSent.Load())
	}
	// The direct path disappears (NAT mapping lost): traffic moves to the relay
	// without reconfiguring WireGuard.
	a.eng.direct.Store(nil)
	b.eng.direct.Store(nil)
	echo(t, a, b)
	if a.eng.relayed.Load() == 0 {
		t.Fatal("expected failover to the relay")
	}
}
