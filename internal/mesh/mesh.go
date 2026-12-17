// Package mesh connects every node over an encrypted WireGuard network
// (10.88.0.0/16, plus each node's pod subnet). Paths are found automatically:
// LAN addresses, public addresses learned via STUN, and simultaneous probing
// from both sides to open NAT mappings (hole punching). When no direct path
// works, packets travel over a WebSocket relay through Cloudflare. Peer links,
// replication and pod traffic between nodes ride on top of the mesh.
package mesh

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/curve25519"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/fsutil"
	"github.com/mathiassol/cloudify/internal/hardware"
	"github.com/mathiassol/cloudify/internal/nodes"
)

// DefaultPort is the mesh UDP port.
const DefaultPort = 51820

// Interface is the mesh network interface name.
const Interface = "cfymesh"

// MTU leaves room for WireGuard and relay overhead on any path.
const MTU = 1280

// Timings.
var (
	pingInterval   = 2 * time.Second  // while no direct path is confirmed
	keepInterval   = 5 * time.Second  // probing the active path
	directTimeout  = 9 * time.Second  // no pong for this long = path lost
	stunInterval   = 45 * time.Second // refresh public address
	publishEvery   = 60 * time.Second
	peerSyncPeriod = 5 * time.Second
)

// Bootstrap describes peers known from the join bundle, used until the
// replicated node list arrives (it may only arrive over the mesh itself).
type Bootstrap struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	WGPublicKey string   `json:"wgPublicKey"`
	SubnetIndex int      `json:"subnetIndex"`
	Endpoints   []string `json:"meshEndpoints"`
	RelayHost   string   `json:"relayHost"`
}

type pending struct {
	addr netip.AddrPort
	at   time.Time
}

type peerState struct {
	id, name  string
	pub       string // base64
	meshIP    string
	subnet    int
	cands     []netip.AddrPort // published + reflexive candidates
	relayHost string

	best      netip.AddrPort
	bestRTT   time.Duration
	lastPong  time.Time
	lastPing  time.Time
	lastAll   time.Time
	pings     map[[12]byte]pending
	installed string // public key installed in WireGuard
}

func (p *peerState) direct(now time.Time) bool {
	return p.best.IsValid() && now.Sub(p.lastPong) < directTimeout
}

// Module implements core.Module.
type Module struct {
	c     *core.Core
	log   *slog.Logger
	nodes *nodes.Module
	edge  *edge.Module
	ctx   context.Context

	priv, pub [32]byte
	port      int
	// disco keys derived from the accepted master key generations (current
	// first), re-derived when the keyring changes (key rotation).
	dkMu    sync.Mutex
	dkEpoch uint64
	dkKeys  [][]byte
	bind    *magicBind
	dev     *device.Device

	mu         sync.Mutex
	peers      map[string]*peerState
	relays     map[string]*relayConn
	dialing    map[string]bool
	publicAddr netip.AddrPort
	upnpOK     bool // the router forwards our mesh port (UPnP)
	stunTx     map[[12]byte]time.Time
	published  string
	up         bool
	status     string
	cancel     context.CancelFunc
}

// New returns the module.
func New() *Module {
	return &Module{peers: map[string]*peerState{}, relays: map[string]*relayConn{}, dialing: map[string]bool{},
		stunTx: map[[12]byte]time.Time{}, port: DefaultPort}
}

func (m *Module) Name() string { return "mesh" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "mesh")
	m.nodes, _ = c.Module("nodes").(*nodes.Module)
	m.edge, _ = c.Module("edge").(*edge.Module)
	if m.nodes == nil {
		return errors.New("mesh: nodes module required")
	}
	if c.Cfg.MeshPort > 0 {
		m.port = c.Cfg.MeshPort
	}
	priv, err := LoadOrCreateKey(c.Cfg.DataPath("keys", "wg.key"))
	if err != nil {
		return err
	}
	m.priv = priv
	curve25519.ScalarBaseMult(&m.pub, &m.priv)
	m.nodes.AddressHook = m.addresses
	m.nodes.MeshStatus = m.PathTo
	return nil
}

