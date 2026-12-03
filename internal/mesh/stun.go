package mesh

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"
)

// Minimal STUN (RFC 5389) binding request/response, sent from the mesh UDP
// socket so the reported address is the NAT mapping WireGuard traffic uses.

const stunMagic = 0x2112A442

// STUNServers are queried to learn this node's public address:port.
// CLOUDIFY_STUN (comma-separated host:port) overrides them, e.g. for networks
// that block public STUN or for tests.
var STUNServers = stunServers()

func stunServers() []string {
	if v := strings.TrimSpace(os.Getenv("CLOUDIFY_STUN")); v != "" {
		var out []string
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return []string{"stun.cloudflare.com:3478", "stun.l.google.com:19302"}
}

// DiscoverPublic asks STUN from the mesh UDP port (before the daemon runs,
// e.g. while joining) so peers learn this node's NAT mapping right away.
func DiscoverPublic(port int, timeout time.Duration) (netip.AddrPort, error) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
	if err != nil {
		return netip.AddrPort{}, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	want := map[[12]byte]bool{}
	for _, s := range STUNServers {
		ua, err := net.ResolveUDPAddr("udp4", s)
		if err != nil {
			continue
		}
		tx, pkt := stunRequest()
		want[tx] = true
		_, _ = c.WriteToUDP(pkt, ua)
	}
	if len(want) == 0 {
		return netip.AddrPort{}, errors.New("no STUN server reachable")
	}
	buf := make([]byte, 1500)
	for {
		n, _, err := c.ReadFromUDP(buf)
		if err != nil {
			return netip.AddrPort{}, err
		}
		if tx, ap, err := parseSTUNResponse(buf[:n]); err == nil && want[tx] {
			return ap, nil
		}
	}
}

func stunRequest() (txid [12]byte, pkt []byte) {
	_, _ = rand.Read(txid[:])
	pkt = make([]byte, 20)
	binary.BigEndian.PutUint16(pkt[0:], 0x0001) // binding request
	binary.BigEndian.PutUint16(pkt[2:], 0)      // no attributes
	binary.BigEndian.PutUint32(pkt[4:], stunMagic)
	copy(pkt[8:], txid[:])
	return txid, pkt
}

// isSTUN reports whether b looks like a STUN message.
func isSTUN(b []byte) bool {
	return len(b) >= 20 && b[0]&0xC0 == 0 && binary.BigEndian.Uint32(b[4:]) == stunMagic
}

// parseSTUNResponse extracts the (XOR-)MAPPED-ADDRESS of a binding success.
func parseSTUNResponse(b []byte) ([12]byte, netip.AddrPort, error) {
	var txid [12]byte
	if !isSTUN(b) || binary.BigEndian.Uint16(b[0:]) != 0x0101 {
		return txid, netip.AddrPort{}, errors.New("not a binding success")
	}
	copy(txid[:], b[8:20])
	length := int(binary.BigEndian.Uint16(b[2:]))
	attrs := b[20:]
	if len(attrs) < length {
		return txid, netip.AddrPort{}, errors.New("truncated")
	}
	attrs = attrs[:length]
	var fallback netip.AddrPort
	for len(attrs) >= 4 {
		typ := binary.BigEndian.Uint16(attrs[0:])
		l := int(binary.BigEndian.Uint16(attrs[2:]))
		if len(attrs) < 4+l {
			break
		}
		v := attrs[4 : 4+l]
		if len(v) >= 8 && v[1] == 0x01 { // IPv4
			port := binary.BigEndian.Uint16(v[2:])
			ip := [4]byte{v[4], v[5], v[6], v[7]}
			switch typ {
			case 0x0020: // XOR-MAPPED-ADDRESS
				port ^= uint16(stunMagic >> 16)
				var mc [4]byte
				binary.BigEndian.PutUint32(mc[:], stunMagic)
				for i := range ip {
					ip[i] ^= mc[i]
				}
				return txid, netip.AddrPortFrom(netip.AddrFrom4(ip), port), nil
			case 0x0001: // MAPPED-ADDRESS
				fallback = netip.AddrPortFrom(netip.AddrFrom4(ip), port)
			}
		}
		attrs = attrs[4+((l+3)&^3):]
	}
	if fallback.IsValid() {
		return txid, fallback, nil
	}
	return txid, netip.AddrPort{}, errors.New("no mapped address")
}
