package edge

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/cloudflare"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/store"
)

func zoneFor(zones []cloudflare.Zone, host string) (cloudflare.Zone, bool) {
	return cloudflare.ZoneFor(zones, strings.TrimPrefix(host, "*."))
}

// HTTPS without Cloudflare (opt-in). Servers with a public IP answer on
// ports 80 and 443 themselves and get certificates from Let's Encrypt (or
// another ACME CA) when a hostname is first visited. HTTP endpoints in
// direct mode point their DNS at such a server: an unproxied A record when
// the domain is in Cloudflare, or a record the user creates at their own DNS
// provider. Port 80 answers ACME challenges and redirects to HTTPS.

// Endpoint modes (HTTP).
const (
	ModeTunnel = "tunnel" // through the Cloudflare tunnel (default with Cloudflare)
	ModeDirect = "direct" // HTTPS on the server itself
)

// DirectSettings turn HTTPS without Cloudflare on (cluster-wide).
type DirectSettings struct {
	Enabled bool   `json:"enabled"`
	Email   string `json:"email,omitempty"` // for the CA's expiry notices
	// Directory is the ACME directory (default Let's Encrypt).
	Directory string `json:"directory,omitempty"`
	// Servers that answer (node ids); empty means every server with a
	// public IP of its own.
	Servers []string `json:"servers,omitempty"`
}

// DirectSettings returns the cluster's direct HTTPS settings (replicated,
// in the settings collection).
func (m *Module) DirectSettings() DirectSettings {
	var s DirectSettings
	if raw, ok, _ := m.c.Store.GetRaw("settings", "direct"); ok {
		_ = jsonUnmarshal(raw, &s)
	}
	return s
}

// directServer reports whether a server answers direct HTTPS.
func (m *Module) directServer(n nodes.Node, s DirectSettings) bool {
	if !s.Enabled || n.Removed {
		return false
	}
	if len(s.Servers) > 0 {
		for _, id := range s.Servers {
			if id == n.ID {
				return true
			}
		}
		return false
	}
	return n.PublicDirect && n.PublicIP != ""
}

// directTarget picks the server an endpoint's DNS points at: the pod's
// server when it answers, else the first one that does.
func (m *Module) directTarget(podNode string) (nodes.Node, bool) {
	s := m.DirectSettings()
	var first *nodes.Node
	for _, n := range m.nodes.List() {
		if !m.directServer(n, s) || n.Cordoned {
			continue
		}
		if n.ID == podNode {
			return n, true
		}
		if first == nil {
			c := n
			first = &c
		}
	}
	if first == nil {
		return nodes.Node{}, false
	}
	return *first, true
}

// direct is this server's listener state.
type direct struct {
	mu      sync.Mutex
	on      bool
	sig     string
	servers []*http.Server
	mgr     *autocert.Manager
	err     string
}

func (m *Module) directLoop(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		m.syncDirect()
		select {
		case <-ctx.Done():
			m.stopDirect()
			return
		case <-t.C:
		}
	}
}

func (m *Module) syncDirect() {
	s := m.DirectSettings()
	self, _ := m.nodes.Get(m.c.NodeID)
	want := m.directServer(self, s)
	sig := fmt.Sprint(want, s.Directory, s.Email)
	m.dir.mu.Lock()
	same := m.dir.sig == sig
	m.dir.mu.Unlock()
	if same {
		return
	}
	m.stopDirect()
	m.dir.mu.Lock()
	m.dir.sig = sig
	m.dir.mu.Unlock()
	if want {
		if err := m.startDirect(s); err != nil {
			m.log.Warn("direct HTTPS unavailable on this server", "err", err)
			m.dir.mu.Lock()
			m.dir.err, m.dir.sig = err.Error(), "" // retry on the next round
			m.dir.mu.Unlock()
		}
	}
}