// discoKeys returns the disco keys of every accepted master key generation,
// the current one first: packets go out under the current key and are
// accepted under any of them, so links stay up while servers switch to a
// rotated key one by one.
func (m *Module) discoKeys() [][]byte {
	m.dkMu.Lock()
	defer m.dkMu.Unlock()
	if e := m.c.Keys.Epoch(); m.dkKeys == nil || e != m.dkEpoch {
		m.dkKeys, m.dkEpoch = m.c.Keys.MACs([]byte("cloudify/mesh-disco/v1")), e
	}
	return m.dkKeys
}

// PublicKey returns this node's WireGuard public key (base64).
func (m *Module) PublicKey() string { return base64.StdEncoding.EncodeToString(m.pub[:]) }

// LoadOrCreateKey reads or generates a WireGuard private key (base64 file).
func LoadOrCreateKey(path string) ([32]byte, error) {
	var k [32]byte
	if b, err := os.ReadFile(path); err == nil {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(raw) != 32 {
			return k, errors.New("invalid wireguard key file")
		}
		copy(k[:], raw)
		return k, nil
	}
	if _, err := rand.Read(k[:]); err != nil {
		return k, err
	}
	k[0] &= 248
	k[31] = (k[31] & 127) | 64
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return k, err
	}
	return k, fsutil.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(k[:])+"\n"), 0o600)
}

// PublicKeyOf derives the base64 public key for a private key file.
func PublicKeyOf(priv [32]byte) string {
	var pub [32]byte
	curve25519.ScalarBaseMult(&pub, &priv)
	return base64.StdEncoding.EncodeToString(pub[:])
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	m.ctx = ctx
	if m.c.Cfg.Dev && os.Getenv("CLOUDIFY_DEV_MESH") == "" {
		m.setStatus("disabled in development mode")
		return nil
	}
	self, err := m.nodes.Self()
	if err != nil {
		return err
	}
	m.bind = newBind(m)
	dev, err := startDevice(m.bind, self.MeshIP(), m.log)
	if err != nil {
		m.setStatus("mesh unavailable: " + err.Error())
		m.log.Warn("mesh unavailable; nodes can only use direct peer addresses", "err", err)
		return nil
	}
	m.dev = dev
	if err := dev.IpcSet(fmt.Sprintf("private_key=%s\nlisten_port=%d\n", hex.EncodeToString(m.priv[:]), m.port)); err != nil {
		m.setStatus("mesh configuration failed: " + err.Error())
		dev.Close()
		m.dev = nil
		return nil
	}
	if err := dev.Up(); err != nil {
		m.setStatus("mesh failed to start: " + err.Error())
		return nil
	}
	m.mu.Lock()
	m.up = true
	m.mu.Unlock()
	m.setStatus("up")
	m.log.Info("mesh up", "ip", self.MeshIP(), "port", m.port, "key", m.PublicKey())
	m.loadBootstrap()
	go m.loop(ctx)
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	m.mu.Lock()
	for _, r := range m.relays {
		r.close()
	}
	m.mu.Unlock()
	if m.dev != nil {
		m.dev.Close()
	}
	return nil
}

func (m *Module) setStatus(s string) {
	m.mu.Lock()
	m.status = s
	m.mu.Unlock()
}

// addresses advertises the mesh address first for peer links.
func (m *Module) addresses() []string {
	m.mu.Lock()
	up := m.up
	m.mu.Unlock()
	self, err := m.nodes.Self()
	if !up || err != nil || self.MeshIP() == "" {
		return nil
	}
	return []string{net.JoinHostPort(self.MeshIP(), "7443")}
}

func (m *Module) knownPeer(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.peers[id]
	return ok
}

// ---- main loop ----

func (m *Module) loop(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	changes, unsub := m.c.Store.Subscribe()
	defer unsub()
	var lastSync, lastSTUN, lastPub, lastUPnP time.Time
	for {
		now := time.Now()
		if now.Sub(lastSync) > peerSyncPeriod {
			m.syncPeers()
			lastSync = now
		}
		if now.Sub(lastSTUN) > stunInterval {
			m.sendSTUN()
			lastSTUN = now
		}
		if now.Sub(lastUPnP) > 20*time.Minute && m.edge != nil {
			go m.mapPort()
			lastUPnP = now
		}
		if now.Sub(lastPub) > publishEvery {
			m.publish(false)
			lastPub = now
		}
		m.probe(now)
		select {
		case <-ctx.Done():
			return
		case c := <-changes:
			if c.Col == "nodes" {
				lastSync = time.Time{}
			}
		case <-tick.C:
		}
	}
}

