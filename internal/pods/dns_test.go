package pods

import (
	"fmt"
	"math/rand"
	"net"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/store"
)

func testModule(t *testing.T) *Module {
	t.Helper()
	st, err := store.OpenMemory(fmt.Sprint("n1-", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Module{c: &core.Core{Store: st, NodeID: "n1"}, pods: store.NewCollection[Pod](st, colPods)}
}

func TestProjectNames(t *testing.T) {
	m := testModule(t)
	put := func(name, project, env, ip string, aliases ...string) {
		_ = m.pods.Put(name, Pod{ID: name, Name: name, Node: "n1", Project: project, Environment: env, Aliases: aliases, Status: Status{IP: ip}})
	}
	put("shop-web", "shop", "production", "10.89.1.2", "web")
	put("shop-db", "shop", "production", "10.89.2.7", "db", "postgres")
	put("shop-db-staging", "shop", "staging", "10.89.1.9", "db")
	put("blog-db", "blog", "production", "10.89.1.5", "db")
	put("loner", "", "", "10.89.1.6")

	web, _ := m.podByIP(net.ParseIP("10.89.1.2"))
	cases := map[string]string{
		"db":                     "10.89.2.7", // alias, on another server
		"postgres":               "10.89.2.7",
		"shop-db":                "10.89.2.7", // pod name
		"db.shop.internal.":      "10.89.2.7",
		"DB.shop.internal":       "10.89.2.7",
		"db.blog.internal":       "",  // other project: not visible
		"shop-db-staging":        "-", // other environment: not ours (forwarded, does not exist upstream)
		"loner":                  "",
		"db.shop.internal.extra": "-", // not ours: forwarded
		"example.com":            "-",
	}
	for name, want := range cases {
		ips, owned := m.resolveName(web, name)
		got := "-"
		if owned {
			got = ""
			if len(ips) == 1 {
				got = ips[0].String()
			}
		}
		if name == "loner" && !owned {
			got = "" // bare names outside the network are forwarded, which is fine
		}
		if got != want {
			t.Errorf("%q from shop-web: %q, want %q", name, got, want)
		}
	}
	// Pods without a project own no names.
	loner, _ := m.podByIP(net.ParseIP("10.89.1.6"))
	if _, owned := m.resolveName(loner, "db"); owned {
		t.Error("a pod outside projects resolved a project name")
	}
	// Networks for the firewall: one group per project environment.
	g := m.networkGroups()
	if len(g) != 3 || len(g["shop/production"]) != 2 {
		t.Errorf("groups: %v", g)
	}
}

func TestDNSReply(t *testing.T) {
	q := dnsmessage.Question{Name: dnsmessage.MustNewName("db.shop.internal."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}
	b := reply(dnsmessage.Header{ID: 42, RecursionDesired: true}, q, []net.IP{net.ParseIP("10.89.2.7")})
	var p dnsmessage.Parser
	h, err := p.Start(b)
	if err != nil || h.ID != 42 || !h.Response || h.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("header %+v %v", h, err)
	}
	_ = p.SkipAllQuestions()
	a, err := p.AnswerHeader()
	if err != nil || a.Type != dnsmessage.TypeA {
		t.Fatalf("answer %v", err)
	}
	r, _ := p.AResource()
	if net.IP(r.A[:]).String() != "10.89.2.7" {
		t.Fatalf("A %v", r.A)
	}
	nx := reply(dnsmessage.Header{ID: 1}, q, nil)
	h, _ = p.Start(nx)
	if h.RCode != dnsmessage.RCodeNameError {
		t.Fatalf("missing name: %v", h.RCode)
	}
}
