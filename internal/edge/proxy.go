package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mathiassol/cloudify/internal/cloudflare"
	"github.com/mathiassol/cloudify/internal/hardware"
	"github.com/mathiassol/cloudify/internal/pods"
)

// hostRouter sends console traffic to the API/console and endpoint hosts to
// their pods. Unknown hosts get a small 404 page.
func (m *Module) hostRouter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		m.mu.RLock()
		ep, isEndpoint := m.byHost[host]
		m.mu.RUnlock()
		if isEndpoint && ep.Kind == KindHTTP {
			m.proxyHTTP(w, r, ep)
			return
		}
		s := m.Settings()
		if rh := m.NodeRelayHost(); rh != "" && host == rh {
			// The node relay hostname only serves the mesh relay.
			if r.URL.Path == "/api/v1/mesh/relay" {
				next.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
			return
		}
		if s.ConsoleHost == "" || host == s.ConsoleHost || m.c.Cfg.Dev || host == "localhost" || host == "127.0.0.1" {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, notFoundPage)
	})
}

const notFoundPage = `<!doctype html><meta charset="utf-8"><title>Not found</title><body style="font-family:system-ui;background:#f7f7f8;color:#1b1b20;display:grid;place-items:center;height:100vh;margin:0"><div style="text-align:center"><h1 style="font-weight:600">Nothing here yet</h1><p style="color:#6b6b75">This domain is not connected to a Cloudify pod.</p></div>`

// dialPod connects to a pod port, locally or through the owning node.
func (m *Module) dialPod(ctx context.Context, pod pods.Pod, network string, port int) (net.Conn, error) {
	if pod.Status.IP == "" {
		return nil, errors.New("pod has no IP (not running)")
	}
	addr := net.JoinHostPort(pod.Status.IP, strconv.Itoa(port))
	if pod.Node == m.c.NodeID {
		d := net.Dialer{Timeout: 10 * time.Second}
		return d.DialContext(ctx, network, addr)
	}
	if m.RemoteDial == nil {
		return nil, errors.New("pod runs on another node and peer links are unavailable")
	}
	return m.RemoteDial(ctx, pod.Node, network, addr)
}

var proxies sync.Map // endpoint id -> *httputil.ReverseProxy

func (m *Module) proxyHTTP(w http.ResponseWriter, r *http.Request, ep Endpoint) {
	pod, ok := m.pods.Get(ep.Pod)
	if !ok || pod.Status.Phase != pods.PhaseRunning {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Retry-After", "10")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, strings.Replace(notFoundPage, "Nothing here yet", "Starting up…", 1))
		return
	}
	key := ep.ID + "@" + pod.Status.IP + ":" + pod.Node
	v, ok := proxies.Load(key)
	if !ok {
		target := "http://" + net.JoinHostPort(pod.Status.IP, strconv.Itoa(ep.Port))
		podCopy := pod
		port := ep.Port
		rp := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL.Scheme, pr.Out.URL.Host = "http", strings.TrimPrefix(target, "http://")
				pr.SetXForwarded()
				pr.Out.Host = pr.In.Host
				if ip := pr.In.Header.Get("CF-Connecting-IP"); ip != "" {
					pr.Out.Header.Set("X-Real-IP", ip)
					pr.Out.Header.Set("X-Forwarded-For", ip)
				}
				pr.Out.Header.Set("X-Forwarded-Proto", "https")
			},
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					return m.dialPod(ctx, podCopy, "tcp", port)
				},
				MaxIdleConnsPerHost: 32, IdleConnTimeout: 90 * time.Second, ResponseHeaderTimeout: 5 * time.Minute,
			},
			FlushInterval: -1,
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				m.log.Debug("proxy error", "host", ep.Host, "err", err)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, strings.Replace(notFoundPage, "Nothing here yet", "The app is not responding", 1))
			},
		}
		v, _ = proxies.LoadOrStore(key, rp)
	}
	v.(*httputil.ReverseProxy).ServeHTTP(w, r)
}

// watch rebuilds routing when endpoints or pods change.
func (m *Module) watch(ctx context.Context) {
	defer m.wg.Done()
	ch, cancel := m.c.Store.Subscribe()
	defer cancel()
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-ch:
			switch {
			case c.Col == "endpoints", c.Col == "pods" && c.Field == "status":
				m.refresh()
			case c.Col == "settings" && c.ID == "cluster" && (c.Field == "tunnelToken" || c.Field == "tunnelId"):
				go m.ensureTunnel(ctx)
			}
		case <-t.C:
			m.refresh()
		}
	}
}

