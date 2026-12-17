package builds

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mathiassol/cloudify/internal/api"
)

// Calls to Git hosts go to addresses people type in (a self-hosted GitLab or
// Forgejo), so they must not reach this machine, cloud metadata or the
// cluster's own control ports. Private LAN addresses stay allowed: a
// self-hosted Git server on the LAN is the common case.

// errBlockedAddr is a dial the guard refused.
var errBlockedAddr = errors.New("that address is not allowed for a Git host (this server, link-local or the cluster's own ports)")

// blockedIP reports addresses no Git host lives at.
func (m *Module) blockedIP(ip net.IP) bool {
	if ip.IsLoopback() {
		return !m.allowLoopback
	}
	return ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast()
}

func portOf(hostport string) int {
	_, p, err := net.SplitHostPort(hostport)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

// ownEndpoint reports this cluster's own API and peer ports: any server's
// advertised peer address, and this server's listen and peer ports on any of
// its own addresses.
func (m *Module) ownEndpoint(ip net.IP, port int) bool {
	if m.nodes != nil {
		for _, n := range m.nodes.List() {
			for _, a := range n.Addresses {
				h, p, err := net.SplitHostPort(a)
				if err != nil {
					continue
				}
				if pi, _ := strconv.Atoi(p); pi == port {
					if nip := net.ParseIP(h); nip != nil && nip.Equal(ip) {
						return true
					}
					if ips, err := net.LookupIP(h); err == nil {
						for _, x := range ips {
							if x.Equal(ip) {
								return true
							}
						}
					}
				}
			}
		}
	}
	if m.c == nil {
		return false
	}
	own := false
	for _, a := range []string{m.c.Cfg.Listen, m.c.Cfg.PeerListen} {
		if p := portOf(a); p != 0 && p == port {
			own = true
		}
	}
	if !own {
		return false
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true // unknown: refuse
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return ip.IsLoopback()
}

// dialControl checks the address actually dialled, after DNS resolution, so
// a name that later resolves elsewhere (DNS rebinding) cannot get around it.
func (m *Module) dialControl(_, address string, _ syscall.RawConn) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return errBlockedAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || m.blockedIP(ip) {
		return errBlockedAddr
	}
	p, _ := strconv.Atoi(port)
	if m.ownEndpoint(ip, p) {
		return errBlockedAddr
	}
	return nil
}

// newHostClient is the HTTP client for Git host APIs: no proxy from the
// environment, guarded dials, no redirects to other hosts.
func (m *Module) newHostClient() *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: m.dialControl}
	tr := &http.Transport{
		DialContext:           d.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          20,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 || req.URL.Host != via[0].URL.Host {
				return http.ErrUseLastResponse
			}
			return nil
		}}
}

// checkBase validates an address Cloudify sends a token to (or a Git host
// sends webhooks to): https, or plain http only to a private LAN address.
func (m *Module) checkBase(ctx context.Context, raw, what string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", api.BadRequest("%s must be an https:// address", what)
	}
	if u.Scheme == "https" {
		return raw, nil
	}
	var ips []net.IP
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		ips = []net.IP{ip}
	} else {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		addrs, err := net.DefaultResolver.LookupIPAddr(cctx, u.Hostname())
		if err != nil || len(addrs) == 0 {
			return "", api.BadRequest("%s: %s does not resolve", what, u.Hostname())
		}
		for _, a := range addrs {
			ips = append(ips, a.IP)
		}
	}
	for _, ip := range ips {
		if !(ip.IsPrivate() || (m.allowLoopback && ip.IsLoopback())) {
			return "", api.BadRequest("%s must use https:// (plain http:// is only for a server on your own network)", what)
		}
	}
	return raw, nil
}
