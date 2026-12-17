// Package nodes keeps the replicated node registry: identity, hardware
// inventory, pod subnet and liveness heartbeats.
package nodes

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/hardware"
	"github.com/mathiassol/cloudify/internal/store"
	"github.com/mathiassol/cloudify/internal/version"
)

// Grant actions.
const (
	ActNodesView = "nodes.view"
	// ActNodesManage adds servers, which receive the cluster keys: it is
	// equivalent to full control of the cluster.
	ActNodesManage = "nodes.manage"
	// ActNodesSSH: the user's SSH keys are installed on every server (root).
	ActNodesSSH = "nodes.ssh"
)

// HeartbeatEvery is how often a node refreshes LastSeen.
const HeartbeatEvery = 15 * time.Second

// OfflineAfter marks a node offline when its heartbeat is older.
const OfflineAfter = 50 * time.Second

// Node is a cluster member.
type Node struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Hardware    hardware.Info `json:"hardware"`
	SubnetIndex int           `json:"subnetIndex"`
	Addresses   []string      `json:"addresses,omitempty"` // peer addrs host:port
	LanIP       string        `json:"lanIp,omitempty"`
	PublicIP    string        `json:"publicIp,omitempty"`
	PublicIPv6  string        `json:"publicIpv6,omitempty"` // a global IPv6 on the server itself
	// PublicDirect: the public IP is on this server itself (no NAT router),
	// so it can accept incoming connections without port forwarding.
	PublicDirect bool   `json:"publicDirect,omitempty"`
	Version      string `json:"version,omitempty"` // set by the node itself (omitted by the join record)
	// Features this node's version supports (set by the node itself), so
	// servers on an older version are left out of what they cannot do.
	Features []string          `json:"features,omitempty"`
	JoinedAt time.Time         `json:"joinedAt"`
	LastSeen time.Time         `json:"lastSeen"`
	Labels   map[string]string `json:"labels,omitempty"`
	// Mesh (WireGuard) identity and how to reach this node.
	WGPublicKey   string   `json:"wgPublicKey,omitempty"`
	MeshEndpoints []string `json:"meshEndpoints,omitempty"` // UDP candidates ip:port
	RelayHost     string   `json:"relayHost,omitempty"`     // Cloudflare relay hostname
	Cordoned      bool     `json:"cordoned,omitempty"`
	Removed       bool     `json:"removed,omitempty"`
	// CertKey pins the public key of the node's peer certificate (hex
	// SHA-256 of its SubjectPublicKeyInfo): peers refuse a certificate for
	// this node with another key. Empty on servers older than the pin.
	CertKey string `json:"certKey,omitempty"`
	// BoxKey is the public half (base64 X25519) of the server's keys/box.key:
	// a rotated master key is sealed to it. Empty on servers older than key
	// rotation, which blocks rotating.
	BoxKey string `json:"boxKey,omitempty"`
	// KeyGen is the newest master key generation the server holds (current or
	// pending), KeyID that key's public fingerprint, KeyCurrent the
	// generation it seals and signs with, and KeyResealed the last generation
	// its own local values were re-sealed with (see cluster key rotation).
	KeyGen      int    `json:"keyGen,omitempty"`
	KeyID       string `json:"keyId,omitempty"`
	KeyCurrent  int    `json:"keyCurrent,omitempty"`
	KeyResealed int    `json:"keyResealed,omitempty"`
}

// KeyInfo is what a server publishes about its master key generations.
type KeyInfo struct {
	BoxKey  string
	Gen     int
	ID      string
	Current int
}

// Features of this version (see Node.Features).
const (
	FeatureMoves       = "moves"       // receives moved pods
	FeatureReplication = "replication" // holds continuous copies
	FeatureReplicas    = "replicas"    // manages pod copies and surges
	FeatureUDPGateway  = "udp-gateway" // relays UDP endpoints for other servers
	// FeaturePersonalNotify: delivers alerts to people's own channels.
	FeaturePersonalNotify = "personal-notify"
	// FeatureKeyRotation: holds master key generations (keys/box.key).
	FeatureKeyRotation = "key-rotation"
	// FeatureGitAccounts: routes Git host account webhooks and approves fork
	// pull requests.
	FeatureGitAccounts = "git-accounts"
)

// Features is what this build supports.
var Features = []string{FeatureMoves, FeatureReplication, FeatureReplicas, FeatureUDPGateway, FeaturePersonalNotify, FeatureKeyRotation, FeatureGitAccounts}

// Has reports whether the node's version supports a feature.
func (n *Node) Has(f string) bool {
	for _, x := range n.Features {
		if x == f {
			return true
		}
	}
	return false
}

