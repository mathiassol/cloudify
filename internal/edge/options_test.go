package edge

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
)

// app starts a pod-like HTTP server answering "<name> <path>" and returns
// its port; the pod's IP is 127.0.0.1.
func (e *env) app(t *testing.T, name string) int {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "app")
		fmt.Fprintf(w, "%s %s auth=%q", name, r.URL.Path, r.Header.Get("Authorization"))
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	err := store.NewCollection[pods.Pod](e.c.Store, "pods").Put(name, pods.Pod{ID: name, Name: name, Node: "n1", Image: "x",
		Desired: "running", Status: pods.Status{Phase: pods.PhaseRunning, IP: "127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := strconv.Atoi(port)
	return p
}

func ptr[T any](v T) *T { return &v }

type answer struct {
	code int
	body string
	hdr  http.Header
}

func (e *env) get(t *testing.T, host, path string, mod func(*http.Request)) answer {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
	r.RemoteAddr = "127.0.0.1:5000" // through the tunnel
	r.Header.Set("CF-Connecting-IP", "198.51.100.7")
	r.Header.Set("CF-Visitor", `{"scheme":"https"}`)
	if mod != nil {
		mod(r)
	}
	w := httptest.NewRecorder()
	e.m.hostRouter(http.NotFoundHandler()).ServeHTTP(w, r)
	b, _ := io.ReadAll(w.Result().Body)
	return answer{w.Code, string(b), w.Result().Header}
}

func TestEndpointOptions(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	// The owner: several pods share a hostname below.
	ctx := authz.With(context.Background(), &authz.Principal{UserID: "u", Owner: true})
	web, api := e.app(t, "web"), e.app(t, "api")
	mk := func(in CreateInput) *Endpoint {
		t.Helper()
		ep, err := e.m.Create(ctx, in, "u")
		if err != nil {
			t.Fatalf("create %s%v: %v", in.Host, in.Path, err)
		}
		return ep
	}
	root := mk(CreateInput{Host: "shop.example.dev", Pod: "web", Port: web})
	apiEp := mk(CreateInput{Host: "shop.example.dev", Pod: "api", Port: api, Options: Options{Path: ptr("/api/"), StripPath: ptr(true)}})
	if len(apiEp.DNSRecords) != 0 || apiEp.ZoneID == "" {
		t.Fatalf("second path made its own DNS: %+v", apiEp)
	}
	if _, err := e.m.Create(ctx, CreateInput{Host: "shop.example.dev", Pod: "api", Port: api, Options: Options{Path: ptr("/api")}}, "u"); err == nil {
		t.Fatal("duplicate path accepted")
	}

	if a := e.get(t, "shop.example.dev", "/api/orders", nil); !strings.HasPrefix(a.body, "api /orders") {
		t.Errorf("path routing with strip: %q", a.body)
	}
	if a := e.get(t, "shop.example.dev", "/apiary", nil); !strings.HasPrefix(a.body, "web /apiary") {
		t.Errorf("prefix matched mid-segment: %q", a.body)
	}
	if a := e.get(t, "shop.example.dev", "/", nil); !strings.HasPrefix(a.body, "web /") {
		t.Errorf("root: %q", a.body)
	}

	// Redirect (no pod), keeping the path and query.
	mk(CreateInput{Host: "www.shop.example.dev", Options: Options{Redirect: ptr("https://shop.example.dev")}})
	if a := e.get(t, "www.shop.example.dev", "/a/b?x=1", nil); a.code != 301 || a.hdr.Get("Location") != "https://shop.example.dev/a/b?x=1" {
		t.Errorf("redirect: %d %s", a.code, a.hdr.Get("Location"))
	}

	// Headers, password, HTTPS only, IP allowlist.
	if _, err := e.m.Update(ctx, root.ID, Options{Headers: ptr(map[string]string{"x-frame-options": "DENY", "server": ""}),
		AuthUser: ptr("ann"), AuthPassword: ptr("short")}); err == nil {
		t.Fatal("short password accepted")
	}
	if _, err := e.m.Update(ctx, root.ID, Options{Headers: ptr(map[string]string{"x-frame-options": "DENY", "server": ""}),
		AuthUser: ptr("ann"), AuthPassword: ptr("correct horse"), HTTPSOnly: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if a := e.get(t, "shop.example.dev", "/", nil); a.code != 401 || !strings.Contains(a.hdr.Get("WWW-Authenticate"), "Basic") {
		t.Errorf("no password: %d", a.code)
	}
	a := e.get(t, "shop.example.dev", "/x", func(r *http.Request) { r.SetBasicAuth("ann", "correct horse") })
	if a.code != 200 || !strings.HasPrefix(a.body, "web /x") || strings.Contains(a.body, "Basic") {
		t.Errorf("with password: %d %q (the app must not see the password)", a.code, a.body)
	}
	if a.hdr.Get("X-Frame-Options") != "DENY" || a.hdr.Get("Server") != "" {
		t.Errorf("headers: %v", a.hdr)
	}
	if a := e.get(t, "shop.example.dev", "/x", func(r *http.Request) { r.Header.Set("CF-Visitor", `{"scheme":"http"}`) }); a.code != 301 ||
		a.hdr.Get("Location") != "https://shop.example.dev/x" {
		t.Errorf("https only: %d %s", a.code, a.hdr.Get("Location"))
	}
	if _, err := e.m.Update(ctx, apiEp.ID, Options{AllowIPs: ptr([]string{"203.0.113.0/24", "10.1.2.3"})}); err != nil {
		t.Fatal(err)
	}
	if a := e.get(t, "shop.example.dev", "/api/x", nil); a.code != 403 {
		t.Errorf("allowlist let 198.51.100.7 in: %d", a.code)
	}
	if a := e.get(t, "shop.example.dev", "/api/x", func(r *http.Request) { r.Header.Set("CF-Connecting-IP", "203.0.113.9") }); a.code != 200 {
		t.Errorf("allowlist kept 203.0.113.9 out: %d", a.code)
	}
	// A direct visitor cannot fake its address with the Cloudflare header.
	if a := e.get(t, "shop.example.dev", "/api/x", func(r *http.Request) {
		r.RemoteAddr = "198.51.100.7:1234"
		r.Header.Set("CF-Connecting-IP", "203.0.113.9")
	}); a.code != 403 {
		t.Errorf("spoofed CF-Connecting-IP accepted: %d", a.code)
	}

	// Wildcards: one DNS record serves many hostnames.
	wild := mk(CreateInput{Host: "*.apps.example.dev", Pod: "web", Port: web})
	if rec, ok := e.fake.FindRecord("*.apps.example.dev", "CNAME"); !ok || len(wild.DNSRecords) != 1 {
		t.Fatalf("wildcard DNS: %+v %v", rec, ok)
	}
	pr := mk(CreateInput{Host: "pr-7.apps.example.dev", Pod: "api", Port: api})
	if len(pr.DNSRecords) != 0 || pr.Status.State != StateActive {
		t.Fatalf("covered host made DNS: %+v", pr)
	}
	if _, ok := e.fake.FindRecord("pr-7.apps.example.dev", "CNAME"); ok {
		t.Fatal("record created under a wildcard")
	}
	if a := e.get(t, "pr-7.apps.example.dev", "/", nil); !strings.HasPrefix(a.body, "api ") {
		t.Errorf("specific host under wildcard: %q", a.body)
	}
	if a := e.get(t, "other.apps.example.dev", "/", nil); !strings.HasPrefix(a.body, "web ") {
		t.Errorf("wildcard: %q", a.body)
	}
	if a := e.get(t, "x.y.apps.example.dev", "/", nil); a.code != 404 {
		t.Errorf("wildcard matched two labels deep: %d", a.code)
	}
	if err := e.m.Delete(ctx, wild.ID); err == nil {
		t.Fatal("wildcard deleted while it serves another endpoint")
	}

	// Cloudflare Access.
	ep, err := e.m.Update(ctx, root.ID, Options{AccessEmails: ptr([]string{"ann@example.com", "@team.dev"})})
	if err != nil || ep.AccessApp == "" {
		t.Fatalf("access: %v %+v", err, ep)
	}
	if app := e.fake.AccessApps[ep.AccessApp]; app.Domain != "shop.example.dev" || len(e.fake.AccessPolicies[ep.AccessApp]) != 1 {
		t.Fatalf("access app %+v policies %v", app, e.fake.AccessPolicies[ep.AccessApp])
	}
	if _, err := e.m.Update(ctx, root.ID, Options{AccessEmails: ptr([]string{})}); err != nil || len(e.fake.AccessApps) != 0 {
		t.Fatalf("access not removed: %v %v", err, e.fake.AccessApps)
	}

	// Deleting the first endpoint on a hostname keeps DNS for the rest.
	if err := e.m.Delete(ctx, root.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.fake.FindRecord("shop.example.dev", "CNAME"); !ok {
		t.Fatal("DNS removed while /api still uses the hostname")
	}
	if err := e.m.Delete(ctx, apiEp.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.fake.FindRecord("shop.example.dev", "CNAME"); ok {
		t.Fatal("DNS left after the last endpoint on the hostname")
	}
}

func TestDirectEndpoints(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	ctx := context.Background()
	web := e.app(t, "web")
	// n1 has the public IP itself (newEnv stores 203.0.113.7).
	n, _ := e.m.nodes.Get("n1")
	n.PublicDirect = true
	_ = e.m.nodes.Collection().Put("n1", n)
	if _, err := e.m.Create(ctx, CreateInput{Host: "x.example.dev", Pod: "web", Port: web, Mode: ModeDirect}, "u"); err == nil {
		t.Fatal("direct endpoint accepted while direct HTTPS is off")
	}
	if err := store.NewCollection[DirectSettings](e.c.Store, "settings").Put("direct", DirectSettings{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	in, err := e.m.Create(ctx, CreateInput{Host: "x.example.dev", Pod: "web", Port: web, Mode: ModeDirect}, "u")
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := e.fake.FindRecord("x.example.dev", "A")
	if !ok || rec.Content != "203.0.113.7" || rec.Proxied == nil || *rec.Proxied || in.Mode != ModeDirect || in.Status.State != StateActive {
		t.Fatalf("direct endpoint in a Cloudflare zone: %+v %+v", rec, in)
	}
	out, err := e.m.Create(ctx, CreateInput{Host: "shop.elsewhere.net", Pod: "web", Port: web}, "u")
	if err != nil {
		t.Fatal(err)
	}
	if out.Mode != ModeDirect || out.Status.State != StatePending || !strings.Contains(out.Status.Message, "203.0.113.7") || len(out.DNSRecords) != 0 {
		t.Fatalf("domain outside Cloudflare: %+v", out)
	}
	tun, err := e.m.Create(ctx, CreateInput{Host: "y.example.dev", Pod: "web", Port: web}, "u")
	if err != nil || tun.Mode != ModeTunnel {
		t.Fatalf("a domain in Cloudflare should default to the tunnel: %v %+v", err, tun)
	}
	if _, err := e.m.Create(ctx, CreateInput{Host: "z.example.dev", Kind: KindTCP, Pod: "web", Port: 1, PublicPort: 443}, "u"); err == nil {
		t.Fatal("public port 443 taken while direct HTTPS is on")
	}
	if _, err := e.m.Create(ctx, CreateInput{Host: "*.elsewhere.net", Pod: "web", Port: web}, "u"); err == nil {
		t.Fatal("direct wildcard accepted: anyone could make us request certificates for random names")
	}
	e.m.refresh()
	if !e.m.hostExact("shop.elsewhere.net") || e.m.hostExact("random.elsewhere.net") {
		t.Fatal("certificates must be limited to names with an endpoint of their own")
	}
}
