package projectconf

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/hardware"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
)

func newMod(t *testing.T) (*Module, *pods.Module, *edge.Module) {
	t.Helper()
	st, err := store.OpenMemory(fmt.Sprintf("pconf%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	k, _ := keyring.New(keyring.Generate())
	c := core.New(core.Config{NodeID: "n1", NodeName: "srv1", DataDir: t.TempDir()}, st, nil)
	c.Keys = k
	nm, pm, em, m := nodes.New(), pods.New(), edge.New(), New()
	c.Register(nm, pm, em, m)
	if err := c.Init(); err != nil {
		t.Fatal(err)
	}
	_ = nm.Collection().Put("n1", nodes.Node{ID: "n1", Name: "srv1", SubnetIndex: 1, LastSeen: time.Now(), Hardware: hardware.Info{MemoryMB: 8192, Runtimes: hardware.Runtimes{Container: true}}})
	return m, pm, em
}

const shop = `
project: shop
description: The shop
environments: [production, staging]
variables:
  "*": {LOG_LEVEL: info}
pods:
  - name: web
    image: traefik/whoami:v1.10.3
    ports: [{port: 80}]
  - name: web-staging
    environment: staging
    image: traefik/whoami:v1.10.3
    secrets: [{name: STRIPE_KEY, env: STRIPE_KEY}]
endpoints:
  - host: shop.example.dev
    kind: tcp
    pod: web
    port: 80
    publicPort: 18080
    allowIps: [10.0.0.0/8]
`

func TestApplyAndExport(t *testing.T) {
	m, pm, em := newMod(t)
	m.Secrets = func(project, env, name string) bool { return false }
	ctx := context.Background()
	owner := &authz.Principal{UserID: "u", Owner: true}
	f, err := Parse([]byte(shop))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse([]byte("project: shop\nbogus: 1\n")); err == nil {
		t.Fatal("unknown field accepted")
	}

	plan, err := m.Apply(ctx, owner, f, Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 4 || plan.Changes[0].Kind != "project" || len(plan.Warnings) != 1 || !strings.Contains(plan.Warnings[0], "STRIPE_KEY") {
		t.Fatalf("plan: %+v", plan)
	}
	if _, ok := pm.GetProject("shop"); ok {
		t.Fatal("dry run changed things")
	}
	if _, err := m.Apply(ctx, owner, f, Options{By: "u"}); err != nil {
		t.Fatal(err)
	}
	web, ok := pm.Get("web")
	if !ok || web.Project != "shop" || web.Environment != "production" {
		t.Fatalf("web: %+v", web)
	}
	eps := em.List()
	if len(eps) != 1 || eps[0].PublicPort != 18080 || len(eps[0].AllowIPs) != 1 {
		t.Fatalf("endpoints: %+v", eps)
	}

	// Applying the same file again changes nothing.
	f2, _ := Parse([]byte(shop))
	again, err := m.Apply(ctx, owner, f2, Options{})
	if err != nil || len(again.Changes) != 0 {
		t.Fatalf("second apply: %+v %v", again, err)
	}
	before, _ := pm.Get("web")

	// The export reads back as the same project.
	out, err := m.Export("shop")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(b)
	if err != nil {
		t.Fatalf("export does not parse: %v\n%s", err, b)
	}
	round, err := m.Apply(ctx, owner, back, Options{})
	if err != nil || len(round.Changes) != 0 {
		t.Fatalf("export applied again: %+v %v\n%s", round, err, b)
	}
	if after, _ := pm.Get("web"); after.UpdatedAt != before.UpdatedAt {
		t.Fatal("an unchanged pod was rewritten")
	}

	// A change and a prune: web-staging leaves the file, web gets memory and
	// a new allowlist.
	edited := strings.Replace(shop, "    ports: [{port: 80}]\n", "    ports: [{port: 80}]\n    memoryMB: 256\n", 1)
	edited = strings.Replace(edited, "10.0.0.0/8", "192.168.0.0/16", 1)
	edited = edited[:strings.Index(edited, "  - name: web-staging")] + edited[strings.Index(edited, "endpoints:"):]
	f3, err := Parse([]byte(edited))
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Apply(ctx, owner, f3, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := pm.Get("web-staging"); !ok {
		t.Fatal("pod removed without prune")
	}
	if len(res.Changes) != 2 {
		t.Fatalf("changes without prune: %+v", res.Changes)
	}
	if w, _ := pm.Get("web"); w.MemoryMB != 256 {
		t.Fatalf("memory not applied: %d", w.MemoryMB)
	}
	if e := em.List(); e[0].AllowIPs[0] != "192.168.0.0/16" {
		t.Fatalf("endpoint options not applied: %+v", e[0])
	}
	res, err = m.Apply(ctx, owner, f3, Options{Prune: true})
	if err != nil || len(res.Changes) != 1 || res.Changes[0].Action != "delete" {
		t.Fatalf("prune: %+v %v", res, err)
	}
	if _, ok := pm.Get("web-staging"); ok {
		t.Fatal("pruned pod still there")
	}
}

func TestApplyPermissions(t *testing.T) {
	m, pm, _ := newMod(t)
	ctx := context.Background()
	owner := &authz.Principal{UserID: "u", Owner: true}
	f, _ := Parse([]byte(shop))
	if _, err := m.Apply(ctx, owner, f, Options{}); err != nil {
		t.Fatal(err)
	}
	authz.SetParents(func(res string) []string {
		if p, ok := pm.Get(strings.TrimPrefix(res, "pod:")); ok && p.Project != "" {
			return []string{authz.ProjectResource(p.Project, p.Environment), authz.ProjectResource(p.Project, "")}
		}
		return nil
	})
	defer authz.SetParents(func(string) []string { return nil })

	// A staging developer may change staging pods, not production ones.
	dev := &authz.Principal{UserID: "d", Grants: []authz.Grant{{Action: "pods.*", Resource: "project:shop/staging"}, {Action: "endpoints.*", Resource: "project:shop/staging"}}}
	staging := strings.Replace(shop, "    environment: staging\n    image: traefik/whoami:v1.10.3\n", "    environment: staging\n    image: traefik/whoami:v1.11.0\n", 1)
	f2, _ := Parse([]byte(staging))
	if _, err := m.Apply(ctx, dev, f2, Options{}); err != nil {
		t.Fatalf("staging change refused: %v", err)
	}
	prod := strings.Replace(shop, "  - name: web\n    image: traefik/whoami:v1.10.3\n", "  - name: web\n    image: traefik/whoami:v1.11.0\n", 1)
	f3, _ := Parse([]byte(prod))
	if _, err := m.Apply(ctx, dev, f3, Options{DryRun: true}); err == nil {
		t.Fatal("staging developer changed production")
	}
	if _, err := m.Apply(ctx, dev, File{Project: "other"}, Options{DryRun: true}); err == nil {
		t.Fatal("project created without pods.create on everything")
	}
	// Pods outside the project are not taken over.
	_, _ = pm.Create(pods.Spec{Name: "solo", Image: "busybox:1.36"}, owner)
	f4, _ := Parse([]byte("project: shop\npods:\n  - name: solo\n    image: busybox:1.36\n"))
	if _, err := m.Apply(ctx, owner, f4, Options{DryRun: true}); err == nil || !strings.Contains(err.Error(), "outside project") {
		t.Fatalf("pod outside the project: %v", err)
	}
}
