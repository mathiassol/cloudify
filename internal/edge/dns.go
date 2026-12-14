package edge

import (
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/cloudflare"
)

// DNS management: list the records of the cluster's Cloudflare zones, show
// which ones Cloudify owns, and remove stale ones. Records owned by a live
// endpoint, the console or a node relay are protected: they are removed by
// deleting what owns them.

// ActDNS is required to see and change DNS records (they span the whole zone).
const ActDNS = "settings.manage"

// Record owners.
const (
	OwnerConsole  = "console"  // the console hostname
	OwnerEndpoint = "endpoint" // a live endpoint
	OwnerRelay    = "relay"    // a node's mesh relay hostname
	OwnerOrphan   = "orphan"   // made by Cloudify, but what made it is gone
	OwnerNone     = ""         // not Cloudify's
)

// DNSRecordView is a record with its owner.
type DNSRecordView struct {
	ID       string         `json:"id"`
	Type     string         `json:"type"`
	Name     string         `json:"name"`
	Content  string         `json:"content,omitempty"`
	Data     map[string]any `json:"data,omitempty"`
	Proxied  bool           `json:"proxied"`
	TTL      int            `json:"ttl,omitempty"`
	Comment  string         `json:"comment,omitempty"`
	Priority *int           `json:"priority,omitempty"`
	Owner    string         `json:"owner"`
	OwnerRef string         `json:"ownerRef,omitempty"` // endpoint id / node id
	Label    string         `json:"label,omitempty"`    // human description of the owner
}

// owners classifies records against the cluster's current state.
type owners struct {
	settings  ClusterSettings
	byRecord  map[string]Endpoint
	endpoints map[string]Endpoint
	nodes     map[string]string // id -> name (live nodes)
}

func (m *Module) owners() owners {
	o := owners{settings: m.Settings(), byRecord: map[string]Endpoint{}, endpoints: map[string]Endpoint{}, nodes: map[string]string{}}
	l, _ := m.endpoints.List()
	for _, e := range l {
		o.endpoints[e.ID] = e
		for _, id := range e.DNSRecords {
			o.byRecord[id] = e
		}
	}
	for _, n := range m.nodes.List() {
		o.nodes[strings.ToLower(n.ID)] = n.Name
	}
	return o
}

func (o owners) classify(r cloudflare.DNSRecord) DNSRecordView {
	v := DNSRecordView{ID: r.ID, Type: r.Type, Name: r.Name, Content: r.Content, Data: r.Data, TTL: r.TTL, Comment: r.Comment, Priority: r.Priority}
	if r.Proxied != nil {
		v.Proxied = *r.Proxied
	}
	tunnelTarget := ""
	if o.settings.TunnelID != "" {
		tunnelTarget = cloudflare.TunnelTarget(o.settings.TunnelID)
	}
	switch {
	case o.settings.ConsoleHost != "" && strings.EqualFold(r.Name, o.settings.ConsoleHost) && (r.Type == "CNAME" || r.Type == "A" || r.Type == "AAAA"):
		v.Owner, v.Label = OwnerConsole, "Cloudify console"
		return v
	}
	if e, ok := o.byRecord[r.ID]; ok {
		v.Owner, v.OwnerRef, v.Label = OwnerEndpoint, e.ID, "Endpoint "+e.Host+" (pod "+e.Pod+")"
		return v
	}
	if id, ok := strings.CutPrefix(r.Comment, "Cloudify endpoint "); ok {
		id, _, _ = strings.Cut(id, " ")
		if e, ok := o.endpoints[id]; ok {
			v.Owner, v.OwnerRef, v.Label = OwnerEndpoint, e.ID, "Endpoint "+e.Host+" (pod "+e.Pod+")"
		} else {
			v.Owner, v.Label = OwnerOrphan, "Left over from a deleted endpoint"
		}
		return v
	}
	if id, ok := strings.CutPrefix(r.Comment, "Cloudify node relay "); ok {
		if name, live := o.nodes[strings.ToLower(strings.TrimSpace(id))]; live {
			v.Owner, v.OwnerRef, v.Label = OwnerRelay, id, "Mesh relay of "+name
		} else {
			v.Owner, v.Label = OwnerOrphan, "Mesh relay of a removed server"
		}
		return v
	}
	if tunnelTarget != "" && strings.EqualFold(r.Content, tunnelTarget) {
		v.Owner, v.Label = OwnerOrphan, "Points at the console tunnel but nothing uses it"
		return v
	}
	return v
}

// protected reports whether deleting the record would break something live.
func (v DNSRecordView) protected() bool {
	return v.Owner == OwnerConsole || v.Owner == OwnerEndpoint || v.Owner == OwnerRelay
}

func (m *Module) zoneByID(ctx context.Context, id string) (cloudflare.Zone, error) {
	zones, err := m.Zones(ctx)
	if err != nil {
		return cloudflare.Zone{}, err
	}
	for _, z := range zones {
		if z.ID == id || strings.EqualFold(z.Name, id) {
			return z, nil
		}
	}
	return cloudflare.Zone{}, api.ErrNotFound
}

