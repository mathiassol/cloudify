package edge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/cloudflare"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/pods"
)

// Endpoint kinds.
const (
	KindHTTP = "http"
	KindTCP  = "tcp"
	KindUDP  = "udp"
)

// Endpoint states.
const (
	StateActive       = "active"
	StatePending      = "pending"
	StateError        = "error"
	StateNeedsForward = "needs_forward"
)

// EndpointStatus is maintained by the pod's node.
type EndpointStatus struct {
	State       string `json:"state"`
	Message     string `json:"message,omitempty"`
	ForwardHint string `json:"forwardHint,omitempty"`
	PublicIP    string `json:"publicIp,omitempty"` // where DNS points
	UPnP        bool   `json:"upnp,omitempty"`
	// Direct: the pod's server has the public IP itself (no router to pass).
	Direct bool `json:"direct,omitempty"`
	// Via: the node that accepts connections for this endpoint when the pod's
	// own server cannot (forwarded to the pod over the cluster mesh).
	Via       string    `json:"via,omitempty"`
	ViaName   string    `json:"viaName,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Endpoint publishes a pod port on a hostname.
type Endpoint struct {
	ID         string   `json:"id"`
	Host       string   `json:"host"`
	Zone       string   `json:"zone,omitempty"`
	ZoneID     string   `json:"zoneId,omitempty"`
	Kind       string   `json:"kind"`
	Pod        string   `json:"pod"`
	Port       int      `json:"port"`
	PublicPort int      `json:"publicPort,omitempty"`
	SRV        string   `json:"srv,omitempty"`
	DNSRecords []string `json:"dnsRecords,omitempty"` // record ids we own
	// HTTP options (see options.go).
	Path         string            `json:"path,omitempty"`
	StripPath    bool              `json:"stripPath,omitempty"`
	Redirect     string            `json:"redirect,omitempty"`
	HTTPSOnly    bool              `json:"httpsOnly,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	Auth         *BasicAuth        `json:"auth,omitempty"`
	AllowIPs     []string          `json:"allowIps,omitempty"`
	AccessEmails []string          `json:"accessEmails,omitempty"`
	AccessApp    string            `json:"accessApp,omitempty"` // Cloudflare Access application id
	// Mode of an HTTP endpoint: "tunnel" (Cloudflare) or "direct" (HTTPS on
	// the server itself, see direct.go). Empty is the tunnel.
	Mode      string         `json:"mode,omitempty"`
	Status    EndpointStatus `json:"status"`
	CreatedAt time.Time      `json:"createdAt"`
	CreatedBy string         `json:"createdBy,omitempty"`
}

var hostRe = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// Wildcard reports whether a hostname is a wildcard (*.apps.example.dev).
func Wildcard(host string) bool { return strings.HasPrefix(host, "*.") }

// covers reports whether a wildcard hostname covers host (one label deep,
// like DNS wildcards).
func covers(wild, host string) bool {
	if !Wildcard(wild) {
		return false
	}
	rest, ok := strings.CutSuffix(host, wild[1:])
	return ok && rest != "" && !strings.Contains(rest, ".")
}

// CreateInput is the endpoint create body.
type CreateInput struct {
	Host       string `json:"host"`
	Kind       string `json:"kind"`
	Pod        string `json:"pod"`
	Port       int    `json:"port"`
	PublicPort int    `json:"publicPort,omitempty"`
	SRV        string `json:"srv,omitempty"`
	// ReplaceDNS removes existing records on the hostname that are not used
	// by anything in Cloudify (instead of failing with dns_conflict).
	ReplaceDNS bool `json:"replaceDns,omitempty"`
	// Mode is "tunnel", "direct" or empty (the tunnel for domains in
	// Cloudflare, direct HTTPS for others when it is on).
	Mode string `json:"mode,omitempty"`
	Options
}

