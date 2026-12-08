package pods

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// The name service runs on the pod bridge gateway of every server. Pods in
// a project ask it for names; it answers the names of the asking pod's
// project environment (its aliases, such as compose service names, and pod
// names; also as <name>.<project>.internal) and forwards everything else to
// the server's own resolvers.

// syncPeers lets each project environment's pods talk to each other.
func (m *Module) syncPeers(all []Pod) {
	if m.net == nil || m.netErr != nil {
		return
	}
	groups := map[string][]net.IP{}
	var services, everyone []net.IP
	for _, p := range all {
		ip := net.ParseIP(p.Status.IP).To4()
		if ip == nil {
			continue
		}
		everyone = append(everyone, ip)
		if p.ClusterService {
			services = append(services, ip)
		}
		if k := p.NetworkKey(); k != "" {
			groups[k] = append(groups[k], ip)
		}
	}
	// Cluster services talk to every pod (and every pod to them).
	for i, s := range services {
		for j, o := range everyone {
			groups[fmt.Sprintf("~svc/%d/%d", i, j)] = []net.IP{s, o}
		}
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	list := make([][]net.IP, 0, len(groups))
	for _, k := range keys {
		list = append(list, groups[k])
	}
	if err := m.net.SetPeers(list); err != nil {
		m.log.Warn("project network rules", "err", err)
	}
}

func (m *Module) startDNS(ctx context.Context) {
	addr := net.JoinHostPort(m.net.Gateway.String(), "53")
	pc, err := net.ListenPacket("udp4", addr)
	if err != nil {
		m.log.Warn("pod name service unavailable; project pods use public DNS (no service names)", "err", err)
		return
	}
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		pc.Close()
		m.log.Warn("pod name service unavailable (tcp)", "err", err)
		return
	}
	m.dnsUp.Store(true)
	go func() {
		<-ctx.Done()
		pc.Close()
		ln.Close()
	}()
	go m.serveUDP(pc)
	go m.serveTCP(ln)
}

func (m *Module) serveUDP(pc net.PacketConn) {
	buf := make([]byte, 1500)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		q := append([]byte(nil), buf[:n]...)
		src := from.(*net.UDPAddr).IP
		go func() {
			if resp := m.answer(q, src, false); resp != nil {
				_, _ = pc.WriteTo(resp, from)
			}
		}()
	}
}

func (m *Module) serveTCP(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			src := c.RemoteAddr().(*net.TCPAddr).IP
			r := bufio.NewReader(c)
			for {
				var l uint16
				if err := binary.Read(r, binary.BigEndian, &l); err != nil {
					return
				}
				q := make([]byte, l)
				if _, err := io.ReadFull(r, q); err != nil {
					return
				}
				resp := m.answer(q, src, true)
				if resp == nil {
					return
				}
				out := make([]byte, 2+len(resp))
				binary.BigEndian.PutUint16(out, uint16(len(resp)))
				copy(out[2:], resp)
				if _, err := c.Write(out); err != nil {
					return
				}
			}
		}()
	}
}

// podByIP finds the pod a query came from.
func (m *Module) podByIP(ip net.IP) (Pod, bool) {
	s := ip.String()
	for _, p := range m.List() {
		if p.Status.IP == s && p.Node == m.c.NodeID {
			return p, true
		}
	}
	return Pod{}, false
}

// resolveName returns the addresses of name within the querying pod's
// network, and whether the name is one the name service owns.
func (m *Module) resolveName(from Pod, name string) ([]net.IP, bool) {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if svc, ok := strings.CutSuffix(name, ".cluster.internal"); ok {
		if p, found := m.Get(svc); found && p.ClusterService && p.Status.IP != "" {
			if ip := net.ParseIP(p.Status.IP).To4(); ip != nil {
				return []net.IP{ip}, true
			}
		}
		return nil, true
	}
	key := from.NetworkKey()
	if key == "" {
		return nil, false
	}
	internal := strings.HasSuffix(name, ".internal")
	if internal {
		rest := strings.TrimSuffix(name, ".internal")
		label, project, ok := strings.Cut(rest, ".")
		if !ok || project != from.Project {
			return nil, true // another project's name: not visible
		}
		name = label
	} else if strings.Contains(name, ".") {
		return nil, false
	}
	var out []net.IP
	for _, p := range m.List() {
		if p.NetworkKey() != key || p.Status.IP == "" {
			continue
		}
		match := p.Name == name
		for _, a := range p.Aliases {
			match = match || a == name
		}
		if match {
			if ip := net.ParseIP(p.Status.IP).To4(); ip != nil {
				out = append(out, ip)
			}
		}
	}
	return out, internal || len(out) > 0
}

