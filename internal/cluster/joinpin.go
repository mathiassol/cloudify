package cluster

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"strings"
)

// Joining without Cloudflare (LAN mode). The console is plain HTTP there, so
// a join command that fetched its script from it would hand the join token,
// and the cluster's fingerprint, to anyone on the network path. Instead the
// command fetches the script from this server's peer port over TLS, pinned
// to this server's own key (curl --pinnedpubkey), and the joining server only
// talks to the peer port, pinned to the cluster CA.

// keyPin is curl's pin of this server's peer certificate key:
// base64(sha256(SubjectPublicKeyInfo)).
func (m *Module) keyPin() string {
	if m.pki == nil || len(m.pki.NodeTLS.Certificate) == 0 {
		return ""
	}
	c, err := x509.ParseCertificate(m.pki.NodeTLS.Certificate[0])
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// lanMode reports whether joiners reach this cluster without Cloudflare.
func (m *Module) lanMode() bool {
	return m.edge == nil || m.edge.Settings().ConsoleHost == ""
}

// peerPort is the port of the peer listener.
func (m *Module) peerPort() string {
	if _, p, err := net.SplitHostPort(m.c.Cfg.PeerListen); err == nil && p != "" {
		return p
	}
	return fmt.Sprint(DefaultPeerPort)
}

// requestHost is the host name or address a request was sent to.
func requestHost(r *http.Request) string {
	h := r.Host
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	return strings.Trim(h, "[]")
}

// joinFetch is how a joining server fetches its script: the URL and, in LAN
// mode, the key pin curl must check.
func (m *Module) joinFetch(r *http.Request, tok string) (url, pin string) {
	if !m.lanMode() {
		return m.baseURL(r) + "/join/" + tok, ""
	}
	host := requestHost(r)
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "https://" + host + ":" + m.peerPort() + "/join/" + tok, m.keyPin()
}

// joinCommand is the one line people run on a new server.
func joinCommand(url, pin string) string {
	if pin == "" {
		return fmt.Sprintf("curl -fsSL %s | sudo bash", url)
	}
	// -k: the certificate is the cluster's own; the pin is what proves it.
	return fmt.Sprintf("curl -fsSL --pinnedpubkey 'sha256//%s' -k %s | sudo bash", pin, url)
}

// consoleURL is the console address joiners download binaries from. A script
// served on the peer port names the LAN console, not the peer port itself.
func (m *Module) consoleURL(r *http.Request) string {
	if !m.lanMode() || r.TLS == nil {
		return m.baseURL(r)
	}
	port := "7080"
	if _, p, err := net.SplitHostPort(m.c.Cfg.Listen); err == nil && p != "" {
		port = p
	}
	host := requestHost(r)
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "http://" + host + ":" + port
}