// Online reports heartbeat freshness.
func (n *Node) Online(now time.Time) bool { return now.Sub(n.LastSeen) < OfflineAfter }

// Subnet returns the node's pod /24.
func (n *Node) Subnet() string { return fmt.Sprintf("10.89.%d.0/24", n.SubnetIndex) }

// View adds derived fields for the API.
type View struct {
	Node
	Online bool      `json:"online"`
	Self   bool      `json:"self"`
	Peer   *PeerLink `json:"peer,omitempty"`
}

// Module implements core.Module.
type Module struct {
	c      *core.Core
	col    store.Collection[Node]
	cancel context.CancelFunc
	mu     sync.Mutex
	hw     hardware.Info

	// AddressHook returns extra peer addresses to advertise first (mesh module).
	AddressHook func() []string
	// MeshStatus reports the mesh path to a node (mesh module).
	MeshStatus func(id string) (path string, rtt time.Duration)
	// PeerStatus reports peer link state (set by the cluster module).
	PeerStatus func(id string) (bool, time.Time)
	// CertKey returns this server's certificate key pin (cluster module).
	CertKey func() string
	// Keys reports this server's box key and key generations (cluster module).
	Keys func() KeyInfo
}

// New returns the module.
func New() *Module { return &Module{} }

func (m *Module) Name() string { return "nodes" }

func (m *Module) Init(c *core.Core) error {
	m.c = c
	m.col = store.NewCollection[Node](c.Store, "nodes")
	return nil
}

func (m *Module) Grants() []authz.Def {
	return []authz.Def{
		{Action: ActNodesView, Group: "Nodes", Label: "View nodes", Description: "See servers and their hardware"},
		{Action: ActNodesManage, Group: "Nodes", Label: "Manage nodes", Description: "Add, cordon and remove servers. A server added this way gets the cluster's keys, so this equals full control of the cluster: give it only to people you would make an owner"},
		{Action: ActNodesSSH, Group: "Nodes", Label: "Server login (SSH)", Description: "Their SSH keys are installed on every server and can log in as root"},
	}
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	if err := m.register(ctx); err != nil {
		return err
	}
	go m.loop(ctx)
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	return nil
}

// register upserts the local node, allocating a subnet if needed.
func (m *Module) register(ctx context.Context) error {
	hw := hardware.Detect(ctx)
	m.mu.Lock()
	m.hw = hw
	m.mu.Unlock()
	n, ok, err := m.col.Get(m.c.NodeID)
	if err != nil {
		return err
	}
	if !ok {
		n = Node{ID: m.c.NodeID, JoinedAt: time.Now().UTC()}
	}
	if n.Name == "" {
		n.Name = m.c.Cfg.NodeName
	}
	n.Hardware = hw
	n.Version = version.Version
	n.Features = Features
	n.LanIP = hardware.PrimaryIPv4()
	n.PublicIP = hw.PublicIP
	n.PublicDirect = n.PublicIP != "" && hardware.IsLocalIP(n.PublicIP)
	n.PublicIPv6 = hardware.PublicIPv6()
	n.Addresses = m.c.Cfg.AdvertiseAddrs
	if m.AddressHook != nil {
		n.Addresses = append(m.AddressHook(), n.Addresses...)
	}
	n.LastSeen = time.Now().UTC()
	n.Removed = false
	if m.CertKey != nil {
		if k := m.CertKey(); k != "" {
			n.CertKey = k
		}
	}
	if m.Keys != nil {
		k := m.Keys()
		n.BoxKey, n.KeyGen, n.KeyID, n.KeyCurrent = k.BoxKey, k.Gen, k.ID, k.Current
	}
	if m.c.Cfg.SubnetIndex > 0 {
		n.SubnetIndex = m.c.Cfg.SubnetIndex
	}
	if n.SubnetIndex == 0 {
		n.SubnetIndex = m.freeSubnet(m.c.NodeID)
	}
	return m.col.Put(n.ID, n)
}

// AssignSubnet reserves a subnet for a joining node (called by the join flow).
func (m *Module) freeSubnet(exclude string) int {
	used := map[int]bool{}
	l, _ := m.col.List()
	for _, n := range l {
		if n.ID != exclude {
			used[n.SubnetIndex] = true
		}
	}
	for i := 1; i < 255; i++ {
		if !used[i] {
			return i
		}
	}
	return 254
}

// FreeSubnet exposes subnet allocation for the join flow.
func (m *Module) FreeSubnet() int { return m.freeSubnet("") }