// reservedPorts cannot be used as public TCP/UDP ports: SSH, the console,
// DNS and DHCP for pods (served on the pod bridge's gateway) and the
// WireGuard mesh.
var reservedPorts = map[int]bool{22: true, 53: true, 67: true, 7080: true, 7443: true, defaultMeshPort: true}

// defaultMeshPort is the mesh's WireGuard port unless meshPort is set
// (mesh.DefaultPort; the mesh package imports this one).
const defaultMeshPort = 51820

func (m *Module) reservedPort(port int) bool {
	return reservedPorts[port] || port == m.c.Cfg.MeshPort
}

// errAccessDirect: Cloudflare Access only applies to traffic through
// Cloudflare, and direct endpoints have unproxied DNS.
var errAccessDirect = api.BadRequest("Cloudflare Access needs the endpoint to be served through Cloudflare (tunnel mode), not HTTPS without Cloudflare")

// relayHosts lists the servers' relay hostnames (cfy-<node>.<zone>).
func (m *Module) relayHosts(s ClusterSettings) []string {
	var out []string
	if rh := m.NodeRelayHost(); rh != "" {
		out = append(out, rh)
	}
	if s.ZoneName != "" {
		for _, n := range m.nodes.List() {
			out = append(out, relayHostFor(n.ID, s.ZoneName))
		}
	}
	return out
}

// reservedCovered returns the console or relay hostname that host is or (as
// a wildcard) covers, or "". Those names are never served by an endpoint.
func (m *Module) reservedCovered(host string, s ClusterSettings) string {
	for _, h := range append([]string{s.ConsoleHost}, m.relayHosts(s)...) {
		if h != "" && (h == host || covers(host, h)) {
			return h
		}
	}
	return ""
}

// reservedHost reports whether a request for host belongs to Cloudify
// itself (the console or a relay hostname) rather than to an endpoint.
func (m *Module) reservedHost(host string, s ClusterSettings) bool {
	if host == "" {
		return false
	}
	if host == s.ConsoleHost || host == m.NodeRelayHost() {
		return true
	}
	// Any server's relay name, including servers that joined since.
	label, ok := strings.CutSuffix(host, "."+s.ZoneName)
	return ok && s.ZoneName != "" && strings.HasPrefix(label, "cfy-") && !strings.Contains(label, ".")
}

// principal is who acts: the request's principal, else the user by.
func (m *Module) principal(ctx context.Context, by string) *authz.Principal {
	if p := authz.From(ctx); p != nil && (by == "" || p.UserID == by) {
		return p
	}
	if by == "" {
		return nil
	}
	if u, ok := m.c.Module("auth").(interface {
		PrincipalForUser(string) (*authz.Principal, bool)
	}); ok {
		if p, ok := u.PrincipalForUser(by); ok {
			return p
		}
	}
	return nil
}

// mayShareHost checks that whoever adds an endpoint for pod on host (or
// changes the path of endpoint self) may manage every pod already published
// on that hostname (or, for a wildcard, on the names it covers): a new path
// or wildcard takes requests away from them.
func (m *Module) mayShareHost(ctx context.Context, by, pod, host, self string, existing []Endpoint) error {
	var others []string
	for _, e := range existing {
		if e.ID == self || (e.Pod == pod && pod != "") || (e.Host != host && !covers(host, e.Host)) {
			continue
		}
		others = append(others, e.Pod)
	}
	if len(others) == 0 {
		return nil
	}
	p := m.principal(ctx, by)
	for _, o := range others {
		res := "pod:" + o
		if o == "" {
			res = "*" // a redirect: only someone allowed every endpoint
		}
		if !p.Can(ActManage, res) {
			return api.E(http.StatusForbidden, "host_in_use", "%s is already published by a pod you may not manage", host)
		}
	}
	return nil
}

