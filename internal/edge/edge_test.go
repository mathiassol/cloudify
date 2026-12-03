package edge

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/cloudflare"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
)

type env struct {
	c    *core.Core
	m    *Module
	fake *cloudflare.Fake
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.OpenMemory(fmt.Sprintf("edge%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	k, _ := keyring.New(keyring.Generate())
	c := core.New(core.Config{NodeID: "n1", NodeName: "test", DataDir: t.TempDir()}, st, nil)
	c.Keys = k
	nm, pm, em := nodes.New(), pods.New(), New()
	c.Register(nm, pm, em)
	for _, mod := range []core.Module{nm, pm, em} {
		if err := mod.Init(c); err != nil {
			t.Fatal(err)
		}
	}
	// Register the node without hardware probing.
	nm.Collection().Put("n1", nodes.Node{ID: "n1", Name: "test", PublicIP: "203.0.113.7", SubnetIndex: 1, LastSeen: time.Now()})
	fake := cloudflare.NewFake("cf-token", "example.dev", "other.net")
	t.Cleanup(fake.Close)
	em.CFBase = fake.URL()
	em.NoTunnel = true
	if err := c.Init(); err != nil {
		// Init re-runs module Init; harmless for these modules.
		t.Fatal(err)
	}
	em.CFBase = fake.URL()
	return &env{c: c, m: em, fake: fake}
}

func (e *env) configure(t *testing.T) {
	if _, err := e.m.SaveToken(context.Background(), "cf-token"); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Configure(context.Background(), "console.example.dev"); err != nil {
		t.Fatal(err)
	}
}

func (e *env) pod(t *testing.T, name string, port int) {
	pm := e.c.Module("pods").(*pods.Module)
	_ = pm
	err := store.NewCollection[pods.Pod](e.c.Store, "pods").Put(name, pods.Pod{ID: name, Name: name, Node: "n1", Image: "x",
		Ports: nil, Desired: "running", Status: pods.Status{Phase: pods.PhaseRunning, IP: "127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestConfigureTunnel(t *testing.T) {
	e := newEnv(t)
	if _, err := e.m.SaveToken(context.Background(), "wrong"); err == nil {
		t.Fatal("bad token accepted")
	}
	e.configure(t)
	s := e.m.Settings()
	if s.TunnelID == "" || s.ConsoleHost != "console.example.dev" || s.ZoneName != "example.dev" {
		t.Fatalf("settings %+v", s)
	}
	rec, ok := e.fake.FindRecord("console.example.dev", "CNAME")
	if !ok || rec.Content != s.TunnelID+".cfargotunnel.com" || rec.Proxied == nil || !*rec.Proxied {
		t.Fatalf("console record %+v", rec)
	}
	cfg := e.fake.Configs[s.TunnelID]
	if len(cfg) != 1 || cfg[0].Service != "http://127.0.0.1:7080" || cfg[0].Hostname != "" {
		t.Fatalf("tunnel ingress %+v", cfg)
	}
	// Idempotent: re-running reuses the tunnel.
	if err := e.m.Configure(context.Background(), "console.example.dev"); err != nil {
		t.Fatal(err)
	}
	if e.m.Settings().TunnelID != s.TunnelID || len(e.fake.Tunnels) != 1 {
		t.Fatal("tunnel recreated")
	}
	if err := e.m.Configure(context.Background(), "console.notmine.org"); err == nil {
		t.Fatal("foreign zone accepted")
	}
}

func TestEndpointRollback(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	e.pod(t, "mc", 25565)
	before := e.fake.RecordCount()
	e.fake.FailDNSAfter = 1 // A record succeeds, SRV fails
	_, err := e.m.Create(context.Background(), CreateInput{Host: "mc.example.dev", Kind: KindTCP, Pod: "mc", Port: 25565, PublicPort: 25570, SRV: "minecraft"}, "u")
	if err == nil {
		t.Fatal("expected SRV failure")
	}
	if got := e.fake.RecordCount(); got != before {
		t.Fatalf("partial DNS left behind: %d records, want %d", got, before)
	}
	if l, _ := e.m.endpoints.List(); len(l) != 0 {
		t.Fatal("endpoint stored after failure")
	}
	// Success path creates A + SRV pointing at the node's public IP.
	ep, err := e.m.Create(context.Background(), CreateInput{Host: "mc.example.dev", Kind: KindTCP, Pod: "mc", Port: 25565, PublicPort: 25570, SRV: "minecraft"}, "u")
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := e.fake.FindRecord("mc.example.dev", "A"); !ok || a.Content != "203.0.113.7" || *a.Proxied {
		t.Fatalf("A record %+v", a)
	}
	if srv, ok := e.fake.FindRecord("_minecraft._tcp.mc.example.dev", "SRV"); !ok || fmt.Sprint(srv.Data["port"]) != "25570" {
		t.Fatalf("SRV %+v", srv)
	}
	// Duplicate host / port and console host are rejected.
	if _, err := e.m.Create(context.Background(), CreateInput{Host: "mc2.example.dev", Kind: KindTCP, Pod: "mc", Port: 1, PublicPort: 25570}, "u"); err == nil {
		t.Fatal("duplicate public port accepted")
	}
	if _, err := e.m.Create(context.Background(), CreateInput{Host: "console.example.dev", Pod: "mc", Port: 80}, "u"); err == nil {
		t.Fatal("console host accepted")
	}
	if _, err := e.m.Create(context.Background(), CreateInput{Host: "x.notmine.org", Pod: "mc", Port: 80}, "u"); err == nil {
		t.Fatal("host outside zones accepted")
	}
	if err := e.m.Delete(context.Background(), ep.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.fake.RecordCount(); got != before {
		t.Fatalf("delete left records: %d", got)
	}
}

func TestEndpointHTTPProxy(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "pod says hi host=%s xff=%s", r.Host, r.Header.Get("X-Forwarded-For"))
	}))
	defer backend.Close()
	_, portStr, _ := net.SplitHostPort(backend.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	e.pod(t, "web", port)
	if _, err := e.m.Create(context.Background(), CreateInput{Host: "app.example.dev", Kind: KindHTTP, Pod: "web", Port: port}, "u"); err != nil {
		t.Fatal(err)
	}
	if rec, ok := e.fake.FindRecord("app.example.dev", "CNAME"); !ok || !*rec.Proxied {
		t.Fatal("http endpoint CNAME missing")
	}
	h := e.c.Handler()
	req := httptest.NewRequest("GET", "http://app.example.dev/", nil)
	req.Header.Set("CF-Connecting-IP", "198.51.100.4")
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != 200 || rw.Body.String() != "pod says hi host=app.example.dev xff=198.51.100.4" {
		t.Fatalf("proxy: %d %q", rw.Code, rw.Body.String())
	}
	rw = httptest.NewRecorder()
	h.ServeHTTP(rw, httptest.NewRequest("GET", "http://unknown.example.dev/api/v1/auth/me", nil))
	if rw.Code != 404 {
		t.Fatalf("unknown host served API: %d", rw.Code)
	}
}

func TestTCPRelay(t *testing.T) {
	e := newEnv(t)
	echo, _ := net.Listen("tcp", "127.0.0.1:0")
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	_, ps, _ := net.SplitHostPort(echo.Addr().String())
	port, _ := strconv.Atoi(ps)
	free, _ := net.Listen("tcp", "127.0.0.1:0")
	_, fps, _ := net.SplitHostPort(free.Addr().String())
	free.Close()
	pub, _ := strconv.Atoi(fps)
	e.pod(t, "game", port)
	// Cloudflare not configured: endpoint still works locally (no DNS).
	if _, err := e.m.Create(context.Background(), CreateInput{Host: "game.example.dev", Kind: KindTCP, Pod: "game", Port: port, PublicPort: pub}, "u"); err != nil {
		t.Fatal(err)
	}
	defer e.m.Stop(context.Background())
	var c net.Conn
	var err error
	for i := 0; i < 20; i++ {
		if c, err = net.Dial("tcp", "127.0.0.1:"+fps); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintln(c, "ping-through-cloudify")
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || line != "ping-through-cloudify\n" {
		t.Fatalf("relay: %q %v", line, err)
	}
}

func TestNodeRelayTunnelResumes(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	ctx := context.Background()
	before := len(e.fake.Tunnels)
	// A failure part-way (tunnel created, config failed) must resume later
	// without creating a second tunnel.
	e.fake.FailTunnelConfig = 1
	if _, _, ok := e.m.provisionNodeTunnel(ctx, e.m.Settings()); ok {
		t.Fatal("expected the first attempt to fail")
	}
	if len(e.fake.Tunnels) != before+1 {
		t.Fatalf("tunnels = %d, want %d", len(e.fake.Tunnels), before+1)
	}
	st, host, ok := e.m.provisionNodeTunnel(ctx, e.m.Settings())
	if !ok || host != "cfy-n1.example.dev" || st.Token == "" {
		t.Fatalf("resume failed: %+v %q %v", st, host, ok)
	}
	if len(e.fake.Tunnels) != before+1 {
		t.Fatal("a second tunnel was created on retry")
	}
	if cfg := e.fake.Configs[st.TunnelID]; len(cfg) != 1 || cfg[0].Service != "http://127.0.0.1:7080" {
		t.Fatalf("relay ingress %+v", cfg)
	}
	if rec, ok := e.fake.FindRecord("cfy-n1.example.dev", "CNAME"); !ok || rec.Content != st.TunnelID+".cfargotunnel.com" {
		t.Fatalf("relay DNS %+v", rec)
	}
	// Steady state: nothing new is created.
	if st2, _, ok := e.m.provisionNodeTunnel(ctx, e.m.Settings()); !ok || st2.TunnelID != st.TunnelID || len(e.fake.Tunnels) != before+1 {
		t.Fatal("relay tunnel not reused")
	}
	// Deleted in Cloudflare: a fresh one is made.
	delete(e.fake.Tunnels, st.TunnelID)
	st3, _, ok := e.m.provisionNodeTunnel(ctx, e.m.Settings())
	if !ok || st3.TunnelID == st.TunnelID {
		t.Fatalf("deleted tunnel not replaced: %+v", st3)
	}
	if rec, _ := e.fake.FindRecord("cfy-n1.example.dev", "CNAME"); rec.Content != st3.TunnelID+".cfargotunnel.com" {
		t.Fatal("relay DNS not repointed")
	}
}
