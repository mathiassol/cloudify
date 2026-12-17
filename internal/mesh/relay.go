package mesh

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// The relay carries already WireGuard-encrypted packets over a WebSocket
// through Cloudflare when no direct UDP path works. A node dials the peer's
// relay hostname (its own small tunnel); the connection is bidirectional, so
// only one side of a pair needs a reachable relay host.

const relayHeader = "X-Cloudify-Mesh"

type relayConn struct {
	peer string
	ws   *websocket.Conn
	out  chan []byte
	at   time.Time
	once sync.Once
}

func (r *relayConn) close() { r.once.Do(func() { r.ws.CloseNow() }) }

func relayMsg(from, to string, ts int64) []byte {
	return []byte(fmt.Sprintf("mesh-relay:%s:%s:%d", from, to, ts))
}

// relayToken authenticates "from" to "to" with the cluster key (its current
// generation).
func (m *Module) relayToken(from, to string, ts int64) string {
	mac := m.c.Keys.MAC(relayMsg(from, to, ts))
	return from + "." + strconv.FormatInt(ts, 10) + "." + base64.RawURLEncoding.EncodeToString(mac)
}

// verifyRelayToken accepts a token made with any accepted key generation, so
// relays keep working while servers switch to a rotated key one by one.
func (m *Module) verifyRelayToken(tok string) (string, bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return "", false
	}
	ts, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Since(time.Unix(ts, 0)).Abs() > 5*time.Minute {
		return "", false
	}
	sum, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", false
	}
	return parts[0], m.c.Keys.Verify(relayMsg(parts[0], m.c.NodeID, ts), sum) // constant time (hmac.Equal)
}

// handleRelay accepts a relay connection from another node.
func (m *Module) handleRelay(w http.ResponseWriter, r *http.Request) {
	from, ok := m.verifyRelayToken(r.Header.Get(relayHeader))
	if !ok || !m.knownPeer(from) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	m.runRelay(r.Context(), from, ws)
}

// dialRelay connects to a peer's relay hostname (at most one dial at a time).
func (m *Module) dialRelay(peer string) {
	m.mu.Lock()
	ps := m.peers[peer]
	if ps == nil || ps.relayHost == "" || m.dialing[peer] || m.relays[peer] != nil {
		m.mu.Unlock()
		return
	}
	host := ps.relayHost
	m.dialing[peer] = true
	m.mu.Unlock()
	go func() {
		defer func() { m.mu.Lock(); delete(m.dialing, peer); m.mu.Unlock() }()
		ctx, cancel := context.WithTimeout(m.ctx, 20*time.Second)
		hdr := http.Header{}
		hdr.Set(relayHeader, m.relayToken(m.c.NodeID, peer, time.Now().Unix()))
		ws, _, err := websocket.Dial(ctx, "wss://"+host+"/api/v1/mesh/relay", &websocket.DialOptions{HTTPHeader: hdr})
		cancel()
		if err != nil {
			m.log.Debug("relay dial failed", "peer", peer, "err", err)
			return
		}
		m.runRelay(m.ctx, peer, ws)
	}()
}

func (m *Module) runRelay(ctx context.Context, peer string, ws *websocket.Conn) {
	ws.SetReadLimit(1 << 16)
	rc := &relayConn{peer: peer, ws: ws, out: make(chan []byte, 512), at: time.Now()}
	m.mu.Lock()
	if old := m.relays[peer]; old != nil {
		old.close()
	}
	m.relays[peer] = rc
	m.mu.Unlock()
	m.log.Info("mesh relay connected", "peer", peer)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() {
		m.mu.Lock()
		if m.relays[peer] == rc {
			delete(m.relays, peer)
		}
		m.mu.Unlock()
		rc.close()
	}()
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case p := <-rc.out:
				wctx, c := context.WithTimeout(ctx, 10*time.Second)
				err := ws.Write(wctx, websocket.MessageBinary, p)
				c()
				if err != nil {
					cancel()
					return
				}
			case <-t.C:
				pctx, c := context.WithTimeout(ctx, 10*time.Second)
				err := ws.Ping(pctx)
				c()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageBinary && len(data) > 0 {
			m.bind.injectRelay(peer, data)
		}
	}
}

// relaySend implements engine: queue a packet on the peer's relay, dialing
// one if needed. Packets are dropped while no relay exists (WireGuard retries).
func (m *Module) relaySend(peer string, pkt []byte) error {
	m.mu.Lock()
	rc := m.relays[peer]
	m.mu.Unlock()
	if rc == nil {
		m.dialRelay(peer)
		return nil
	}
	buf := append([]byte(nil), pkt...)
	select {
	case rc.out <- buf:
	default:
	}
	return nil
}
