package cluster

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
)

// ForwardedHeader marks requests already forwarded once (loop protection).
const ForwardedHeader = "X-Cloudify-Forwarded"

// Forward implements pods.Forwarder: it proxies the request (including
// WebSocket upgrades) to the node that owns the resource. The target node
// authenticates the original credentials itself.
func (m *Module) Forward(w http.ResponseWriter, r *http.Request, nodeID string) {
	if r.Header.Get(ForwardedHeader) != "" {
		api.Error(w, http.StatusLoopDetected, "forward_loop", "request was already forwarded once")
		return
	}
	addrs := m.addresses(nodeID)
	if len(addrs) == 0 {
		api.Error(w, http.StatusServiceUnavailable, "node_unreachable", "the node hosting this pod has no reachable address")
		return
	}
	n, _ := m.nodes.Get(nodeID)
	if !m.connected(nodeID) && !n.Online(time.Now()) {
		api.Error(w, http.StatusServiceUnavailable, "node_offline", fmt.Sprintf("server %s is offline", n.Name))
		return
	}
	hp := hostPort(addrs[0])
	target := &url.URL{Scheme: "https", Host: hp}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host // keep console host so the target routes it to the API
			pr.Out.Header.Set(ForwardedHeader, m.c.NodeID)
			// The client's address as this server worked it out (the
			// target believes it from a cluster server).
			pr.Out.Header.Set("CF-Connecting-IP", api.ClientIP(pr.In))
		},
		Transport:     m.client(hp).Transport,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			api.Error(w, http.StatusBadGateway, "node_unreachable", "could not reach the pod's server: "+err.Error())
		},
	}
	rp.ServeHTTP(w, r)
}

// RemoteDial opens a raw stream to addr (a pod IP:port) via nodeID.
func (m *Module) RemoteDial(ctx context.Context, nodeID, network, addr string) (net.Conn, error) {
	if network == "udp" {
		return m.dialUDP(ctx, nodeID, addr)
	}
	if network != "tcp" {
		return nil, errors.New("only tcp and udp can be relayed between nodes")
	}
	var lastErr error
	for _, a := range m.addresses(nodeID) {
		hp := hostPort(a)
		d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: m.pki.ClientTLS()}
		raw, err := d.DialContext(ctx, "tcp", hp)
		if err != nil {
			lastErr = err
			continue
		}
		req := fmt.Sprintf("POST /peer/dial?network=tcp&addr=%s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: cloudify-stream\r\nContent-Length: 0\r\n\r\n",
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
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			raw.Close()
			lastErr = fmt.Errorf("peer refused stream: %d %s", resp.StatusCode, b)
			continue
		}
		_ = raw.SetDeadline(time.Time{})
		return &bufConn{Conn: raw, r: br}, nil
	}
	if lastErr == nil {
		lastErr = errors.New("node has no addresses")
	}
	return nil, lastErr
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (c *bufConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

// handleDial relays a stream to a pod on this node. Only addresses inside
// this node's pod subnet are allowed.
func (m *Module) handleDial(w http.ResponseWriter, r *http.Request) {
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
	up, err := net.DialTimeout("tcp", addr, 10*time.Second)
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
	if n := brw.Reader.Buffered(); n > 0 {
		b, _ := brw.Reader.Peek(n)
		_, _ = up.Write(b)
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, conn); closeWrite(up); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, up); closeWrite(conn); done <- struct{}{} }()
	<-done
	<-done
	conn.Close()
	up.Close()
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

// PeerRouteProvider modules mount extra mTLS-only routes on the peer port.
type PeerRouteProvider interface {
	PeerRoutes(r chi.Router)
}

// PeerDo performs a request against a peer node's peer port.
func (m *Module) PeerDo(ctx context.Context, nodeID, method, path string, body io.Reader) (*http.Response, error) {
	var lastErr error
	for _, a := range m.addresses(nodeID) {
		hp := hostPort(a)
		req, err := http.NewRequestWithContext(ctx, method, "https://"+hp+path, body)
		if err != nil {
			return nil, err
		}
		resp, err := m.client(hp).Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		return resp, nil
	}
	if lastErr == nil {
		lastErr = errors.New("node has no reachable address")
	}
	return nil, lastErr
}

// PeerID returns the authenticated peer node id of a peer request.
func PeerID(r *http.Request) string { id, _ := r.Context().Value(peerCtxKey{}).(string); return id }

// Connected reports whether a live link to nodeID exists.
func (m *Module) Connected(nodeID string) bool { return m.connected(nodeID) }

// PeerAlive reports whether a server answers on the peer API (any HTTP
// answer counts, even from an older version without the route).
func (m *Module) PeerAlive(ctx context.Context, nodeID string) bool {
	resp, err := m.PeerDo(ctx, nodeID, http.MethodGet, "/peer/failover/ping", nil)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}