// syncPeers reconciles WireGuard peers with the node list.
func (m *Module) syncPeers() {
	want := map[string]Bootstrap{}
	for _, n := range m.nodes.List() {
		if n.ID == m.c.NodeID || n.WGPublicKey == "" || n.SubnetIndex <= 0 {
			continue
		}
		want[n.ID] = Bootstrap{ID: n.ID, Name: n.Name, WGPublicKey: n.WGPublicKey, SubnetIndex: n.SubnetIndex, Endpoints: n.MeshEndpoints, RelayHost: n.RelayHost}
	}
	var removed []string
	m.mu.Lock()
	for id, ps := range m.peers {
		if _, ok := want[id]; !ok && !ps.bootstrap() {
			if ps.installed != "" {
				removed = append(removed, ps.installed)
			}
			delete(m.peers, id)
		}
	}
	m.mu.Unlock()
	for _, pub := range removed {
		m.ipcRemove(pub)
	}
	for _, b := range want {
		m.upsertPeer(b, false)
	}
}

func (p *peerState) bootstrap() bool { return p.name == "\x00bootstrap" }

func (m *Module) upsertPeer(b Bootstrap, fromBootstrap bool) {
	m.mu.Lock()
	ps := m.peers[b.ID]
	if ps == nil {
		ps = &peerState{id: b.ID, pings: map[[12]byte]pending{}}
		m.peers[b.ID] = ps
	}
	if fromBootstrap && ps.pub != "" {
		m.mu.Unlock()
		return // the replicated record wins
	}
	ps.name = b.Name
	if fromBootstrap {
		ps.name = "\x00bootstrap"
	}
	ps.pub, ps.subnet, ps.relayHost = b.WGPublicKey, b.SubnetIndex, b.RelayHost
	ps.meshIP = fmt.Sprintf("10.88.0.%d", b.SubnetIndex)
	for _, e := range b.Endpoints {
		if ap, err := netip.ParseAddrPort(e); err == nil {
			ps.addCand(ap)
		}
	}
	old, cur := ps.installed, ps.pub
	snapshot := *ps
	m.mu.Unlock()
	if old == cur {
		return
	}
	// WireGuard configuration may send a handshake synchronously, which calls
	// back into the engine: never hold m.mu here.
	if old != "" {
		m.ipcRemove(old)
	}
	if err := m.ipcPeer(&snapshot); err != nil {
		m.log.Warn("configure mesh peer", "peer", b.ID, "err", err)
		return
	}
	m.mu.Lock()
	if p := m.peers[b.ID]; p != nil {
		p.installed = cur
	}
	m.mu.Unlock()
}

func (p *peerState) addCand(ap netip.AddrPort) {
	if !ap.IsValid() || ap.Addr().IsUnspecified() {
		return
	}
	for _, c := range p.cands {
		if c == ap {
			return
		}
	}
	p.cands = append(p.cands, ap)
	if len(p.cands) > 16 {
		p.cands = p.cands[len(p.cands)-16:]
	}
}

func keyHex(b64 string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) != 32 {
		return "", errors.New("invalid public key")
	}
	return hex.EncodeToString(raw), nil
}

func (m *Module) ipcPeer(ps *peerState) error {
	h, err := keyHex(ps.pub)
	if err != nil {
		return err
	}
	// Enabling the keepalive sends a handshake right away. When both sides do
	// that at the same instant wireguard-go loses one exchange and recovers
	// only on its 5 s retry, so the node with the higher id starts later and
	// the other one initiates.
	keepalive := "persistent_keepalive_interval=25\n"
	if m.c.NodeID > ps.id {
		keepalive = ""
		dev := m.dev
		time.AfterFunc(keepaliveDelay, func() {
			_ = dev.IpcSet(fmt.Sprintf("public_key=%s\nupdate_only=true\npersistent_keepalive_interval=25\n", h))
		})
	}
	return m.dev.IpcSet(fmt.Sprintf("public_key=%s\nreplace_allowed_ips=true\nallowed_ip=%s/32\nallowed_ip=10.89.%d.0/24\nendpoint=peer:%s\n%s",
		h, ps.meshIP, ps.subnet, ps.id, keepalive))
}

// keepaliveDelay staggers the second side's keepalive (see ipcPeer).
const keepaliveDelay = 3 * time.Second

