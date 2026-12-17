package cluster

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
	"github.com/mathiassol/cloudify/internal/updater"
)

// Module implements core.Module.
type Module struct {
	c     *core.Core
	log   *slog.Logger
	pki   *PKI
	nodes *nodes.Module
	pods  *pods.Module
	edge  *edge.Module

	tokens store.Collection[JoinToken]

	mu       sync.Mutex
	sessions map[string]map[*session]bool // node id -> sessions
	dialing  map[string]bool
	lastAddr map[string]string // node id -> address that worked
	lastSync map[string]time.Time
	// bootSelf is this server's own newest change on disk at startup. A
	// power cut can lose the last commits here after peers received them;
	// the first session with each peer asks for our own changes since
	// bootSelf, so they come back (see session.run). repaired notes peers
	// that already did.
	bootSelf store.HLC
	repaired map[string]bool

	// box is this server's X25519 key: rotated master keys are sealed to it.
	box *keyring.BoxKey
	rot rotator
	// UpdateBusy describes a running update ("" = none): no rotation starts
	// meanwhile, since a server rolling back to a version without rotation
	// could not use the new key (set from the updater module).
	UpdateBusy func() string

	server  *http.Server
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	ln      net.Listener
	clients map[string]*http.Client
}

// New returns the module.
func New() *Module {
	return &Module{sessions: map[string]map[*session]bool{}, dialing: map[string]bool{}, lastAddr: map[string]string{},
		lastSync: map[string]time.Time{}, clients: map[string]*http.Client{}, repaired: map[string]bool{},
		rot: rotator{kick: make(chan struct{}, 1)}}
}

func (m *Module) Name() string { return "cluster" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "cluster")
	m.tokens = store.NewCollection[JoinToken](c.Store, "join_tokens")
	m.nodes, _ = c.Module("nodes").(*nodes.Module)
	m.pods, _ = c.Module("pods").(*pods.Module)
	m.edge, _ = c.Module("edge").(*edge.Module)
	if m.nodes == nil {
		return errors.New("cluster: nodes module required")
	}
	keys := c.Cfg.DataPath("keys")
	if err := Bootstrap(keys, c.NodeID, c.Cfg.NodeName); err != nil {
		return err
	}
	pki, err := LoadPKI(keys, c.NodeID)
	if err != nil {
		return err
	}
	m.pki = pki
	if vv, err := c.Store.VersionVector(); err == nil {
		m.bootSelf = vv[c.NodeID]
	}
	if m.pods != nil {
		m.pods.Forwarder = m
		m.pods.RemoteDial = m.RemoteDial
	}
	if m.edge != nil {
		m.edge.RemoteDial = m.RemoteDial
		m.edge.PeerAlive = m.PeerAlive
	}
	m.nodes.PeerStatus = m.PeerStatus
	// Each server pins its own certificate key in its record (peerAllowed).
	pin := pki.OwnKeyPin()
	m.nodes.CertKey = func() string { return pin }
	// Created on first start of this version: older servers have none.
	box, err := keyring.LoadOrCreateBoxKey(filepath.Join(keys, "box.key"))
	if err != nil {
		return err
	}
	m.box = box
	m.nodes.Keys = m.keyInfo
	if um, ok := c.Module("updater").(*updater.Module); ok {
		m.UpdateBusy = um.Busy
		um.KeyRotation = m.Rotated
	}
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	if m.c.Cfg.PeerListen != "" {
		ln, err := tls.Listen("tcp", m.c.Cfg.PeerListen, m.pki.ServerTLS())
		if err != nil {
			return err
		}
		m.ln = ln
		m.server = &http.Server{Handler: m.peerHandler(), ReadHeaderTimeout: 15 * time.Second,
			TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){}}
		go func() {
			if err := m.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				m.log.Error("peer server", "err", err)
			}
		}()
		m.log.Info("peer listener", "addr", ln.Addr().String())
	}
	m.wg.Add(2)
	go m.linkLoop(ctx)
	go m.rotationLoop(ctx)
	return nil
}

func (m *Module) Stop(ctx context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	if m.server != nil {
		_ = m.server.Shutdown(ctx)
	}
	m.mu.Lock()
	for _, ss := range m.sessions {
		for s := range ss {
			s.close()
		}
	}
	m.mu.Unlock()
	m.wg.Wait()
	return nil
}

// PeerAddr returns the actual listening address (tests).
func (m *Module) PeerAddr() string {
	if m.ln == nil {
		return ""
	}
	return m.ln.Addr().String()
}

// PKI exposes certificate material (join).
func (m *Module) PKI() *PKI { return m.pki }

// peerHandler serves the mTLS peer port.
func (m *Module) peerHandler() http.Handler {
	r := chi.NewRouter()
	r.Post("/peer/join", api.Handler(m.handleJoin))
	// LAN-mode join commands fetch their script here, pinned to this key.
	r.Get("/join/{token}", m.handleJoinScript)
	r.Group(func(r chi.Router) {
		r.Use(m.requirePeer)
		r.Get("/peer/sync", m.handleSync)
		r.Post("/peer/dial", m.handleDial)
		r.Post("/peer/dial-udp", m.handleDialUDP)
		// Forwarded API/console requests run through the normal stack.
		for _, mod := range m.c.Modules() {
			if pr, ok := mod.(PeerRouteProvider); ok {
				pr.PeerRoutes(r)
			}
		}
		r.Handle("/*", m.c.Handler())
	})
	return r
}

