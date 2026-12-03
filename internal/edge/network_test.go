package edge

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/cloudflare"
	"github.com/mathiassol/cloudify/internal/nodes"
)

func (e *env) rawEndpoint(t *testing.T) Endpoint {
	t.Helper()
	e.m.PortMapper = func(string, int, string, string) error { return errors.New("no UPnP gateway") }
	e.pod(t, "game", 25565)
	ep, err := e.m.Create(context.Background(), CreateInput{Host: "mc.example.dev", Kind: KindTCP, Pod: "game", Port: 25565, PublicPort: 25565, SRV: "minecraft"}, "u")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.m.Stop(context.Background()) })
	return *ep
}

func (e *env) endpoint(t *testing.T, id string) Endpoint {
	t.Helper()
	ep, ok, _ := e.m.endpoints.Get(id)
	if !ok {
		t.Fatal("endpoint gone")
	}
	return ep
}

func TestReachDirectPublicIP(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	e.m.IsLocalIP = func(ip string) bool { return ip == "203.0.113.7" }
	ep := e.rawEndpoint(t)
	e.m.exposePort(e.endpoint(t, ep.ID))
	st := e.endpoint(t, ep.ID).Status
	if st.State != StateActive || !st.Direct || st.ForwardHint != "" {
		t.Fatalf("status %+v", st)
	}
}

func TestReachThroughGatewayNode(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	e.m.IsLocalIP = func(string) bool { return false }
	ep := e.rawEndpoint(t)
	e.m.exposePort(e.endpoint(t, ep.ID))
	if st := e.endpoint(t, ep.ID).Status; st.State != StateNeedsForward || st.ForwardHint == "" {
		t.Fatalf("without a gateway: %+v", st)
	}
	// A directly reachable server joins: the endpoint is routed through it.
	nm := e.m.nodes
	_ = nm.Collection().Put("n2", nodes.Node{ID: "n2", Name: "vps", PublicIP: "198.51.100.9", PublicDirect: true, SubnetIndex: 2, LastSeen: time.Now()})
	e.m.exposePort(e.endpoint(t, ep.ID))
	st := e.endpoint(t, ep.ID).Status
	if st.State != StateActive || st.Via != "n2" || st.PublicIP != "198.51.100.9" {
		t.Fatalf("via gateway: %+v", st)
	}
	if rec, ok := e.fake.FindRecord("mc.example.dev", "A"); !ok || rec.Content != "198.51.100.9" {
		t.Fatalf("A record %+v", rec)
	}
	// The gateway goes away: back to needing a forward, DNS back home.
	_ = nm.Collection().Patch("n2", map[string]any{"lastSeen": time.Now().Add(-time.Hour)})
	e.m.exposePort(e.endpoint(t, ep.ID))
	st = e.endpoint(t, ep.ID).Status
	if st.State != StateNeedsForward || st.Via != "" {
		t.Fatalf("after gateway loss: %+v", st)
	}
	if rec, _ := e.fake.FindRecord("mc.example.dev", "A"); rec.Content != "203.0.113.7" {
		t.Fatalf("A record not restored: %+v", rec)
	}
}