// Create validates the request, writes DNS (rolling back on failure) and
// stores the endpoint.
func (m *Module) Create(ctx context.Context, in CreateInput, by string) (*Endpoint, error) {
	in.Host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(in.Host), "."))
	if in.Kind == "" {
		in.Kind = KindHTTP
	}
	if !hostRe.MatchString(in.Host) {
		return nil, api.BadRequest("%q is not a valid hostname", in.Host)
	}
	if in.Kind != KindHTTP && in.Kind != KindTCP && in.Kind != KindUDP {
		return nil, api.BadRequest("kind must be http, tcp or udp")
	}
	redirectOnly := in.Kind == KindHTTP && in.Redirect != nil && strings.TrimSpace(*in.Redirect) != "" && in.Pod == ""
	if Wildcard(in.Host) && in.Kind != KindHTTP {
		return nil, api.BadRequest("wildcard hostnames are for HTTP endpoints")
	}
	var pod pods.Pod
	if !redirectOnly {
		if in.Port < 1 || in.Port > 65535 {
			return nil, api.BadRequest("port out of range")
		}
		var ok bool
		if pod, ok = m.pods.Get(in.Pod); !ok {
			return nil, api.BadRequest("unknown pod %q", in.Pod)
		}
	} else {
		in.Port = 0
	}
	s := m.Settings()
	if in.Host == s.ConsoleHost {
		return nil, api.Conflict("%s is the console domain", in.Host)
	}
	if m.reservedHost(in.Host, s) {
		return nil, api.Conflict("%s is reserved for Cloudify's own relay hostnames", in.Host)
	}
	// A wildcard over the console or relay names never serves them (route
	// skips them), but it does catch every other name in the zone: only
	// someone allowed every endpoint may create one.
	if h := m.reservedCovered(in.Host, s); h != "" && !m.principal(ctx, by).Can(ActManage, "*") {
		return nil, api.E(http.StatusForbidden, "host_in_use", "%s covers %s and every other name in the domain: it needs permission for all endpoints", in.Host, h)
	}
	if in.Kind != KindHTTP {
		if in.PublicPort == 0 {
			in.PublicPort = in.Port
		}
		if in.PublicPort < 1 || in.PublicPort > 65535 || m.reservedPort(in.PublicPort) {
			return nil, api.BadRequest("public port %d is not allowed", in.PublicPort)
		}
		if (in.PublicPort == 80 || in.PublicPort == 443) && m.DirectSettings().Enabled {
			return nil, api.BadRequest("public port %d is used by HTTPS without Cloudflare", in.PublicPort)
		}
	} else {
		in.PublicPort, in.SRV = 0, ""
	}
	ep := Endpoint{ID: ids.New(), Host: in.Host, Kind: in.Kind, Pod: pod.Name, Port: in.Port, PublicPort: in.PublicPort, SRV: in.SRV,
		CreatedAt: time.Now().UTC(), CreatedBy: by, Status: EndpointStatus{State: StatePending, UpdatedAt: time.Now().UTC()}}
	if err := applyOptions(&ep, in.Options); err != nil {
		return nil, err
	}
	existing, _ := m.endpoints.List()
	if err := m.mayShareHost(ctx, by, pod.Name, in.Host, "", existing); err != nil {
		return nil, err
	}
	var sameHost, wildcard *Endpoint
	for i, e := range existing {
		if e.Host == in.Host && (e.Kind == KindHTTP) != (in.Kind == KindHTTP) {
			return nil, api.Conflict("%s is already published as a %s endpoint", in.Host, e.Kind)
		}
		if e.Host == in.Host && e.Kind == KindHTTP && in.Kind == KindHTTP {
			if e.Path == ep.Path {
				return nil, api.Conflict("%s%s is already published (endpoint %s)", in.Host, ep.Path, e.ID)
			}
			sameHost = &existing[i]
		}
		if in.Kind == KindHTTP && e.Kind == KindHTTP && covers(e.Host, in.Host) && len(e.DNSRecords) > 0 {
			wildcard = &existing[i]
		}
		if in.Kind != KindHTTP && e.Kind == in.Kind && e.PublicPort == in.PublicPort {
			return nil, api.Conflict("public %s port %d is already used by %s", in.Kind, in.PublicPort, e.Host)
		}
	}
	if ep.Kind == KindHTTP && sameHost == nil && wildcard == nil {
		mode, err := m.httpMode(ctx, in.Mode, ep.Host)
		if err != nil {
			return nil, err
		}
		ep.Mode = mode
		if mode == ModeDirect && Wildcard(ep.Host) {
			return nil, api.BadRequest("wildcard hostnames need a domain in Cloudflare: HTTPS without Cloudflare gets certificates for one name at a time")
		}
	}
	mode := ep.Mode
	if sameHost != nil {
		mode = sameHost.Mode
	} else if wildcard != nil {
		mode = wildcard.Mode
	}
	if mode == ModeDirect && len(ep.AccessEmails) > 0 {
		return nil, errAccessDirect
	}
	switch {
	case sameHost != nil:
		// Another path on a published hostname: its DNS serves this one too.
		ep.Zone, ep.ZoneID, ep.Status, ep.Mode = sameHost.Zone, sameHost.ZoneID, sameHost.Status, sameHost.Mode
	case wildcard != nil:
		ep.Zone, ep.ZoneID, ep.Mode = wildcard.Zone, wildcard.ZoneID, wildcard.Mode
		ep.Status = EndpointStatus{State: StateActive, Message: "served through " + wildcard.Host, UpdatedAt: time.Now().UTC()}
	case ep.Mode == ModeDirect:
		if err := m.publishDirect(ctx, &ep, pod.Node); err != nil {
			return nil, err
		}
	case m.Configured():
		if err := m.publishDNS(ctx, &ep, pod, in.ReplaceDNS); err != nil {
			return nil, err
		}
	default:
		ep.Status.Message = "Cloudflare is not configured: DNS was not created"
	}
	if err := m.endpoints.Put(ep.ID, ep); err != nil {
		m.unpublishDNS(ctx, ep)
		return nil, err
	}
	m.refresh()
	return &ep, nil
}

