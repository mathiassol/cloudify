package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/mathiassol/cloudify/internal/store"
)

// syncMsg is one frame of the replication protocol.
type syncMsg struct {
	Type    string               `json:"t"` // hello | changes
	Node    string               `json:"n,omitempty"`
	VV      map[string]store.HLC `json:"vv,omitempty"`
	Changes []store.Change       `json:"c,omitempty"`
}

const batchSize = 500

// session replicates the store with one peer over a WebSocket. Both sides run
// the same logic: announce their version vector, then stream every change the
// other side has not seen, tracking what the peer already has to avoid echoes.
type session struct {
	m        *Module
	conn     *websocket.Conn
	peer     string
	addr     string
	outbound bool

	mu     sync.Mutex
	peerVV map[string]store.HLC
	ready  bool
	kick   chan struct{}
	cancel context.CancelFunc
}

func newSession(m *Module, conn *websocket.Conn, peer, addr string, outbound bool) *session {
	conn.SetReadLimit(64 << 20)
	return &session{m: m, conn: conn, peer: peer, addr: addr, outbound: outbound, peerVV: map[string]store.HLC{}, kick: make(chan struct{}, 1)}
}

func (s *session) close() {
	if s.cancel != nil {
		s.cancel()
	}
	s.conn.CloseNow()
}

func (s *session) poke() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *session) send(ctx context.Context, msg syncMsg) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return s.conn.Write(wctx, websocket.MessageText, b)
}

// observe records that the peer has a change.
func (s *session) observe(changes []store.Change) {
	s.mu.Lock()
	for _, c := range changes {
		if c.HLC > s.peerVV[c.Origin] {
			s.peerVV[c.Origin] = c.HLC
		}
	}
	s.mu.Unlock()
}

func (s *session) run(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	defer cancel()
	s.m.addSession(s)
	defer s.m.removeSession(s)

	vv, err := s.m.c.Store.VersionVector()
	if err != nil {
		return err
	}
	// Until a session with this peer has run a while since startup, claim
	// only our own changes that were on disk at startup: the peer then
	// sends back any of ours we lost in a power cut (it skips what we have).
	s.m.mu.Lock()
	repaired := s.m.repaired[s.peer]
	s.m.mu.Unlock()
	if !repaired && s.m.bootSelf < vv[s.m.c.NodeID] {
		vv[s.m.c.NodeID] = s.m.bootSelf
	}
	if err := s.send(ctx, syncMsg{Type: "hello", Node: s.m.c.NodeID, VV: vv}); err != nil {
		return err
	}
	if !repaired {
		go func() {
			select {
			case <-ctx.Done():
			case <-time.After(time.Minute):
				s.m.mu.Lock()
				s.m.repaired[s.peer] = true
				s.m.mu.Unlock()
			}
		}()
	}
	changes, unsub := s.m.c.Store.Subscribe()
	defer unsub()

	errc := make(chan error, 3)
	go func() { errc <- s.readLoop(ctx) }()
	go func() { errc <- s.writeLoop(ctx, changes) }()
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				errc <- ctx.Err()
				return
			case <-t.C:
				pctx, c := context.WithTimeout(ctx, 6*time.Second)
				err := s.conn.Ping(pctx)
				c()
				if err != nil {
					errc <- err
					return
				}
			}
		}
	}()
	err = <-errc
	s.conn.CloseNow()
	return err
}

func (s *session) readLoop(ctx context.Context) error {
	for {
		_, data, err := s.conn.Read(ctx)
		if err != nil {
			return err
		}
		var msg syncMsg
		if err := json.Unmarshal(data, &msg); err != nil {
			return err
		}
		switch msg.Type {
		case "hello":
			s.mu.Lock()
			for k, v := range msg.VV {
				s.peerVV[k] = v
			}
			s.ready = true
			s.mu.Unlock()
			s.poke()
		case "changes":
			if len(msg.Changes) == 0 {
				continue
			}
			s.observe(msg.Changes)
			if _, err := s.m.c.Store.Apply(msg.Changes); err != nil {
				s.m.log.Warn("apply peer changes", "peer", s.peer, "err", err)
				return err
			}
			s.m.mu.Lock()
			s.m.lastSync[s.peer] = time.Now()
			s.m.mu.Unlock()
		}
	}
}

func (s *session) writeLoop(ctx context.Context, changes <-chan store.Change) error {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.kick:
		case _, ok := <-changes:
			if !ok {
				return errors.New("store closed")
			}
			// Coalesce: wait briefly, then drain every queued notification so a
			// burst of writes costs one push instead of one delay per change.
			time.Sleep(5 * time.Millisecond)
		drain:
			for {
				select {
				case _, ok := <-changes:
					if !ok {
						return errors.New("store closed")
					}
				default:
					break drain
				}
			}
		case <-tick.C:
		}
		s.mu.Lock()
		ready := s.ready
		vv := make(map[string]store.HLC, len(s.peerVV))
		for k, v := range s.peerVV {
			vv[k] = v
		}
		s.mu.Unlock()
		if !ready {
			continue
		}
		for {
			batch, err := s.m.c.Store.ChangesSince(vv, batchSize)
			if err != nil {
				return err
			}
			if len(batch) == 0 {
				break
			}
			if err := s.send(ctx, syncMsg{Type: "changes", Changes: batch}); err != nil {
				return err
			}
			s.observe(batch)
			for _, c := range batch {
				if c.HLC > vv[c.Origin] {
					vv[c.Origin] = c.HLC
				}
			}
			if len(batch) < batchSize {
				break
			}
		}
	}
}

// handleSync accepts an inbound replication session.
func (m *Module) handleSync(w http.ResponseWriter, r *http.Request) {
	peer, _ := r.Context().Value(peerCtxKey{}).(string)
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		return
	}
	s := newSession(m, conn, peer, r.RemoteAddr, false)
	_ = s.run(r.Context())
}

// dialPeer connects to a peer and runs a session until it ends.
func (m *Module) dialPeer(ctx context.Context, n nodeRef) {
	for _, addr := range m.addresses(n.ID) {
		hp := hostPort(addr)
		dctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		conn, _, err := websocket.Dial(dctx, "wss://"+hp+"/peer/sync", &websocket.DialOptions{HTTPClient: m.client(hp),
			CompressionMode: websocket.CompressionContextTakeover})
		cancel()
		if err != nil {
			continue
		}
		m.mu.Lock()
		m.lastAddr[n.ID] = addr
		m.mu.Unlock()
		s := newSession(m, conn, n.ID, hp, true)
		_ = s.run(ctx)
		return
	}
	// Back off a little before the link loop retries.
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
}
