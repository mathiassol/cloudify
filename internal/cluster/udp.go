package cluster

import (
	"bufio"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"context"
)

// UDP between servers: a UDP endpoint whose pod runs on another server (a
// gateway relays it) sends datagrams over a peer stream, each framed with a
// 2-byte length. The far side keeps one UDP socket to the pod per stream.

// packetConn turns a stream into a connected datagram socket.
type packetConn struct {
	net.Conn
	r   *bufio.Reader
	wmu sync.Mutex
}

func (p *packetConn) Read(b []byte) (int, error) {
	var l [2]byte
	if _, err := io.ReadFull(p.r, l[:]); err != nil {
		return 0, err
	}
	n := int(binary.BigEndian.Uint16(l[:]))
	if n > len(b) {
		// Too large for the reader's buffer: drop the rest, like UDP does.
		if _, err := io.ReadFull(p.r, b); err != nil {
			return 0, err
		}
		_, err := p.r.Discard(n - len(b))
		return len(b), err
	}
	return io.ReadFull(p.r, b[:n])
}

func (p *packetConn) Write(b []byte) (int, error) {
	if len(b) > 65535 {
		return 0, errors.New("datagram too large")
	}
	buf := make([]byte, 2+len(b))
	binary.BigEndian.PutUint16(buf, uint16(len(b)))
	copy(buf[2:], b)
	p.wmu.Lock()
	defer p.wmu.Unlock()
	if _, err := p.Conn.Write(buf); err != nil {
		return 0, err
	}
	return len(b), nil
}

// dialUDP opens a datagram stream to addr (a pod address) on another server.
func (m *Module) dialUDP(ctx context.Context, nodeID, addr string) (net.Conn, error) {
	var lastErr error = errors.New("node has no addresses")
	for _, a := range m.addresses(nodeID) {
		hp := hostPort(a)
		d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: m.pki.ClientTLS()}
		raw, err := d.DialContext(ctx, "tcp", hp)
		if err != nil {
			lastErr = err
			continue
		}
		req := fmt.Sprintf("POST /peer/dial-udp?addr=%s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: cloudify-stream\r\nContent-Length: 0\r\n\r\n",
			url.QueryEscape(addr), hp)
		_ = raw.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.WriteString(raw, req); err != nil {
			raw.Close()
			lastErr = err
			continue
		}
		br := bufio.NewReader(raw)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			raw.Close()
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusSwitchingProtocols {
			raw.Close()
			lastErr = fmt.Errorf("peer refused UDP stream: %d (an older server?)", resp.StatusCode)
			continue
		}
		_ = raw.SetDeadline(time.Time{})
		return &packetConn{Conn: raw, r: br}, nil
	}
	return nil, lastErr
}

// handleDialUDP relays datagrams between a stream and a pod's UDP port.
func (m *Module) handleDialUDP(w http.ResponseWriter, r *http.Request) {
	addr := r.URL.Query().Get("addr")
	host, _, err := net.SplitHostPort(addr)
	ip := net.ParseIP(host)
	self, serr := m.nodes.Self()
	if err != nil || ip == nil || serr != nil {
		http.Error(w, "bad address", http.StatusBadRequest)
		return
	}
	_, subnet, _ := net.ParseCIDR(self.Subnet())
	if !subnet.Contains(ip) {
		http.Error(w, "address outside pod network", http.StatusForbidden)
		return
	}
	up, err := net.Dial("udp", addr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: cloudify-stream\r\n\r\n")
	pc := &packetConn{Conn: conn, r: brw.Reader}
	done := make(chan struct{}, 2)
	go func() { // stream → pod
		buf := make([]byte, 65535)
		for {
			n, err := pc.Read(buf)
			if err != nil {
				break
			}
			_, _ = up.Write(buf[:n])
		}
		done <- struct{}{}
	}()
	go func() { // pod → stream; a quiet flow ends after three minutes
		buf := make([]byte, 65535)
		for {
			_ = up.SetReadDeadline(time.Now().Add(3 * time.Minute))
			n, err := up.Read(buf)
			if err != nil {
				break
			}
			if _, err := pc.Write(buf[:n]); err != nil {
				break
			}
		}
		done <- struct{}{}
	}()
	<-done
	conn.Close()
	up.Close()
	<-done
}