func TestEndpointDNSConflictAndReplace(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	e.m.PortMapper = func(string, int, string, string) error { return errors.New("no UPnP") }
	e.pod(t, "web", 80)
	f := false
	e.fake.Records["zone1"]["old1"] = cloudflare.DNSRecord{ID: "old1", Type: "A", Name: "app.example.dev", Content: "192.0.2.1", Proxied: &f, TTL: 300}
	_, err := e.m.Create(context.Background(), CreateInput{Host: "app.example.dev", Pod: "web", Port: 80}, "u")
	var ae *api.Err
	if !errors.As(err, &ae) || ae.Code != "dns_conflict" {
		t.Fatalf("want dns_conflict, got %v", err)
	}
	recs := ae.Details.(map[string]any)["records"].([]DNSRecordView)
	if len(recs) != 1 || recs[0].Content != "192.0.2.1" || recs[0].Owner != OwnerNone {
		t.Fatalf("conflict details %+v", recs)
	}
	ep, err := e.m.Create(context.Background(), CreateInput{Host: "app.example.dev", Pod: "web", Port: 80, ReplaceDNS: true}, "u")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e.fake.Records["zone1"]["old1"]; ok {
		t.Fatal("old record not replaced")
	}
	if rec, ok := e.fake.FindRecord("app.example.dev", "CNAME"); !ok || !strings.HasSuffix(rec.Content, ".cfargotunnel.com") {
		t.Fatalf("endpoint record %+v", rec)
	}
	// The console's record is never replaced.
	_, err = e.m.Create(context.Background(), CreateInput{Host: "console.example.dev", Pod: "web", Port: 80, ReplaceDNS: true}, "u")
	if err == nil {
		t.Fatal("console host accepted")
	}
	// Replace with a failure afterwards restores the original record.
	e.fake.Records["zone1"]["old2"] = cloudflare.DNSRecord{ID: "old2", Type: "A", Name: "b.example.dev", Content: "192.0.2.2", Proxied: &f, TTL: 300}
	e.fake.FailDNSCreate = 1
	if _, err := e.m.Create(context.Background(), CreateInput{Host: "b.example.dev", Pod: "web", Port: 80, ReplaceDNS: true}, "u"); err == nil {
		t.Fatal("expected failure")
	}
	if rec, ok := e.fake.FindRecord("b.example.dev", "A"); !ok || rec.Content != "192.0.2.2" {
		t.Fatalf("original record not restored: %+v", rec)
	}
	_ = ep
}

func TestDNSAPIOwnershipAndCleanup(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	e.m.PortMapper = func(string, int, string, string) error { return errors.New("no UPnP") }
	e.pod(t, "web", 80)
	ep, err := e.m.Create(context.Background(), CreateInput{Host: "app.example.dev", Pod: "web", Port: 80}, "u")
	if err != nil {
		t.Fatal(err)
	}
	f := false
	z := e.fake.Records["zone1"]
	z["orph"] = cloudflare.DNSRecord{ID: "orph", Type: "A", Name: "gone.example.dev", Content: "192.0.2.9", Proxied: &f, Comment: "Cloudify endpoint deadbeef (pod x)"}
	z["mine"] = cloudflare.DNSRecord{ID: "mine", Type: "TXT", Name: "example.dev", Content: "v=spf1 -all"}

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(authz.With(req.Context(), &authz.Principal{UserID: "owner", Owner: true})))
		})
	})
	e.m.Routes(r)
	do := func(method, path string) (int, string) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w.Code, w.Body.String()
	}
	code, body := do("GET", "/dns/example.dev")
	if code != 200 {
		t.Fatalf("list %d %s", code, body)
	}
	for _, want := range []string{`"owner":"console"`, `"owner":"endpoint"`, `"owner":"orphan"`, `"name":"example.dev"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("records missing %s: %s", want, body)
		}
	}
	// Protected: the endpoint's own record.
	if code, _ := do("DELETE", "/dns/zone1/records/"+ep.DNSRecords[0]); code != http.StatusConflict {
		t.Fatalf("deleting an in-use record: %d", code)
	}
	// Cleanup removes only the orphan.
	if code, body := do("POST", "/dns/zone1/cleanup"); code != 200 || !strings.Contains(body, "gone.example.dev") {
		t.Fatalf("cleanup %d %s", code, body)
	}
	if _, ok := z["orph"]; ok {
		t.Fatal("orphan not removed")
	}
	if _, ok := z["mine"]; !ok {
		t.Fatal("unrelated record removed")
	}
	// Unrelated records can be removed explicitly.
	if code, _ := do("DELETE", "/dns/zone1/records/mine"); code != 200 {
		t.Fatalf("delete unrelated: %d", code)
	}
}