func (m *Module) answer(query []byte, src net.IP, tcp bool) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(query)
	if err != nil {
		return nil
	}
	qs, err := p.AllQuestions()
	if err != nil || len(qs) != 1 {
		return m.forward(query, tcp)
	}
	q := qs[0]
	from, ok := m.podByIP(src)
	if ok && (q.Type == dnsmessage.TypeA || q.Type == dnsmessage.TypeAAAA) {
		ips, owned := m.resolveName(from, q.Name.String())
		if owned {
			return reply(h, q, ips)
		}
	}
	return m.forward(query, tcp)
}

// reply builds an authoritative answer; no addresses means NXDOMAIN for A
// and an empty answer for AAAA (pods have IPv4 only).
func reply(h dnsmessage.Header, q dnsmessage.Question, ips []net.IP) []byte {
	rh := dnsmessage.Header{ID: h.ID, Response: true, Authoritative: true, RecursionDesired: h.RecursionDesired, RecursionAvailable: true}
	if len(ips) == 0 && q.Type == dnsmessage.TypeA {
		rh.RCode = dnsmessage.RCodeNameError
	}
	b := dnsmessage.NewBuilder(make([]byte, 0, 512), rh)
	b.EnableCompression()
	_ = b.StartQuestions()
	_ = b.Question(q)
	_ = b.StartAnswers()
	if q.Type == dnsmessage.TypeA {
		for _, ip := range ips {
			var a [4]byte
			copy(a[:], ip.To4())
			_ = b.AResource(dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 5}, dnsmessage.AResource{A: a})
		}
	}
	out, err := b.Finish()
	if err != nil {
		return nil
	}
	return out
}

var (
	upstreamMu   sync.Mutex
	upstreams    []string
	upstreamRead time.Time
)

// resolvers returns the server's own name servers (from /etc/resolv.conf,
// re-read every minute), falling back to public ones.
func resolvers() []string {
	upstreamMu.Lock()
	defer upstreamMu.Unlock()
	if time.Since(upstreamRead) < time.Minute && len(upstreams) > 0 {
		return upstreams
	}
	upstreamRead = time.Now()
	var out []string
	if b, err := os.ReadFile("/etc/resolv.conf"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) >= 2 && f[0] == "nameserver" && net.ParseIP(f[1]) != nil {
				out = append(out, net.JoinHostPort(f[1], "53"))
			}
		}
	}
	if len(out) == 0 {
		out = []string{"1.1.1.1:53", "8.8.8.8:53"}
	}
	upstreams = out
	return out
}

func (m *Module) forward(query []byte, tcp bool) []byte {
	for _, up := range resolvers() {
		var resp []byte
		var err error
		if tcp {
			resp, err = exchangeTCP(up, query)
		} else {
			resp, err = exchangeUDP(up, query)
		}
		if err == nil && len(resp) > 0 {
			return resp
		}
	}
	return nil
}

func exchangeUDP(server string, query []byte) ([]byte, error) {
	c, err := net.DialTimeout("udp", server, 2*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write(query); err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	n, err := c.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

func exchangeTCP(server string, query []byte) ([]byte, error) {
	c, err := net.DialTimeout("tcp", server, 3*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	msg := make([]byte, 2+len(query))
	binary.BigEndian.PutUint16(msg, uint16(len(query)))
	copy(msg[2:], query)
	if _, err := c.Write(msg); err != nil {
		return nil, err
	}
	var l uint16
	if err := binary.Read(c, binary.BigEndian, &l); err != nil {
		return nil, err
	}
	resp := make([]byte, l)
	_, err = io.ReadFull(c, resp)
	return resp, err
}
