package cloudflare

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Fake is an in-memory Cloudflare API for tests.
type Fake struct {
	mu      sync.Mutex
	Token   string
	Account Account
	Zones   []Zone
	Records map[string]map[string]DNSRecord // zone -> id -> record
	Tunnels map[string]Tunnel
	Configs map[string][]IngressRule
	seq     int
	srv     *httptest.Server
	// FailDNSCreate makes the next DNS create fail (rollback tests).
	FailDNSCreate int
	// FailTunnelConfig makes the next tunnel configuration update fail.
	FailTunnelConfig int
	// DenyTunnels simulates a token without the Cloudflare Tunnel permission.
	DenyTunnels bool
	// FailDNSAfter fails the create that follows this many successful creates (-1 = off).
	FailDNSAfter int
	// AccessApps and AccessPolicies are Cloudflare Access state (app id -> ...).
	AccessApps     map[string]AccessApp
	AccessPolicies map[string][]map[string]any
}

// NewFake starts a fake API with the given zones.
func NewFake(token string, zones ...string) *Fake {
	f := &Fake{Token: token, Account: Account{ID: "acc1", Name: "Test"}, Records: map[string]map[string]DNSRecord{},
		Tunnels: map[string]Tunnel{}, Configs: map[string][]IngressRule{}, FailDNSAfter: -1}
	for i, z := range zones {
		id := fmt.Sprintf("zone%d", i+1)
		f.Zones = append(f.Zones, Zone{ID: id, Name: z, Status: "active", Account: f.Account})
		f.Records[id] = map[string]DNSRecord{}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// URL is the base URL to set on Client.Base.
func (f *Fake) URL() string { return f.srv.URL }

// Close stops the server.
func (f *Fake) Close() { f.srv.Close() }

// Client returns a client bound to the fake.
func (f *Fake) Client() *Client {
	c := New(f.Token)
	c.Base = f.URL()
	return c
}

// FindRecord returns a record by name/type.
func (f *Fake) FindRecord(name, typ string) (DNSRecord, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, recs := range f.Records {
		for _, r := range recs {
			if r.Name == name && (typ == "" || r.Type == typ) {
				return r, true
			}
		}
	}
	return DNSRecord{}, false
}

// RecordCount returns the total number of records.
func (f *Fake) RecordCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, recs := range f.Records {
		n += len(recs)
	}
	return n
}

func (f *Fake) reply(w http.ResponseWriter, status int, result any, errMsg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := map[string]any{"success": errMsg == "", "errors": []any{}, "result": result}
	if errMsg != "" {
		body["errors"] = []map[string]any{{"code": 1000, "message": errMsg}}
	}
	_ = json.NewEncoder(w).Encode(body)
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+f.Token {
		f.reply(w, 401, nil, "Invalid API Token")
		return
	}
	p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.URL.Path == "/user/tokens/verify":
		f.reply(w, 200, map[string]any{"id": "tok", "status": "active"}, "")
	case r.URL.Path == "/accounts":
		f.reply(w, 200, []Account{f.Account}, "")
	case r.URL.Path == "/zones":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": []any{}, "result": f.Zones,
			"result_info": map[string]int{"page": 1, "total_pages": 1}})
	case len(p) >= 3 && p[0] == "zones" && p[2] == "dns_records":
		f.dns(w, r, p)
	case len(p) >= 3 && p[0] == "accounts" && p[2] == "cfd_tunnel":
		f.tunnel(w, r, p)
	case len(p) >= 4 && p[0] == "accounts" && p[2] == "access" && p[3] == "apps":
		f.access(w, r, p)
	default:
		f.reply(w, 404, nil, "not found: "+r.URL.Path)
	}
}