// refresh rebuilds the host map and reconciles TCP/UDP listeners. Every node
// listens on every raw endpoint port so a router can forward to any node.
func (m *Module) refresh() {
	l, err := m.endpoints.List()
	if err != nil {
		return
	}
	byHost := map[string]Endpoint{}
	want := map[string]Endpoint{}
	var rules []dnatRule
	var dnatEPs []Endpoint
	for _, e := range l {
		if e.Kind == KindHTTP {
			byHost[e.Host] = e
			continue
		}
		// Pods on this node get kernel forwarding (survives cloudifyd restarts);
		// pods elsewhere are relayed in userspace over the peer link.
		if p, ok := m.pods.Get(e.Pod); ok && p.Node == m.c.NodeID && p.Status.IP != "" && !m.noKernelNAT {
			rules = append(rules, dnatRule{Proto: e.Kind, Port: e.PublicPort, PodIP: p.Status.IP, PodPrt: e.Port})
			dnatEPs = append(dnatEPs, e)
			continue
		}
		want[fmt.Sprintf("%s:%d", e.Kind, e.PublicPort)] = e
	}
	if sig := fmt.Sprint(rules); sig != m.natSig {
		if err := applyDNAT(rules); err != nil {
			if len(rules) > 0 {
				m.log.Info("kernel forwarding unavailable; using userspace relay", "err", err)
			}
			m.noKernelNAT = true
			for _, e := range dnatEPs {
				want[fmt.Sprintf("%s:%d", e.Kind, e.PublicPort)] = e
			}
			dnatEPs = nil
		} else {
			m.natSig = sig
		}
	}
	for _, e := range dnatEPs {
		m.mu.Lock()
		seen := m.exposed[e.ID]
		m.exposed[e.ID] = true
		m.mu.Unlock()
		if !seen {
			go m.exposePort(e)
		}
	}
	m.mu.Lock()
	m.byHost = byHost
	for key, cl := range m.listeners {
		if _, ok := want[key]; !ok {
			_ = cl.Close()
			delete(m.listeners, key)
		}
	}
	var toOpen []Endpoint
	for key, e := range want {
		if _, ok := m.listeners[key]; !ok {
			// Reserve the key so concurrent refreshes do not open it twice.
			m.listeners[key] = pendingListener{}
			toOpen = append(toOpen, e)
		}
	}
	m.mu.Unlock()
	for _, e := range toOpen {
		m.openListener(e)
	}
}

func (m *Module) openListener(e Endpoint) {
	key := fmt.Sprintf("%s:%d", e.Kind, e.PublicPort)
	addr := ":" + strconv.Itoa(e.PublicPort)
	var closer io2Closer
	var err error
	if e.Kind == KindTCP {
		var ln net.Listener
		ln, err = net.Listen("tcp", addr)
		if err == nil {
			closer = ln
			go m.serveTCP(ln, e.ID)
		}
	} else {
		var pc net.PacketConn
		pc, err = net.ListenPacket("udp", addr)
		if err == nil {
			closer = pc
			go m.serveUDP(pc, e.ID)
		}
	}
	pod, _ := m.pods.Get(e.Pod)
	if err != nil {
		m.mu.Lock()
		if _, ok := m.listeners[key].(pendingListener); ok {
			delete(m.listeners, key)
		}
		m.mu.Unlock()
		m.log.Warn("cannot open endpoint port", "endpoint", e.Host, "port", e.PublicPort, "err", err)
		if pod.Node == m.c.NodeID {
			m.setStatus(e.ID, EndpointStatus{State: StateError, Message: fmt.Sprintf("port %d is already in use on this server", e.PublicPort), PublicIP: e.Status.PublicIP})
		}
		return
	}
	m.mu.Lock()
	m.listeners[key] = closer
	m.mu.Unlock()
	if pod.Node == m.c.NodeID {
		go m.exposePort(e)
	}
}

func (m *Module) endpoint(id string) (Endpoint, pods.Pod, bool) {
	e, ok, _ := m.endpoints.Get(id)
	if !ok {
		return e, pods.Pod{}, false
	}
	p, ok := m.pods.Get(e.Pod)
	return e, p, ok
}

func (m *Module) serveTCP(ln net.Listener, id string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			e, p, ok := m.endpoint(id)
			if !ok {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			up, err := m.dialPod(ctx, p, "tcp", e.Port)
			cancel()
			if err != nil {
				return
			}
			defer up.Close()
			pipe(c, up)
		}()
	}
}

func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if tc, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	<-done
}