func (m *Module) ipcRemove(pub string) {
	if h, err := keyHex(pub); err == nil && m.dev != nil {
		_ = m.dev.IpcSet(fmt.Sprintf("public_key=%s\nremove=true\n", h))
	}
}

// ---- path discovery ----

// probe sends disco pings: aggressively to every candidate while no direct
// path is confirmed (both sides doing this opens NAT mappings), gently once
// a path works, and periodically to all candidates to find better paths.
func (m *Module) probe(now time.Time) {
	type send struct {
		ap  netip.AddrPort
		pkt []byte
	}
	var out []send
	var needRelay []string
	var idle []*relayConn
	m.mu.Lock()
	for _, ps := range m.peers {
		for tx, p := range ps.pings {
			if now.Sub(p.at) > 6*time.Second {
				delete(ps.pings, tx)
			}
		}
		direct := ps.direct(now)
		var targets []netip.AddrPort
		switch {
		case !direct && now.Sub(ps.lastPing) >= pingInterval:
			targets = ps.cands
		case direct && now.Sub(ps.lastAll) >= 30*time.Second:
			targets = ps.cands
			ps.lastAll = now
		case direct && now.Sub(ps.lastPing) >= keepInterval:
			targets = []netip.AddrPort{ps.best}
		}
		if len(targets) > 0 {
			ps.lastPing = now
		}
		for _, ap := range targets {
			tx := newTxID()
			ps.pings[tx] = pending{addr: ap, at: now}
			out = append(out, send{ap, disco{Type: discoPing, TxID: tx, Sender: m.c.NodeID}.marshal(m.discoKeys()[0])})
		}
		if !direct && ps.relayHost != "" && m.relays[ps.id] == nil {
			needRelay = append(needRelay, ps.id)
		}
		// A healthy direct path makes the relay redundant: drop it after a
		// grace period (it is re-dialled as soon as the direct path is lost).
		if rc := m.relays[ps.id]; direct && rc != nil && now.Sub(rc.at) > time.Minute && now.Sub(ps.lastPong) < 2*time.Second {
			idle = append(idle, rc)
		}
	}
	m.mu.Unlock()
	for _, s := range out {
		_ = m.bind.writeTo(s.ap, s.pkt)
	}
	for _, id := range needRelay {
		m.dialRelay(id) // keep a relay ready while there is no direct path
	}
	for _, rc := range idle {
		m.log.Info("mesh relay closed; direct path is healthy", "peer", rc.peer)
		rc.close()
	}
}

// onDisco implements engine.
func (m *Module) onDisco(from netip.AddrPort, b []byte) {
	d, err := parseDiscoAny(b, m.discoKeys())
	if err != nil {
		return
	}
	now := time.Now()
	m.mu.Lock()
	ps := m.peers[d.Sender]
	if ps == nil {
		m.mu.Unlock()
		return
	}
	switch d.Type {
	case discoPing:
		ps.addCand(from) // peer-reflexive: where its packets really come from
		m.mu.Unlock()
		_ = m.bind.writeTo(from, disco{Type: discoPong, TxID: d.TxID, Sender: m.c.NodeID, Observed: from}.marshal(m.discoKeys()[0]))
		return
	case discoPong:
		p, ok := ps.pings[d.TxID]
		if !ok || p.addr != from {
			m.mu.Unlock()
			return
		}
		delete(ps.pings, d.TxID)
		rtt := now.Sub(p.at)
		wasDirect := ps.direct(now)
		if !ps.best.IsValid() || !wasDirect || ps.best == from || rtt < ps.bestRTT*3/4 {
			if ps.best != from {
				m.log.Info("mesh path", "peer", ps.id, "via", describe(from), "rtt", rtt.Round(time.Millisecond))
			}
			ps.best, ps.bestRTT = from, rtt
		}
		if ps.best == from {
			ps.lastPong = now
		}
		m.mu.Unlock()
		// Our public address as seen by a peer on the internet is a candidate too.
		if d.Observed.IsValid() && !d.Observed.Addr().IsPrivate() {
			m.mu.Lock()
			if !m.publicAddr.IsValid() {
				m.publicAddr = d.Observed
			}
			m.mu.Unlock()
		}
	default:
		m.mu.Unlock()
	}
}

func describe(ap netip.AddrPort) string {
	if ap.Addr().IsPrivate() || ap.Addr().IsLinkLocalUnicast() {
		return "lan " + ap.String()
	}
	return "internet " + ap.String()
}