// publishDNS creates the records for ep; on any failure it deletes the
// records it created (and restores ones it replaced) so no partial state is
// left behind. Existing records on the name fail with dns_conflict (listing
// them) unless replace is set and none of them is in use by Cloudify.
func (m *Module) publishDNS(ctx context.Context, ep *Endpoint, pod pods.Pod, replace bool) error {
	cf, err := m.CF()
	if err != nil {
		return err
	}
	zones, err := m.Zones(ctx)
	if err != nil {
		return err
	}
	zone, ok := cloudflare.ZoneFor(zones, ep.Host)
	if !ok {
		return api.BadRequest("%s is not in any of your Cloudflare zones", ep.Host)
	}
	ep.Zone, ep.ZoneID = zone.Name, zone.ID
	var created []string
	var replaced []cloudflare.DNSRecord
	rollback := func() {
		for _, id := range created {
			_ = cf.DeleteDNS(context.Background(), zone.ID, id)
		}
		for _, r := range replaced {
			r.ID = ""
			_, _ = cf.CreateDNS(context.Background(), zone.ID, r)
		}
	}
	conflicts, err := m.dnsConflicts(ctx, cf, zone.ID, ep)
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		for _, c := range conflicts {
			if c.protected() {
				return api.E(http.StatusConflict, "dns_in_use", "%s already has a %s record used by %s", c.Name, c.Type, c.Label).
					WithDetails(map[string]any{"records": conflicts})
			}
		}
		if !replace {
			return api.E(http.StatusConflict, "dns_conflict", "%s already has DNS records in Cloudflare", ep.Host).
				WithDetails(map[string]any{"records": conflicts})
		}
		for _, c := range conflicts {
			var proxied *bool
			if c.Type != "SRV" {
				p := c.Proxied
				proxied = &p
			}
			if err := cf.DeleteDNS(ctx, zone.ID, c.ID); err != nil {
				rollback()
				return fmt.Errorf("remove existing %s record: %w", c.Type, err)
			}
			replaced = append(replaced, cloudflare.DNSRecord{Type: c.Type, Name: c.Name, Content: c.Content, Data: c.Data, Proxied: proxied, TTL: c.TTL, Comment: c.Comment})
		}
	}
	comment := "Cloudify endpoint " + ep.ID + " (pod " + ep.Pod + ")"
	switch ep.Kind {
	case KindHTTP:
		proxied := true
		rec, err := cf.CreateDNS(ctx, zone.ID, cloudflare.DNSRecord{Type: "CNAME", Name: ep.Host, Content: cloudflare.TunnelTarget(m.Settings().TunnelID),
			Proxied: &proxied, TTL: 1, Comment: comment})
		if err != nil {
			rollback()
			return fmt.Errorf("create DNS: %w", err)
		}
		created = append(created, rec.ID)
		ep.Status = EndpointStatus{State: StateActive, UpdatedAt: time.Now().UTC()}
	default:
		ip := m.publicIPFor(pod.Node)
		if ip == "" {
			rollback()
			return api.E(http.StatusConflict, "no_public_ip", "the pod's server has no known public IPv4 address")
		}
		proxied := false
		rec, err := cf.CreateDNS(ctx, zone.ID, cloudflare.DNSRecord{Type: "A", Name: ep.Host, Content: ip, Proxied: &proxied, TTL: 300, Comment: comment})
		if err != nil {
			rollback()
			return fmt.Errorf("create DNS: %w", err)
		}
		created = append(created, rec.ID)
		if ep.SRV != "" && ep.Kind == KindTCP {
			srv, err := cf.CreateDNS(ctx, zone.ID, cloudflare.DNSRecord{Type: "SRV", Name: srvName(ep), TTL: 300, Comment: comment,
				Data: map[string]any{"priority": 0, "weight": 5, "port": ep.PublicPort, "target": ep.Host}})
			if err != nil {
				rollback()
				return fmt.Errorf("create SRV: %w", err)
			}
			created = append(created, srv.ID)
		}
		ep.Status = EndpointStatus{State: StatePending, PublicIP: ip, Message: "waiting for the pod's server to open the port", UpdatedAt: time.Now().UTC()}
	}
	ep.DNSRecords = created
	return nil
}