// acmeClient builds the ACME client; CLOUDIFY_ACME_CA names a PEM file of
// extra roots to trust for the directory (test CAs such as Pebble).
func acmeClient(dir string) (*acme.Client, error) {
	c := &acme.Client{DirectoryURL: dir}
	if c.DirectoryURL == "" {
		c.DirectoryURL = autocert.DefaultACMEDirectory
	}
	if f := os.Getenv("CLOUDIFY_ACME_CA"); f != "" {
		pem, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		pool, _ := x509.SystemCertPool()
		if pool == nil {
			pool = x509.NewCertPool()
		}
		pool.AppendCertsFromPEM(pem)
		c.HTTPClient = &http.Client{Timeout: time.Minute, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	}
	return c, nil
}

func (m *Module) startDirect(s DirectSettings) error {
	client, err := acmeClient(s.Directory)
	if err != nil {
		return err
	}
	mgr := &autocert.Manager{
		Prompt: autocert.AcceptTOS,
		Cache:  autocert.DirCache(m.c.Cfg.DataPath("acme")),
		Email:  s.Email,
		Client: client,
		// Certificates only for names with an endpoint of their own: a name
		// under a wildcard would let anyone make us request certificates for
		// random names and use up the CA's rate limit for the domain.
		HostPolicy: func(_ context.Context, host string) error {
			if m.hostExact(strings.ToLower(host)) {
				return nil
			}
			return fmt.Errorf("no endpoint for %s", host)
		},
	}
	tlsCfg := mgr.TLSConfig()
	tlsCfg.MinVersion = tls.VersionTLS12
	handler := http.HandlerFunc(m.serveDirect)
	ln443, err := net.Listen("tcp", m.directAddr(443))
	if err != nil {
		return fmt.Errorf("port 443: %w", err)
	}
	ln80, err := net.Listen("tcp", m.directAddr(80))
	if err != nil {
		ln443.Close()
		return fmt.Errorf("port 80: %w", err)
	}
	s443 := &http.Server{Handler: handler, TLSConfig: tlsCfg, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}
	s80 := &http.Server{Handler: mgr.HTTPHandler(http.HandlerFunc(m.redirectHTTPS)), ReadHeaderTimeout: 15 * time.Second}
	go func() { _ = s443.Serve(tls.NewListener(ln443, tlsCfg)) }()
	go func() { _ = s80.Serve(ln80) }()
	m.dir.mu.Lock()
	m.dir.on, m.dir.servers, m.dir.mgr, m.dir.err = true, []*http.Server{s443, s80}, mgr, ""
	m.dir.mu.Unlock()
	m.log.Info("direct HTTPS on", "ports", "80, 443")
	return nil
}

// directAddr is where direct HTTPS listens (tests move the ports).
func (m *Module) directAddr(port int) string {
	if m.DirectPorts != nil {
		return m.DirectPorts(port)
	}
	return fmt.Sprintf(":%d", port)
}

func (m *Module) stopDirect() {
	m.dir.mu.Lock()
	servers := m.dir.servers
	m.dir.on, m.dir.servers, m.dir.mgr = false, nil, nil
	m.dir.mu.Unlock()
	for _, s := range servers {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.Shutdown(ctx)
		cancel()
	}
}

// hostExact reports whether a hostname has a direct HTTP endpoint of its own.
func (m *Module) hostExact(host string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, e := range m.byHost[host] {
		if e.Mode == ModeDirect {
			return true
		}
	}
	return false
}

// hostServed reports whether a hostname belongs to an HTTP endpoint.
func (m *Module) hostServed(host string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.byHost[host]; ok {
		return true
	}
	if i := strings.IndexByte(host, '.'); i > 0 {
		_, ok := m.byHost["*"+host[i:]]
		return ok
	}
	return false
}

func (m *Module) serveDirect(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	// Only direct endpoints: tunnel ones may rely on Cloudflare (Access, the
	// WAF) that a request here would skip. The console is not served here.
	if ep, ok := m.routeMode(host, r.URL.Path, true); ok {
		m.serveEndpoint(w, r, ep)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, notFoundPage)
}

func (m *Module) redirectHTTPS(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if !m.hostServed(strings.ToLower(host)) {
		http.NotFound(w, r)
		return
	}
	u := *r.URL
	u.Scheme, u.Host = "https", host
	http.Redirect(w, r, u.String(), http.StatusMovedPermanently)
}

// DirectStatus is this server's direct HTTPS state.
func (m *Module) DirectStatus() map[string]any {
	m.dir.mu.Lock()
	defer m.dir.mu.Unlock()
	return map[string]any{"listening": m.dir.on, "error": m.dir.err}
}

// ---- endpoints ----

// publishDirect points an HTTP endpoint at a direct HTTPS server: an
// unproxied A record when the domain is in Cloudflare, else instructions.
func (m *Module) publishDirect(ctx context.Context, ep *Endpoint, podNode string) error {
	target, ok := m.directTarget(podNode)
	if !ok {
		return api.E(http.StatusConflict, "no_direct_server", "no server answers HTTPS directly; turn on HTTPS without Cloudflare for a server with a public IP")
	}
	ip := target.PublicIP
	if m.Configured() {
		if zones, err := m.Zones(ctx); err == nil {
			if zone, ok := zoneFor(zones, ep.Host); ok {
				ep.Zone, ep.ZoneID = zone.Name, zone.ID
				if err := m.publishDirectDNS(ctx, ep, ip, target.PublicIPv6); err != nil {
					return err
				}
				ep.Status = EndpointStatus{State: StateActive, PublicIP: ip, Direct: true, Via: target.ID, ViaName: target.Name,
					Message: "HTTPS on " + target.Name + "; the certificate is issued on the first visit", UpdatedAt: time.Now().UTC()}
				return nil
			}
		}
	}
	msg := fmt.Sprintf("Create an A record for %s pointing at %s", ep.Host, ip)
	if target.PublicIPv6 != "" {
		msg += fmt.Sprintf(" (and AAAA at %s)", target.PublicIPv6)
	}
	msg += " at your DNS provider. The certificate is issued on the first visit after that."
	ep.Status = EndpointStatus{State: StatePending, PublicIP: ip, Direct: true, Via: target.ID, ViaName: target.Name, Message: msg,
		ForwardHint: fmt.Sprintf("%s A %s", ep.Host, ip), UpdatedAt: time.Now().UTC()}
	return nil
}

// ---- API ----

func (m *Module) directRoutes(r chi.Router) {
	r.Route("/edge/direct", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleGetDirect))
		r.With(authz.Require("settings.manage", authz.Any)).Put("/", api.Handler(m.handlePutDirect))
	})
}