// endpointFor implements engine: map a source address to its node.
func (m *Module) endpointFor(from netip.AddrPort) conn.Endpoint {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ps := range m.peers {
		if ps.best == from {
			return &peerEndpoint{id: ps.id}
		}
	}
	for _, ps := range m.peers {
		for _, c := range ps.cands {
			if c == from {
				return &peerEndpoint{id: ps.id}
			}
		}
	}
	return &udpEndpoint{ap: from}
}

// directPath implements engine.
func (m *Module) directPath(peer string) (netip.AddrPort, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ps := m.peers[peer]
	if ps == nil || !ps.direct(time.Now()) {
		return netip.AddrPort{}, false
	}
	return ps.best, true
}

// ---- public address & publishing ----

func (m *Module) sendSTUN() {
	for _, s := range STUNServers {
		ua, err := net.ResolveUDPAddr("udp4", s)
		if err != nil {
			continue
		}
		tx, pkt := stunRequest()
		m.mu.Lock()
		m.stunTx[tx] = time.Now()
		m.mu.Unlock()
		_ = m.bind.writeTo(ua.AddrPort(), pkt)
	}
}

// onSTUN implements engine.
func (m *Module) onSTUN(b []byte) {
	tx, ap, err := parseSTUNResponse(b)
	if err != nil {
		return
	}
	m.mu.Lock()
	_, ok := m.stunTx[tx]
	delete(m.stunTx, tx)
	changed := ok && ap != m.publicAddr
	if ok {
		m.publicAddr = ap
	}
	m.mu.Unlock()
	if changed {
		m.log.Info("mesh public address", "addr", ap)
		m.publish(true)
	}
}

// mapPort asks the router to forward the mesh port (UPnP), which makes this
// node directly reachable even behind NATs that defeat hole punching.
func (m *Module) mapPort() {
	err := m.edge.MapUDP(m.port, hardware.PrimaryIPv4(), "cloudify mesh")
	m.mu.Lock()
	changed := m.upnpOK != (err == nil)
	m.upnpOK = err == nil
	m.mu.Unlock()
	if changed {
		m.log.Info("mesh UPnP port mapping", "port", m.port, "ok", err == nil)
		m.publish(true)
	}
}

// candidates lists how other nodes may reach this one.
func (m *Module) candidates() []string {
	var out []string
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || strings.HasPrefix(i.Name, "cf") || strings.HasPrefix(i.Name, "veth") ||
			strings.HasPrefix(i.Name, "docker") || strings.HasPrefix(i.Name, "br-") || strings.HasPrefix(i.Name, "tailscale") {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if ip4 := ipn.IP.To4(); ip4 != nil {
					out = append(out, net.JoinHostPort(ip4.String(), fmt.Sprint(m.port)))
				}
			}
		}
	}
	m.mu.Lock()
	if m.publicAddr.IsValid() {
		out = append(out, m.publicAddr.String())
		if m.upnpOK && m.publicAddr.Port() != uint16(m.port) {
			out = append(out, netip.AddrPortFrom(m.publicAddr.Addr(), uint16(m.port)).String())
		}
	}
	m.mu.Unlock()
	sort.Strings(out)
	return slices.Compact(out) // a public IP on the interface equals the STUN result
}

// publish writes this node's mesh identity to the replicated node record.
func (m *Module) publish(force bool) {
	relay := ""
	if m.edge != nil {
		relay = m.edge.NodeRelayHost()
	}
	cands := m.candidates()
	sig := strings.Join(cands, ",") + "|" + relay + "|" + m.PublicKey()
	m.mu.Lock()
	same := sig == m.published
	m.published = sig
	m.mu.Unlock()
	if same && !force {
		return
	}
	f := map[string]any{"wgPublicKey": m.PublicKey(), "meshEndpoints": cands}
	if relay != "" {
		f["relayHost"] = relay
	}
	if addrs := m.addresses(); len(addrs) > 0 {
		if self, err := m.nodes.Self(); err == nil {
			f["addresses"] = mergeAddrs(addrs, self.Addresses)
		}
	}
	_ = m.nodes.Collection().Patch(m.c.NodeID, f)
}