type peerCtxKey struct{}

func (m *Module) requirePeer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			http.Error(w, "tls required", http.StatusForbidden)
			return
		}
		id, err := m.pki.verifyChain(r.TLS.PeerCertificates)
		if err != nil {
			http.Error(w, "peer certificate required", http.StatusForbidden)
			return
		}
		n, known := m.nodes.Get(id)
		if err := peerAllowed(id, KeyPin(r.TLS.PeerCertificates[0]), n, known, !known && m.bootstrapping()); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		ctx := api.WithTrustedProxy(context.WithValue(r.Context(), peerCtxKey{}, id))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// peerAllowed decides whether a peer with a certificate from the cluster CA
// for node id (whose public key has the given pin) may connect. Every
// server holds the CA key, including removed ones, so the certificate alone
// is not enough: the node must be a known member that was not removed, and
// its key must match the pin in its record (records of servers older than
// the pin have none and are accepted, so mixed-version clusters keep
// working). bootstrapping (this server knows no other node yet: it has just
// joined and nothing has replicated) accepts unknown nodes, or a freshly
// joined server could never receive its first sync. A joined server that
// connects to a peer before its record replicated there is refused and
// retries (the link loop dials again every few seconds).
func peerAllowed(id, pin string, n nodes.Node, known, bootstrapping bool) error {
	if !known {
		if bootstrapping {
			return nil
		}
		return errors.New("unknown node " + id)
	}
	if n.Removed {
		return errors.New("node removed from cluster")
	}
	if n.CertKey != "" && n.CertKey != pin {
		return errors.New("certificate key does not match the node's record")
	}
	return nil
}

// bootstrapping reports whether this server knows no other node at all
// (removed ones count: a cluster that removed a server is past bootstrap).
func (m *Module) bootstrapping() bool {
	all, err := m.nodes.Collection().List()
	if err != nil {
		return false
	}
	for _, n := range all {
		if n.ID != m.c.NodeID {
			return false
		}
	}
	return true
}

// PeerStatus reports link state for the nodes API.
func (m *Module) PeerStatus(id string) (bool, time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions[id]) > 0, m.lastSync[id]
}

func (m *Module) addSession(s *session) {
	m.mu.Lock()
	if m.sessions[s.peer] == nil {
		m.sessions[s.peer] = map[*session]bool{}
	}
	m.sessions[s.peer][s] = true
	m.mu.Unlock()
	m.log.Info("peer connected", "peer", s.peer, "addr", s.addr, "outbound", s.outbound)
}

func (m *Module) removeSession(s *session) {
	m.mu.Lock()
	delete(m.sessions[s.peer], s)
	n := len(m.sessions[s.peer])
	m.mu.Unlock()
	if n == 0 {
		m.log.Info("peer disconnected", "peer", s.peer)
	}
}

func (m *Module) connected(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions[id]) > 0
}

// linkLoop keeps one link to every known peer.
func (m *Module) linkLoop(ctx context.Context) {
	defer m.wg.Done()
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		for _, n := range m.nodes.List() {
			if n.ID == m.c.NodeID || n.Removed || len(n.Addresses) == 0 || m.connected(n.ID) {
				continue
			}
			m.mu.Lock()
			busy := m.dialing[n.ID]
			if !busy {
				m.dialing[n.ID] = true
			}
			m.mu.Unlock()
			if busy {
				continue
			}
			go func(n nodes.Node) {
				defer func() { m.mu.Lock(); delete(m.dialing, n.ID); m.mu.Unlock() }()
				m.dialPeer(ctx, n)
			}(n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// addresses returns peer addresses, last-known-good first.
func (m *Module) addresses(id string) []string {
	n, ok := m.nodes.Get(id)
	if !ok {
		return nil
	}
	m.mu.Lock()
	last := m.lastAddr[id]
	m.mu.Unlock()
	addrs := append([]string{}, n.Addresses...)
	// A node with a mesh identity is reachable on its (deterministic) mesh IP
	// even before it has advertised it, e.g. right after joining from behind
	// a NAT. Try it first when the mesh has a path, last while connecting.
	if n.WGPublicKey != "" && n.MeshIP() != "" && m.nodes.MeshStatus != nil {
		if path, _ := m.nodes.MeshStatus(id); path != "" {
			mesh := net.JoinHostPort(n.MeshIP(), strconv.Itoa(DefaultPeerPort))
			rest := addrs[:0:0]
			for _, a := range addrs {
				if hostPort(a) != mesh {
					rest = append(rest, a)
				}
			}
			if path == "connecting" {
				addrs = append(rest, mesh)
			} else {
				addrs = append([]string{mesh}, rest...)
			}
		}
	}
	sort.SliceStable(addrs, func(i, j int) bool { return addrs[i] == last })
	return addrs
}

func (m *Module) client(addr string) *http.Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.clients[addr]; ok {
		return c
	}
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: m.pki.ClientTLS(), ForceAttemptHTTP2: false,
		DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, IdleConnTimeout: time.Minute}}
	m.clients[addr] = c
	return c
}

func hostPort(addr string) string {
	if strings.Contains(addr, "://") {
		addr = addr[strings.Index(addr, "://")+3:]
	}
	return addr
}