func (m *Module) unpublishDNS(ctx context.Context, ep Endpoint) {
	if ep.ZoneID == "" {
		return
	}
	cf, err := m.CF()
	if err != nil {
		return
	}
	done := map[string]bool{}
	for _, id := range ep.DNSRecords {
		done[id] = true
		if err := cf.DeleteDNS(ctx, ep.ZoneID, id); err != nil {
			m.log.Warn("delete DNS record", "endpoint", ep.ID, "record", id, "err", err)
		}
	}
	// Records re-created later (dynamic DNS, gateway changes) carry the
	// endpoint id in their comment: remove those too.
	names := []string{ep.Host}
	if ep.SRV != "" {
		names = append(names, srvName(&ep))
	}
	for _, name := range names {
		recs, err := cf.ListDNS(ctx, ep.ZoneID, name, "")
		if err != nil {
			continue
		}
		for _, r := range recs {
			if !done[r.ID] && strings.HasPrefix(r.Comment, "Cloudify endpoint "+ep.ID) {
				_ = cf.DeleteDNS(ctx, ep.ZoneID, r.ID)
			}
		}
	}
}

// Delete removes an endpoint and its DNS records.
func (m *Module) Delete(ctx context.Context, id string) error {
	ep, ok, _ := m.endpoints.Get(id)
	if !ok {
		return api.ErrNotFound
	}
	all, _ := m.endpoints.List()
	var heir *Endpoint
	var covered []string
	for i, e := range all {
		if e.ID == ep.ID {
			continue
		}
		if e.Host == ep.Host && e.Kind == ep.Kind && heir == nil {
			heir = &all[i]
		}
		if covers(ep.Host, e.Host) && len(e.DNSRecords) == 0 && len(ep.DNSRecords) > 0 {
			covered = append(covered, e.Host)
		}
	}
	if len(covered) > 0 && heir == nil {
		return api.E(http.StatusConflict, "wildcard_in_use", "%s still serves %s; delete those endpoints first", ep.Host, strings.Join(covered, ", "))
	}
	if ep.AccessApp != "" {
		m.removeAccess(ctx, ep)
	}
	if heir != nil {
		// Another path still uses the hostname: it keeps the DNS records.
		if len(ep.DNSRecords) > 0 {
			_, _ = m.endpoints.PatchLive(heir.ID, map[string]any{"dnsRecords": append(heir.DNSRecords, ep.DNSRecords...)})
		}
	} else {
		m.unpublishDNS(ctx, ep)
	}
	if err := m.endpoints.Delete(id); err != nil {
		return err
	}
	m.refresh()
	return nil
}

