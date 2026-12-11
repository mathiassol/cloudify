package edge

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/store"
)

// as is a context acting as someone allowed to manage only the given pods.
func as(user string, pods ...string) context.Context {
	p := &authz.Principal{UserID: user}
	for _, pod := range pods {
		p.Grants = append(p.Grants, authz.Grant{Action: ActManage, Resource: "pod:" + pod})
	}
	return authz.With(context.Background(), p)
}

func status(err error) int {
	var ae *api.Err
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

func TestConsoleAndRelayHostsStayCloudifys(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	web := e.app(t, "web")
	ctx := as("u", "web")
	for _, h := range []string{"*.example.dev", "cfy-n1.example.dev", "cfy-n2.example.dev"} {
		if _, err := e.m.Create(ctx, CreateInput{Host: h, Pod: "web", Port: web}, "u"); err == nil {
			t.Errorf("%s accepted: it covers the console or a relay hostname", h)
		}
	}
	if _, err := e.m.Create(ctx, CreateInput{Host: "*.apps.example.dev", Pod: "web", Port: web}, "u"); err != nil {
		t.Fatalf("an unrelated wildcard: %v", err)
	}
	// Someone allowed every endpoint may publish the whole zone (the console
	// and relay names stay Cloudify's, below); relay names stay reserved.
	admin := authz.With(context.Background(), &authz.Principal{UserID: "a", Grants: []authz.Grant{{Action: ActManage, Resource: "*"}}})
	if _, err := e.m.Create(admin, CreateInput{Host: "cfy-n1.example.dev", Pod: "web", Port: web}, "a"); err == nil {
		t.Error("a relay hostname was accepted for an admin")
	}
	zone, err := e.m.Create(admin, CreateInput{Host: "*.example.dev", Pod: "web", Port: web}, "a")
	if err != nil {
		t.Fatalf("an admin's zone wildcard: %v", err)
	}
	_ = e.m.endpoints.Delete(zone.ID)
	// Even a wildcard stored by an older version never gets the console.
	_ = e.m.endpoints.Put("old", Endpoint{ID: "old", Host: "*.example.dev", Kind: KindHTTP, Pod: "web", Port: web})
	e.m.refresh()
	for _, h := range []string{"console.example.dev", "cfy-n1.example.dev", "cfy-n9.example.dev"} {
		if a := e.get(t, h, "/api/v1/auth/me", nil); strings.HasPrefix(a.body, "web ") {
			t.Errorf("%s went to the endpoint: %d %q", h, a.code, a.body)
		}
	}
	if a := e.get(t, "shop.example.dev", "/", nil); !strings.HasPrefix(a.body, "web ") {
		t.Errorf("the wildcard stopped serving its own names: %d %q", a.code, a.body)
	}
}

func TestSharedHostnameNeedsEveryOwner(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	a, b := e.app(t, "a"), e.app(t, "b")
	shop, err := e.m.Create(as("alice", "a"), CreateInput{Host: "shop.example.dev", Pod: "a", Port: a}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	// Bob may manage pod b only: no path on Alice's hostname, no wildcard over it.
	if _, err := e.m.Create(as("bob", "b"), CreateInput{Host: "shop.example.dev", Pod: "b", Port: b, Options: Options{Path: ptr("/login")}}, "bob"); status(err) != http.StatusForbidden {
		t.Fatalf("path on another tenant's hostname: %v", err)
	}
	if _, err := e.m.Create(as("bob", "b"), CreateInput{Host: "*.example.dev", Pod: "b", Port: b}, "bob"); err == nil {
		t.Fatal("wildcard over another tenant's hostname accepted")
	}
	// Without a request (deploys, imports) the user named is checked; an
	// unknown user may not share.
	if _, err := e.m.Create(context.Background(), CreateInput{Host: "shop.example.dev", Pod: "b", Port: b, Options: Options{Path: ptr("/x")}}, "bob"); status(err) != http.StatusForbidden {
		t.Fatalf("no principal: %v", err)
	}
	// Alice herself may add paths; someone allowed both pods may share it.
	if _, err := e.m.Create(as("alice", "a"), CreateInput{Host: "shop.example.dev", Pod: "a", Port: a, Options: Options{Path: ptr("/a")}}, "alice"); err != nil {
		t.Fatal(err)
	}
	api2, err := e.m.Create(as("carol", "a", "b"), CreateInput{Host: "shop.example.dev", Pod: "b", Port: b, Options: Options{Path: ptr("/api")}}, "carol")
	if err != nil {
		t.Fatal(err)
	}
	// Bob may not move pod b's path over Alice's pages either.
	if _, err := e.m.Update(as("bob", "b"), api2.ID, Options{Path: ptr("/login")}); status(err) != http.StatusForbidden {
		t.Fatalf("path change on a shared hostname: %v", err)
	}
	if _, err := e.m.Update(as("bob", "b"), api2.ID, Options{HTTPSOnly: ptr(true)}); err != nil {
		t.Fatalf("other options on his own endpoint: %v", err)
	}
	_ = shop
}

func TestReservedPublicPorts(t *testing.T) {
	e := newEnv(t)
	e.c.Cfg.MeshPort = 51999
	e.app(t, "game")
	for _, p := range []int{22, 53, 67, 7080, 7443, 51820, 51999} {
		for _, kind := range []string{KindTCP, KindUDP} {
			if _, err := e.m.Create(context.Background(), CreateInput{Host: "g.example.dev", Kind: kind, Pod: "game", Port: 1000, PublicPort: p}, "u"); err == nil {
				t.Errorf("%s public port %d accepted", kind, p)
			}
		}
	}
}

func TestDirectServesOnlyDirectEndpoints(t *testing.T) {
	e := newEnv(t)
	e.configure(t)
	ctx := context.Background()
	web := e.app(t, "web")
	n, _ := e.m.nodes.Get("n1")
	n.PublicDirect = true
	_ = e.m.nodes.Collection().Put("n1", n)
	if err := store.NewCollection[DirectSettings](e.c.Store, "settings").Put("direct", DirectSettings{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Create(ctx, CreateInput{Host: "open.example.dev", Pod: "web", Port: web, Mode: ModeDirect}, "u"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Create(ctx, CreateInput{Host: "admin.example.dev", Pod: "web", Port: web, Mode: ModeTunnel}, "u"); err != nil {
		t.Fatal(err)
	}
	e.m.refresh()
	serve := func(host string) *httptest.ResponseRecorder {
		rw := httptest.NewRecorder()
		e.m.serveDirect(rw, httptest.NewRequest("GET", "https://"+host+"/", nil))
		return rw
	}
	if rw := serve("open.example.dev"); rw.Code != 200 {
		t.Fatalf("direct endpoint: %d", rw.Code)
	}
	if rw := serve("admin.example.dev"); rw.Code != 404 {
		t.Fatalf("tunnel endpoint served without Cloudflare: %d %q", rw.Code, rw.Body.String())
	}
	if e.m.hostExact("admin.example.dev") {
		t.Fatal("certificate allowed for a tunnel endpoint")
	}
	// Cloudflare Access cannot protect unproxied DNS.
	if _, err := e.m.Create(ctx, CreateInput{Host: "p.example.dev", Pod: "web", Port: web, Mode: ModeDirect, Options: Options{AccessEmails: ptr([]string{"a@b.dev"})}}, "u"); err == nil {
		t.Fatal("Access accepted on a direct endpoint")
	}
	open := e.m.List()
	for _, ep := range open {
		if ep.Host == "open.example.dev" {
			if _, err := e.m.Update(ctx, ep.ID, Options{AccessEmails: ptr([]string{"a@b.dev"})}); err == nil {
				t.Fatal("Access added to a direct endpoint")
			}
		}
	}
}