func (m *Module) handleGetDirect(w http.ResponseWriter, r *http.Request) error {
	s := m.DirectSettings()
	servers := []map[string]any{}
	for _, n := range m.nodes.List() {
		if n.Removed {
			continue
		}
		servers = append(servers, map[string]any{"id": n.ID, "name": n.Name, "publicIp": n.PublicIP, "publicIpv6": n.PublicIPv6,
			"publicDirect": n.PublicDirect, "answers": m.directServer(n, s)})
	}
	api.OK(w, map[string]any{"direct": s, "servers": servers, "here": m.DirectStatus()})
	return nil
}

func (m *Module) handlePutDirect(w http.ResponseWriter, r *http.Request) error {
	var in DirectSettings
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	in.Email = strings.TrimSpace(in.Email)
	if in.Enabled && in.Email != "" && !strings.Contains(in.Email, "@") {
		return api.BadRequest("%q is not an email address", in.Email)
	}
	if in.Directory != "" && !strings.HasPrefix(in.Directory, "https://") {
		return api.BadRequest("the ACME directory must be an https:// address")
	}
	for _, id := range in.Servers {
		if _, ok := m.nodes.Get(id); !ok {
			return api.BadRequest("unknown server %q", id)
		}
	}
	if in.Enabled {
		for _, e := range m.List() {
			if e.Kind != KindHTTP && (e.PublicPort == 80 || e.PublicPort == 443) {
				return api.E(http.StatusConflict, "port_in_use", "%s uses public port %d, which HTTPS without Cloudflare needs", e.Host, e.PublicPort)
			}
		}
	}
	if err := store.NewCollection[DirectSettings](m.c.Store, "settings").Put("direct", in); err != nil {
		return err
	}
	m.c.Audit(r, "edge.direct", "settings", map[string]any{"enabled": in.Enabled})
	go m.syncDirect()
	api.OK(w, map[string]any{"direct": in})
	return nil
}

// publishDirectDNS creates the unproxied A (and AAAA) records of a direct
// endpoint, refusing to touch records it does not own.
func (m *Module) publishDirectDNS(ctx context.Context, ep *Endpoint, ip, ip6 string) error {
	cf, err := m.CF()
	if err != nil {
		return err
	}
	conflicts, err := m.dnsConflicts(ctx, cf, ep.ZoneID, ep)
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		return api.E(http.StatusConflict, "dns_conflict", "%s already has DNS records in Cloudflare", ep.Host).
			WithDetails(map[string]any{"records": conflicts})
	}
	comment := "Cloudify endpoint " + ep.ID + " (pod " + ep.Pod + ")"
	proxied := false
	var created []string
	for typ, addr := range map[string]string{"A": ip, "AAAA": ip6} {
		if addr == "" {
			continue
		}
		rec, err := cf.CreateDNS(ctx, ep.ZoneID, cloudflare.DNSRecord{Type: typ, Name: ep.Host, Content: addr, Proxied: &proxied, TTL: 300, Comment: comment})
		if err != nil {
			for _, id := range created {
				_ = cf.DeleteDNS(context.Background(), ep.ZoneID, id)
			}
			return fmt.Errorf("create DNS: %w", err)
		}
		created = append(created, rec.ID)
	}
	ep.DNSRecords = created
	return nil
}

// httpMode decides how an HTTP endpoint is served.
func (m *Module) httpMode(ctx context.Context, want, host string) (string, error) {
	direct := m.DirectSettings().Enabled
	switch want {
	case ModeDirect:
		if !direct {
			return "", api.BadRequest("HTTPS without Cloudflare is off (Settings → General)")
		}
		return ModeDirect, nil
	case ModeTunnel:
		return ModeTunnel, nil
	case "":
	default:
		return "", api.BadRequest("mode must be tunnel or direct")
	}
	if m.Configured() {
		if zones, err := m.Zones(ctx); err == nil {
			if _, ok := zoneFor(zones, host); ok {
				return ModeTunnel, nil
			}
		}
	}
	if direct {
		return ModeDirect, nil // a domain outside Cloudflare
	}
	return ModeTunnel, nil
}