func (f *Fake) dns(w http.ResponseWriter, r *http.Request, p []string) {
	recs, ok := f.Records[p[1]]
	if !ok {
		f.reply(w, 404, nil, "zone not found")
		return
	}
	switch {
	case len(p) == 3 && r.Method == http.MethodGet:
		name, typ := r.URL.Query().Get("name"), r.URL.Query().Get("type")
		out := []DNSRecord{}
		for _, rec := range recs {
			if (name == "" || rec.Name == name) && (typ == "" || rec.Type == typ) {
				out = append(out, rec)
			}
		}
		f.reply(w, 200, out, "")
	case len(p) == 3 && r.Method == http.MethodPost:
		if f.FailDNSAfter == 0 {
			f.FailDNSAfter = -1
			f.reply(w, 400, nil, "simulated failure")
			return
		}
		if f.FailDNSAfter > 0 {
			f.FailDNSAfter--
		}
		if f.FailDNSCreate > 0 {
			f.FailDNSCreate--
			f.reply(w, 400, nil, "simulated failure")
			return
		}
		var rec DNSRecord
		_ = json.NewDecoder(r.Body).Decode(&rec)
		for _, x := range recs {
			if x.Name == rec.Name && (x.Type == "CNAME" || rec.Type == "CNAME") {
				f.reply(w, 400, nil, "record with that host already exists")
				return
			}
		}
		f.seq++
		rec.ID = fmt.Sprintf("rec%d", f.seq)
		recs[rec.ID] = rec
		f.reply(w, 200, rec, "")
	case len(p) == 4 && r.Method == http.MethodPut:
		var rec DNSRecord
		_ = json.NewDecoder(r.Body).Decode(&rec)
		rec.ID = p[3]
		recs[p[3]] = rec
		f.reply(w, 200, rec, "")
	case len(p) == 4 && r.Method == http.MethodDelete:
		delete(recs, p[3])
		f.reply(w, 200, map[string]string{"id": p[3]}, "")
	default:
		f.reply(w, 405, nil, "method")
	}
}

func (f *Fake) tunnel(w http.ResponseWriter, r *http.Request, p []string) {
	switch {
	case len(p) == 3 && r.Method == http.MethodGet:
		if f.DenyTunnels {
			f.reply(w, 403, nil, "Authentication error")
			return
		}
		out := []Tunnel{}
		for _, t := range f.Tunnels {
			out = append(out, t)
		}
		f.reply(w, 200, out, "")
	case len(p) == 3 && r.Method == http.MethodPost:
		var in struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.seq++
		t := Tunnel{ID: fmt.Sprintf("tun-%d", f.seq), Name: in.Name, Status: "inactive"}
		f.Tunnels[t.ID] = t
		f.reply(w, 200, t, "")
	case len(p) == 4 && r.Method == http.MethodGet:
		t, ok := f.Tunnels[p[3]]
		if !ok {
			f.reply(w, 404, nil, "tunnel not found")
			return
		}
		f.reply(w, 200, t, "")
	case len(p) == 5 && p[4] == "token":
		f.reply(w, 200, "token-for-"+p[3], "")
	case len(p) == 5 && p[4] == "configurations" && r.Method == http.MethodPut:
		if f.FailTunnelConfig > 0 {
			f.FailTunnelConfig--
			f.reply(w, 500, nil, "internal error")
			return
		}
		var in struct {
			Config struct {
				Ingress []IngressRule `json:"ingress"`
			} `json:"config"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.Configs[p[3]] = in.Config.Ingress
		f.reply(w, 200, map[string]any{}, "")
	default:
		f.reply(w, 404, nil, "not found")
	}
}

// access serves Access applications and their policies.
func (f *Fake) access(w http.ResponseWriter, r *http.Request, p []string) {
	if f.AccessApps == nil {
		f.AccessApps = map[string]AccessApp{}
		f.AccessPolicies = map[string][]map[string]any{}
	}
	switch {
	case len(p) == 4 && r.Method == http.MethodPost:
		var app AccessApp
		_ = json.NewDecoder(r.Body).Decode(&app)
		f.seq++
		app.ID = fmt.Sprintf("app%d", f.seq)
		f.AccessApps[app.ID] = app
		f.reply(w, 200, app, "")
	case len(p) == 5 && r.Method == http.MethodDelete:
		delete(f.AccessApps, p[4])
		delete(f.AccessPolicies, p[4])
		f.reply(w, 200, map[string]any{"id": p[4]}, "")
	case len(p) == 6 && p[5] == "policies" && r.Method == http.MethodGet:
		out := []map[string]any{}
		for i := range f.AccessPolicies[p[4]] {
			out = append(out, map[string]any{"id": fmt.Sprintf("pol%d", i)})
		}
		f.reply(w, 200, out, "")
	case len(p) == 7 && p[5] == "policies" && r.Method == http.MethodDelete:
		f.AccessPolicies[p[4]] = nil
		f.reply(w, 200, map[string]any{"id": p[6]}, "")
	case len(p) == 6 && p[5] == "policies" && r.Method == http.MethodPost:
		if _, ok := f.AccessApps[p[4]]; !ok {
			f.reply(w, 404, nil, "no such app")
			return
		}
		var pol map[string]any
		_ = json.NewDecoder(r.Body).Decode(&pol)
		f.AccessPolicies[p[4]] = append(f.AccessPolicies[p[4]], pol)
		f.reply(w, 200, pol, "")
	default:
		f.reply(w, 404, nil, "not found")
	}
}