func (m *Module) dnsRoutes(r chi.Router) {
	r.Route("/dns", func(r chi.Router) {
		r.Use(authz.Authenticated, authz.Require(ActDNS, authz.Any))
		r.Get("/", api.Handler(m.handleDNSZones))
		r.Get("/{zone}", api.Handler(m.handleDNSRecords))
		r.Post("/{zone}/records", api.Handler(m.handleDNSCreate))
		r.Delete("/{zone}/records/{id}", api.Handler(m.handleDNSDelete))
		r.Post("/{zone}/cleanup", api.Handler(m.handleDNSCleanup))
	})
}

func (m *Module) handleDNSZones(w http.ResponseWriter, r *http.Request) error {
	if !m.Configured() {
		api.OK(w, map[string]any{"configured": false, "zones": []any{}})
		return nil
	}
	zones, err := m.Zones(r.Context())
	if err != nil {
		return err
	}
	out := []map[string]string{}
	for _, z := range zones {
		out = append(out, map[string]string{"id": z.ID, "name": z.Name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["name"] < out[j]["name"] })
	api.OK(w, map[string]any{"configured": true, "zones": out, "consoleZone": m.Settings().ZoneName})
	return nil
}

func (m *Module) zoneRecords(ctx context.Context, zone cloudflare.Zone) ([]DNSRecordView, error) {
	cf, err := m.CF()
	if err != nil {
		return nil, err
	}
	recs, err := cf.ListZoneDNS(ctx, zone.ID)
	if err != nil {
		return nil, err
	}
	o := m.owners()
	out := make([]DNSRecordView, 0, len(recs))
	for _, rec := range recs {
		out = append(out, o.classify(rec))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Type < out[j].Type
	})
	return out, nil
}

func (m *Module) handleDNSRecords(w http.ResponseWriter, r *http.Request) error {
	zone, err := m.zoneByID(r.Context(), chi.URLParam(r, "zone"))
	if err != nil {
		return err
	}
	recs, err := m.zoneRecords(r.Context(), zone)
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"zone": map[string]string{"id": zone.ID, "name": zone.Name}, "records": recs})
	return nil
}

func (m *Module) handleDNSDelete(w http.ResponseWriter, r *http.Request) error {
	zone, err := m.zoneByID(r.Context(), chi.URLParam(r, "zone"))
	if err != nil {
		return err
	}
	recs, err := m.zoneRecords(r.Context(), zone)
	if err != nil {
		return err
	}
	id := chi.URLParam(r, "id")
	for _, rec := range recs {
		if rec.ID != id {
			continue
		}
		if rec.protected() {
			return api.Conflict("%s is in use (%s); remove that instead", rec.Name, rec.Label)
		}
		cf, err := m.CF()
		if err != nil {
			return err
		}
		if err := cf.DeleteDNS(r.Context(), zone.ID, id); err != nil {
			return err
		}
		m.c.Audit(r, "dns.delete", rec.Type+" "+rec.Name, map[string]any{"content": rec.Content, "owner": rec.Owner})
		api.OK(w, map[string]any{"ok": true})
		return nil
	}
	return api.ErrNotFound
}

// handleDNSCleanup removes every orphaned Cloudify record in the zone.
func (m *Module) handleDNSCleanup(w http.ResponseWriter, r *http.Request) error {
	zone, err := m.zoneByID(r.Context(), chi.URLParam(r, "zone"))
	if err != nil {
		return err
	}
	recs, err := m.zoneRecords(r.Context(), zone)
	if err != nil {
		return err
	}
	cf, err := m.CF()
	if err != nil {
		return err
	}
	removed := []string{}
	for _, rec := range recs {
		if rec.Owner != OwnerOrphan {
			continue
		}
		if err := cf.DeleteDNS(r.Context(), zone.ID, rec.ID); err != nil {
			return err
		}
		removed = append(removed, rec.Type+" "+rec.Name)
	}
	if len(removed) > 0 {
		m.c.Audit(r, "dns.cleanup", zone.Name, map[string]any{"records": removed})
	}
	api.OK(w, map[string]any{"removed": removed})
	return nil
}

// dnsConflicts returns the records that stand in the way of publishing ep.
func (m *Module) dnsConflicts(ctx context.Context, cf *cloudflare.Client, zoneID string, ep *Endpoint) ([]DNSRecordView, error) {
	o := m.owners()
	var out []DNSRecordView
	recs, err := cf.ListDNS(ctx, zoneID, ep.Host, "")
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		if r.Type == "CNAME" || r.Type == "A" || r.Type == "AAAA" {
			out = append(out, o.classify(r))
		}
	}
	if ep.SRV != "" && ep.Kind == KindTCP {
		recs, err := cf.ListDNS(ctx, zoneID, srvName(ep), "SRV")
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			out = append(out, o.classify(r))
		}
	}
	return out, nil
}

func srvName(ep *Endpoint) string { return "_" + ep.SRV + "._tcp." + ep.Host }
