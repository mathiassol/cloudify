package edge

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/cloudflare"
)

// Records people add by hand: mail (SPF, DKIM, DMARC, MX), domain
// verification and the like. Cloudify does not own them: they show as not
// Cloudify's and can be deleted like any other record.

// AddRecordInput is a record to add to a zone.
type AddRecordInput struct {
	Type     string `json:"type"`     // TXT, MX, CNAME, A, AAAA
	Name     string `json:"name"`     // "@" for the zone itself, a label ("_dmarc") or a full name
	Content  string `json:"content"`  // the value; the mail server for MX
	Priority *int   `json:"priority"` // MX only (default 10)
	TTL      int    `json:"ttl"`      // seconds; 0 = automatic
	Proxied  bool   `json:"proxied"`  // through Cloudflare (A, AAAA, CNAME only)
}

var addableTypes = map[string]bool{"TXT": true, "MX": true, "CNAME": true, "A": true, "AAAA": true}

// recordName turns "@", a label ("_dmarc", "sel._domainkey") or a full name
// ending in the zone into a full name in zone.
func recordName(name, zone string) string {
	n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	zone = strings.ToLower(zone)
	switch {
	case n == "" || n == "@":
		return zone
	case n == zone || strings.HasSuffix(n, "."+zone):
		return n
	default:
		return n + "." + zone
	}
}

// validRecordName allows DNS labels plus "_" (as in _dmarc, selector._domainkey).
func validRecordName(n string) bool {
	if len(n) > 253 {
		return false
	}
	for _, l := range strings.Split(n, ".") {
		if l == "" || len(l) > 63 {
			return false
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || (c == '*' && l == "*")) {
				return false
			}
		}
	}
	return true
}

func (m *Module) handleDNSCreate(w http.ResponseWriter, r *http.Request) error {
	var in AddRecordInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	zone, err := m.zoneByID(r.Context(), chi.URLParam(r, "zone"))
	if err != nil {
		return err
	}
	in.Type = strings.ToUpper(strings.TrimSpace(in.Type))
	if !addableTypes[in.Type] {
		return api.BadRequest("record type %q: use TXT, MX, CNAME, A or AAAA", in.Type)
	}
	name := recordName(in.Name, zone.Name)
	if !validRecordName(name) {
		return api.BadRequest("%q is not a valid record name", in.Name)
	}
	in.Content = strings.TrimSpace(in.Content)
	if in.Content == "" {
		return api.BadRequest("the record needs a value")
	}
	if in.Type == "TXT" {
		// Values are often copied with their quotes; Cloudflare adds its own.
		if len(in.Content) >= 2 && in.Content[0] == '"' && in.Content[len(in.Content)-1] == '"' && !strings.Contains(in.Content[1:len(in.Content)-1], `"`) {
			in.Content = in.Content[1 : len(in.Content)-1]
		}
		if len(in.Content) > 2048 {
			return api.BadRequest("TXT values are at most 2048 characters")
		}
	}
	if in.Type != "MX" && in.Priority != nil {
		return api.BadRequest("priority is for MX records")
	}
	if in.Type == "MX" && in.Priority == nil {
		p := 10
		in.Priority = &p
	}
	if in.Priority != nil && (*in.Priority < 0 || *in.Priority > 65535) {
		return api.BadRequest("priority must be 0 to 65535")
	}
	if in.Proxied && in.Type != "A" && in.Type != "AAAA" && in.Type != "CNAME" {
		return api.BadRequest("only A, AAAA and CNAME records can go through Cloudflare")
	}
	if in.TTL != 0 && (in.TTL < 60 || in.TTL > 86400) {
		return api.BadRequest("ttl must be 60 to 86400 seconds (or 0 for automatic)")
	}

	recs, err := m.zoneRecords(r.Context(), zone)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		if !strings.EqualFold(rec.Name, name) {
			continue
		}
		// The same record again: nothing to do.
		if rec.Type == in.Type && rec.Content == in.Content {
			api.OK(w, map[string]any{"record": rec, "existed": true})
			return nil
		}
		// Names Cloudify routes (console, endpoints, relays) keep their
		// address: extra TXT/MX on them is fine, another address is not.
		if rec.protected() && (in.Type == "CNAME" || in.Type == "A" || in.Type == "AAAA") {
			return api.Conflict("%s is in use (%s)", name, rec.Label)
		}
		if in.Type == "CNAME" || rec.Type == "CNAME" {
			return api.Conflict("%s already has a %s record: a CNAME cannot share its name with other records", name, rec.Type)
		}
	}
	cf, err := m.CF()
	if err != nil {
		return err
	}
	proxied := in.Proxied
	rec := cloudflare.DNSRecord{Type: in.Type, Name: name, Content: in.Content, TTL: in.TTL, Priority: in.Priority,
		Comment: "Added in Cloudify"}
	if rec.TTL == 0 {
		rec.TTL = 1 // automatic
	}
	if in.Type == "A" || in.Type == "AAAA" || in.Type == "CNAME" {
		rec.Proxied = &proxied
	}
	out, err := cf.CreateDNS(r.Context(), zone.ID, rec)
	if err != nil {
		return err
	}
	m.c.Audit(r, "dns.create", in.Type+" "+name, map[string]any{"content": in.Content})
	api.OK(w, map[string]any{"record": m.owners().classify(out)})
	return nil
}