func mergeAddrs(first, rest []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, a := range append(append([]string{}, first...), rest...) {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

// ---- bootstrap from the join bundle ----

// BootstrapPath stores peers learned while joining.
func BootstrapPath(dataDir string) string {
	return filepath.Join(dataDir, "keys", "mesh-bootstrap.json")
}

func (m *Module) loadBootstrap() {
	b, err := os.ReadFile(BootstrapPath(m.c.Cfg.DataDir))
	if err != nil {
		return
	}
	var peers []Bootstrap
	if json.Unmarshal(b, &peers) != nil {
		return
	}
	for _, p := range peers {
		if p.ID != m.c.NodeID && p.WGPublicKey != "" {
			m.upsertPeer(p, true)
		}
	}
}

// ---- status ----

// PathTo describes how this node currently reaches a peer.
func (m *Module) PathTo(id string) (string, time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ps := m.peers[id]
	if ps == nil || !m.up {
		return "", 0
	}
	if ps.direct(time.Now()) {
		if ps.best.Addr().IsPrivate() {
			return "direct-lan", ps.bestRTT
		}
		return "direct-internet", ps.bestRTT
	}
	if m.relays[id] != nil {
		return "relay", 0
	}
	return "connecting", 0
}

// PeerView is the mesh status of one peer.
type PeerView struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	MeshIP     string   `json:"meshIp"`
	Path       string   `json:"path"` // direct-lan | direct-internet | relay | connecting
	Via        string   `json:"via,omitempty"`
	RTTms      float64  `json:"rttMs,omitempty"`
	Candidates []string `json:"candidates"`
	RelayHost  string   `json:"relayHost,omitempty"`
}

func (m *Module) Routes(r chi.Router) {
	r.With(authz.Authenticated, authz.Require(nodes.ActNodesView, authz.Any)).Get("/mesh", api.Handler(m.handleStatus))
	r.Get("/mesh/relay", m.handleRelay) // node-to-node, HMAC authenticated
}

func (m *Module) handleStatus(w http.ResponseWriter, r *http.Request) error {
	self, _ := m.nodes.Self()
	m.mu.Lock()
	status, pubAddr := m.status, m.publicAddr
	ids := make([]string, 0, len(m.peers))
	for id := range m.peers {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	sort.Strings(ids)
	out := []PeerView{}
	for _, id := range ids {
		path, rtt := m.PathTo(id)
		m.mu.Lock()
		ps := m.peers[id]
		v := PeerView{ID: id, Name: ps.name, MeshIP: ps.meshIP, Path: path, RelayHost: ps.relayHost, Candidates: []string{}}
		if strings.HasPrefix(path, "direct") {
			v.Via = ps.best.String()
		}
		for _, c := range ps.cands {
			v.Candidates = append(v.Candidates, c.String())
		}
		m.mu.Unlock()
		if n, ok := m.nodes.Get(id); ok {
			v.Name = n.Name
		}
		v.RTTms = float64(rtt.Microseconds()) / 1000
		out = append(out, v)
	}
	pub := ""
	if pubAddr.IsValid() {
		pub = pubAddr.String()
	}
	api.OK(w, map[string]any{"status": status, "meshIp": self.MeshIP(), "port": m.port, "publicKey": m.PublicKey(),
		"publicAddress": pub, "candidates": m.candidates(), "peers": out})
	return nil
}

// PrepareJoin creates this node's WireGuard key before joining (so the
// cluster learns it in the join request) and returns the public key.
func PrepareJoin(dataDir string) (string, error) {
	priv, err := LoadOrCreateKey(filepath.Join(dataDir, "keys", "wg.key"))
	if err != nil {
		return "", err
	}
	return PublicKeyOf(priv), nil
}

// WriteBootstrap stores the peers from the join bundle so the mesh can come
// up before the replicated node list arrives.
func WriteBootstrap(dataDir string, peers []Bootstrap) error {
	b, err := json.MarshalIndent(peers, "", "  ")
	if err != nil {
		return err
	}
	p := BootstrapPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return fsutil.WriteFile(p, b, 0o600)
}

// EndpointsFor derives UDP candidates from peer addresses (host:port).
func EndpointsFor(addrs []string, port int) []string {
	var out []string
	for _, a := range addrs {
		h, _, err := net.SplitHostPort(a)
		if err != nil {
			continue
		}
		if ip, err := netip.ParseAddr(h); err == nil && ip.Is4() && !ip.IsLoopback() {
			out = append(out, netip.AddrPortFrom(ip, uint16(port)).String())
		}
	}
	return out
}