func (m *Module) loop(ctx context.Context) {
	hb := time.NewTicker(HeartbeatEvery)
	hw := time.NewTicker(10 * time.Minute)
	early := time.After(30 * time.Second) // re-detect once the network is fully up
	defer hb.Stop()
	defer hw.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-hb.C:
			_ = m.col.Patch(m.c.NodeID, map[string]any{"lastSeen": time.Now().UTC()})
		case <-early:
			_ = m.register(ctx)
		case <-hw.C:
			_ = m.register(ctx)
		}
	}
}

// Self returns the local node record.
func (m *Module) Self() (Node, error) { return m.col.MustGet(m.c.NodeID) }

// Get returns a node by id.
func (m *Module) Get(id string) (Node, bool) {
	n, ok, _ := m.col.Get(id)
	return n, ok
}

// List returns all non-removed nodes.
func (m *Module) List() []Node {
	l, _ := m.col.List()
	out := l[:0]
	for _, n := range l {
		if !n.Removed {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].JoinedAt.Before(out[j].JoinedAt) })
	return out
}

// Collection exposes the store collection (cluster module).
func (m *Module) Collection() store.Collection[Node] { return m.col }

func (m *Module) Routes(r chi.Router) {
	r.Route("/nodes", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.With(authz.Require(ActNodesView, authz.Any)).Get("/", api.Handler(m.handleList))
		r.With(authz.Require(ActNodesView, authz.Any)).Get("/{id}", api.Handler(m.handleGet))
		r.With(authz.Require(ActNodesManage, authz.Any)).Patch("/{id}", api.Handler(m.handlePatch))
	})
}

func (m *Module) view(n Node) View {
	v := View{Node: n, Online: m.IsOnline(n.ID), Self: n.ID == m.c.NodeID}
	if !v.Self && m.PeerStatus != nil {
		c, ls := m.PeerStatus(n.ID)
		v.Peer = &PeerLink{Connected: c}
		if !ls.IsZero() {
			v.Peer.LastSync = &ls
		}
		if m.MeshStatus != nil {
			path, rtt := m.MeshStatus(n.ID)
			v.Peer.Path = path
			if rtt > 0 {
				v.Peer.RTTMs = float64(rtt.Microseconds()) / 1000
			}
		}
	}
	return v
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) error {
	out := []View{}
	for _, n := range m.List() {
		out = append(out, m.view(n))
	}
	api.OK(w, map[string]any{"nodes": out})
	return nil
}

func (m *Module) handleGet(w http.ResponseWriter, r *http.Request) error {
	n, ok := m.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	api.OK(w, map[string]any{"node": m.view(n)})
	return nil
}

func (m *Module) handlePatch(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name     *string            `json:"name"`
		Cordoned *bool              `json:"cordoned"`
		Labels   *map[string]string `json:"labels"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	n, ok := m.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	f := map[string]any{}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || len(name) > 63 {
			return api.BadRequest("node name must be 1-63 characters")
		}
		f["name"] = name
	}
	if in.Cordoned != nil {
		f["cordoned"] = *in.Cordoned
	}
	if in.Labels != nil {
		f["labels"] = *in.Labels
	}
	if err := m.col.Patch(n.ID, f); err != nil {
		return err
	}
	n, _ = m.Get(n.ID)
	api.OK(w, map[string]any{"node": m.view(n)})
	return nil
}

// PeerLink is the replication link state seen from this node.
type PeerLink struct {
	Connected bool       `json:"connected"`
	LastSync  *time.Time `json:"lastSync,omitempty"`
	// Path is how the mesh reaches the node: direct-lan, direct-internet, relay, connecting or "" (no mesh).
	Path  string  `json:"path,omitempty"`
	RTTMs float64 `json:"rttMs,omitempty"`
}

// IsOnline reports liveness as seen from this node: a live peer link means
// online; without one, only a very fresh heartbeat counts (the link drops
// within seconds of a server dying, heartbeats arrive every 15s).
func (m *Module) IsOnline(id string) bool {
	if id == m.c.NodeID {
		return true
	}
	n, ok := m.Get(id)
	if !ok || n.Removed {
		return false
	}
	if m.PeerStatus != nil && len(n.Addresses) > 0 {
		if c, _ := m.PeerStatus(id); c {
			return true
		}
		return time.Since(n.LastSeen) < 20*time.Second
	}
	return n.Online(time.Now())
}

// MeshIP is the node's address on the WireGuard mesh (10.88.0.<subnet>).
func (n *Node) MeshIP() string {
	if n.SubnetIndex <= 0 {
		return ""
	}
	return fmt.Sprintf("10.88.0.%d", n.SubnetIndex)
}

// SetCordoned marks a server as taking no new pods (or taking them again).
func (m *Module) SetCordoned(id string, v bool) error {
	return m.col.Patch(id, map[string]any{"cordoned": v})
}