// Update changes an endpoint's HTTP options (and Cloudflare Access).
func (m *Module) Update(ctx context.Context, id string, o Options) (*Endpoint, error) {
	ep, ok, _ := m.endpoints.Get(id)
	if !ok {
		return nil, api.ErrNotFound
	}
	before := ep.Path
	if err := applyOptions(&ep, o); err != nil {
		return nil, err
	}
	if ep.Path != before {
		all, _ := m.endpoints.List()
		for _, e := range all {
			if e.ID != ep.ID && e.Host == ep.Host && e.Path == ep.Path {
				return nil, api.Conflict("%s%s is already published (endpoint %s)", ep.Host, ep.Path, e.ID)
			}
		}
		// A new path takes requests from the other endpoints on the hostname.
		if err := m.mayShareHost(ctx, "", ep.Pod, ep.Host, ep.ID, all); err != nil {
			return nil, err
		}
	}
	if o.AccessEmails != nil {
		if err := m.syncAccess(ctx, &ep); err != nil {
			return nil, err
		}
	}
	if err := m.endpoints.Put(ep.ID, ep); err != nil {
		return nil, err
	}
	m.refresh()
	return &ep, nil
}

func (m *Module) handleUpdate(w http.ResponseWriter, r *http.Request) error {
	ep, ok, _ := m.endpoints.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	p := authz.From(r.Context())
	if !p.Can(ActManage, "pod:"+ep.Pod) {
		return api.ErrForbidden
	}
	var o Options
	if err := api.Decode(r, &o); err != nil {
		return err
	}
	out, err := m.Update(r.Context(), ep.ID, o)
	if err != nil {
		return err
	}
	out.Auth = redactAuth(out.Auth)
	api.OK(w, map[string]any{"endpoint": out})
	return nil
}

// redactAuth hides the password hash from API answers.
func redactAuth(a *BasicAuth) *BasicAuth {
	if a == nil {
		return nil
	}
	return &BasicAuth{User: a.User}
}

func (m *Module) publicIPFor(nodeID string) string {
	if n, ok := m.nodes.Get(nodeID); ok {
		if n.PublicIP != "" {
			return n.PublicIP
		}
		return n.Hardware.PublicIP
	}
	return ""
}