// serveUDP relays datagrams per client address with an idle timeout.
func (m *Module) serveUDP(pc net.PacketConn, id string) {
	type flow struct {
		up   net.Conn
		last time.Time
	}
	var mu sync.Mutex
	flows := map[string]*flow{}
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for range t.C {
			mu.Lock()
			for k, f := range flows {
				if time.Since(f.last) > 2*time.Minute {
					f.up.Close()
					delete(flows, k)
				}
			}
			n := len(flows)
			mu.Unlock()
			_ = n
		}
	}()
	buf := make([]byte, 65535)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			mu.Lock()
			for _, f := range flows {
				f.up.Close()
			}
			mu.Unlock()
			return
		}
		mu.Lock()
		f := flows[addr.String()]
		if f == nil {
			e, p, ok := m.endpoint(id)
			if !ok || p.Node != m.c.NodeID || p.Status.IP == "" {
				mu.Unlock()
				continue // UDP is relayed only on the pod's own node
			}
			up, err := net.Dial("udp", net.JoinHostPort(p.Status.IP, strconv.Itoa(e.Port)))
			if err != nil {
				mu.Unlock()
				continue
			}
			f = &flow{up: up}
			flows[addr.String()] = f
			go func(client net.Addr, up net.Conn) {
				rb := make([]byte, 65535)
				for {
					_ = up.SetReadDeadline(time.Now().Add(3 * time.Minute))
					n, err := up.Read(rb)
					if err != nil {
						return
					}
					_, _ = pc.WriteTo(rb[:n], client)
				}
			}(addr, up)
		}
		f.last = time.Now()
		mu.Unlock()
		_, _ = f.up.Write(buf[:n])
	}
}

// exposePort tries UPnP on the pod's node and records the outcome.
func (m *Module) exposePort(e Endpoint) {
	lan := hardware.PrimaryIPv4()
	proto := strings.ToUpper(e.Kind)
	ip := m.publicIPFor(m.c.NodeID)
	if err := m.upnpClient().Map(proto, e.PublicPort, lan, "cloudify "+e.Host); err == nil {
		m.setStatus(e.ID, EndpointStatus{State: StateActive, UPnP: true, PublicIP: ip, Message: "port opened automatically with UPnP"})
		return
	} else {
		m.log.Info("UPnP unavailable; manual port forward needed", "endpoint", e.Host, "err", err)
	}
	hint := fmt.Sprintf("Forward %s port %d on your router to %s:%d", proto, e.PublicPort, lan, e.PublicPort)
	m.setStatus(e.ID, EndpointStatus{State: StateNeedsForward, PublicIP: ip, ForwardHint: hint,
		Message: "Your router did not accept an automatic port mapping."})
}

// dynDNSLoop keeps raw endpoint A records pointing at the current public IP
// of the pod's node (home connections change IPs).
func (m *Module) dynDNSLoop(ctx context.Context) {
	defer m.wg.Done()
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !m.Configured() {
			continue
		}
		ip := hardware.PublicIP(ctx)
		if ip == "" {
			continue
		}
		if n, ok := m.nodes.Get(m.c.NodeID); ok && n.PublicIP != ip {
			_ = m.nodes.Collection().Patch(n.ID, map[string]any{"publicIp": ip})
		}
		l, _ := m.endpoints.List()
		for _, e := range l {
			if e.Kind == KindHTTP || e.Status.PublicIP == ip {
				continue
			}
			p, ok := m.pods.Get(e.Pod)
			if !ok || p.Node != m.c.NodeID {
				continue
			}
			if err := m.updateA(ctx, e, ip); err != nil {
				m.log.Warn("dynamic DNS update failed", "host", e.Host, "err", err)
				continue
			}
			st := e.Status
			st.PublicIP = ip
			m.setStatus(e.ID, st)
			m.log.Info("public IP changed; DNS updated", "host", e.Host, "ip", ip)
		}
	}
}

func (m *Module) updateA(ctx context.Context, e Endpoint, ip string) error {
	cf, err := m.CF()
	if err != nil {
		return err
	}
	recs, err := cf.ListDNS(ctx, e.ZoneID, e.Host, "A")
	if err != nil {
		return err
	}
	proxied := false
	for _, r := range recs {
		r.Content, r.Proxied = ip, &proxied
		if _, err := cf.UpdateDNS(ctx, e.ZoneID, r.ID, r); err != nil {
			return err
		}
	}
	if len(recs) == 0 {
		_, err = cf.CreateDNS(ctx, e.ZoneID, cloudflare.DNSRecord{Type: "A", Name: e.Host, Content: ip, Proxied: &proxied, TTL: 300})
	}
	return err
}

// pendingListener reserves a listener slot while it is being opened.
type pendingListener struct{}

func (pendingListener) Close() error { return nil }
