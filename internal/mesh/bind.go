package mesh

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"

	"golang.zx2c4.com/wireguard/conn"
)

// engine is what the bind needs from the mesh.
type engine interface {
	onSTUN(b []byte)
	onDisco(from netip.AddrPort, b []byte)
	endpointFor(from netip.AddrPort) conn.Endpoint
	directPath(peer string) (netip.AddrPort, bool)
	relaySend(peer string, pkt []byte) error
}

// peerEndpoint is a WireGuard endpoint that means "whichever path to this
// node is best right now": direct UDP or the Cloudflare relay.
type peerEndpoint struct{ id string }

func (e *peerEndpoint) ClearSrc()           {}
func (e *peerEndpoint) SrcToString() string { return "" }
func (e *peerEndpoint) DstToString() string { return "peer:" + e.id }
func (e *peerEndpoint) DstToBytes() []byte  { return []byte("peer:" + e.id) }
func (e *peerEndpoint) DstIP() netip.Addr   { return netip.Addr{} }
func (e *peerEndpoint) SrcIP() netip.Addr   { return netip.Addr{} }

// udpEndpoint is a plain address (WireGuard roaming to an unknown source).
type udpEndpoint struct{ ap netip.AddrPort }

func (e *udpEndpoint) ClearSrc()           {}
func (e *udpEndpoint) SrcToString() string { return "" }
func (e *udpEndpoint) DstToString() string { return e.ap.String() }
func (e *udpEndpoint) DstToBytes() []byte  { b, _ := e.ap.MarshalBinary(); return b }
func (e *udpEndpoint) DstIP() netip.Addr   { return e.ap.Addr() }
func (e *udpEndpoint) SrcIP() netip.Addr   { return netip.Addr{} }

type relayPacket struct {
	from string
	data []byte
}

// magicBind multiplexes WireGuard, STUN and disco on one UDP socket and
// injects packets received over the relay.
type magicBind struct {
	eng     engine
	mu      sync.Mutex
	conn    *net.UDPConn
	port    uint16
	relayIn chan relayPacket
	done    chan struct{}
}

func newBind(eng engine) *magicBind {
	return &magicBind{eng: eng, relayIn: make(chan relayPacket, 1024)}
}

func (b *magicBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != nil {
		return nil, 0, conn.ErrBindAlreadyOpen
	}
	c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: int(port)})
	if err != nil {
		return nil, 0, err
	}
	b.conn = c
	b.port = uint16(c.LocalAddr().(*net.UDPAddr).Port)
	b.done = make(chan struct{})
	return []conn.ReceiveFunc{b.makeRecvUDP(c), b.makeRecvRelay(b.done)}, b.port, nil
}

func (b *magicBind) makeRecvUDP(c *net.UDPConn) conn.ReceiveFunc {
	return func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		for {
			n, from, err := c.ReadFromUDPAddrPort(packets[0])
			if err != nil {
				return 0, err
			}
			from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
			p := packets[0][:n]
			switch {
			case isSTUN(p):
				b.eng.onSTUN(p)
				continue
			case isDisco(p):
				b.eng.onDisco(from, p)
				continue
			}
			sizes[0] = n
			eps[0] = b.eng.endpointFor(from)
			return 1, nil
		}
	}
}

func (b *magicBind) makeRecvRelay(done chan struct{}) conn.ReceiveFunc {
	return func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		select {
		case <-done:
			return 0, net.ErrClosed
		case p := <-b.relayIn:
			sizes[0] = copy(packets[0], p.data)
			eps[0] = &peerEndpoint{id: p.from}
			return 1, nil
		}
	}
}

func (b *magicBind) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn == nil {
		return nil
	}
	err := b.conn.Close()
	close(b.done)
	b.conn = nil
	return err
}

func (b *magicBind) SetMark(uint32) error { return nil }
func (b *magicBind) BatchSize() int       { return 1 }

func (b *magicBind) ParseEndpoint(s string) (conn.Endpoint, error) {
	if id, ok := strings.CutPrefix(s, "peer:"); ok {
		return &peerEndpoint{id: id}, nil
	}
	ap, err := netip.ParseAddrPort(s)
	if err != nil {
		return nil, err
	}
	return &udpEndpoint{ap: ap}, nil
}

func (b *magicBind) Send(bufs [][]byte, ep conn.Endpoint) error {
	switch e := ep.(type) {
	case *peerEndpoint:
		if ap, ok := b.eng.directPath(e.id); ok {
			for _, buf := range bufs {
				if err := b.writeTo(ap, buf); err != nil {
					return err
				}
			}
			return nil
		}
		for _, buf := range bufs {
			if err := b.eng.relaySend(e.id, buf); err != nil {
				return err
			}
		}
		return nil
	case *udpEndpoint:
		for _, buf := range bufs {
			if err := b.writeTo(e.ap, buf); err != nil {
				return err
			}
		}
		return nil
	}
	return errors.New("unknown endpoint type")
}

// writeTo sends a raw datagram from the mesh socket.
func (b *magicBind) writeTo(ap netip.AddrPort, p []byte) error {
	b.mu.Lock()
	c := b.conn
	b.mu.Unlock()
	if c == nil {
		return net.ErrClosed
	}
	_, err := c.WriteToUDPAddrPort(p, ap)
	return err
}

// injectRelay delivers a packet that arrived over the relay.
func (b *magicBind) injectRelay(from string, data []byte) {
	select {
	case b.relayIn <- relayPacket{from: from, data: data}:
	default: // drop under pressure, like a lossy link
	}
}