// ForPod lists endpoints of a pod.
func (m *Module) ForPod(pod string) []Endpoint {
	l, _ := m.endpoints.FindBy("pod", pod)
	return l
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	podFilter := r.URL.Query().Get("pod")
	l, err := m.endpoints.List()
	if err != nil {
		return err
	}
	out := []Endpoint{}
	for _, e := range l {
		if (podFilter == "" || e.Pod == podFilter) && ((e.Pod != "" && p.Can(ActView, "pod:"+e.Pod)) || (e.Pod == "" && p.Can(ActView, "*"))) {
			e.DNSRecords = nil
			e.Auth = redactAuth(e.Auth)
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	api.OK(w, map[string]any{"endpoints": out, "configured": m.Configured()})
	return nil
}

func (m *Module) handleCreate(w http.ResponseWriter, r *http.Request) error {
	var in CreateInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	p := authz.From(r.Context())
	// A redirect has no pod: it needs the permission for every endpoint, or
	// someone allowed one pod could take over any hostname.
	if (in.Pod != "" && !p.Can(ActManage, "pod:"+in.Pod)) || (in.Pod == "" && !p.Can(ActManage, "*")) {
		return api.ErrForbidden
	}
	ep, err := m.Create(r.Context(), in, p.UserID)
	if err == nil && len(ep.AccessEmails) > 0 {
		if aerr := m.syncAccess(r.Context(), ep); aerr == nil {
			_ = m.endpoints.Put(ep.ID, *ep)
		} else {
			ep.Status.Message = "Cloudflare Access was not set up: " + aerr.Error()
			_ = m.endpoints.Put(ep.ID, *ep)
		}
	}
	if err != nil {
		return err
	}
	ep.Auth = redactAuth(ep.Auth)
	api.JSON(w, http.StatusCreated, map[string]any{"endpoint": ep})
	return nil
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) error {
	ep, ok, _ := m.endpoints.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	if !authz.From(r.Context()).Can(ActManage, "pod:"+ep.Pod) {
		return api.ErrForbidden
	}
	if err := m.Delete(r.Context(), ep.ID); err != nil {
		return err
	}
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// CreateFromDeploy creates endpoints requested in a template deploy.
func (m *Module) CreateFromDeploy(ctx context.Context, r *http.Request, pod *pods.Pod, raw []json.RawMessage) ([]any, error) {
	p := authz.From(r.Context())
	ctx = authz.With(ctx, p) // host checks in Create act as the deployer
	var out []any
	for _, b := range raw {
		var in CreateInput
		if err := json.Unmarshal(b, &in); err != nil {
			return out, api.BadRequest("invalid endpoint: %v", err)
		}
		in.Pod = pod.Name
		if !p.Can(ActManage, "pod:"+pod.Name) {
			return out, api.ErrForbidden
		}
		ep, err := m.Create(ctx, in, p.UserID)
		if err != nil {
			return out, err
		}
		out = append(out, ep)
	}
	return out, nil
}

func (m *Module) setStatus(id string, st EndpointStatus) {
	ep, ok, _ := m.endpoints.Get(id)
	if !ok {
		return
	}
	old := ep.Status
	st.UpdatedAt = old.UpdatedAt
	if old == st {
		return
	}
	st.UpdatedAt = time.Now().UTC()
	b, _ := json.Marshal(st)
	var raw map[string]any
	_ = json.Unmarshal(b, &raw)
	_, _ = m.endpoints.PatchLive(id, map[string]any{"status": raw})
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// List returns every endpoint.
func (m *Module) List() []Endpoint {
	l, _ := m.endpoints.List()
	return l
}

// Retarget points every endpoint of one pod at another (zero-downtime
// deploys switch traffic this way). It returns how many endpoints moved.
func (m *Module) Retarget(from, to string) (int, error) {
	all, err := m.endpoints.List()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range all {
		if e.Pod != from {
			continue
		}
		if _, err := m.endpoints.PatchLive(e.ID, map[string]any{"pod": to}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// EndpointsOf lists the endpoints that point at a pod.
func (m *Module) EndpointsOf(pod string) []Endpoint {
	all, _ := m.endpoints.List()
	var out []Endpoint
	for _, e := range all {
		if e.Pod == pod {
			out = append(out, e)
		}
	}
	return out
}
