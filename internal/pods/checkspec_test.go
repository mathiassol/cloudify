package pods

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/store"
)

func newCheckMod(t *testing.T) *Module {
	st, err := store.OpenMemory(fmt.Sprintf("pchk%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	c := core.New(core.Config{NodeID: "n1"}, st, nil)
	m := New()
	c.Register(nodes.New(), m)
	if err := c.Init(); err != nil {
		t.Fatal(err)
	}
	_ = m.projects().Put("shop", Project{ID: "shop", Environments: []string{"production", "staging"}})
	_ = m.projects().Put("bank", Project{ID: "bank", Environments: []string{"production"}})
	_ = m.pods.Put("web", Pod{Name: "web", Image: "nginx", Isolation: rt.IsolationContainer, Restart: RestartAlways, Node: "n1",
		Project: "shop", Environment: "staging", Volumes: []rt.Volume{{Name: "data", Path: "/data"}}})
	_ = m.pods.Put("vault", Pod{Name: "vault", Image: "db", Isolation: rt.IsolationContainer, Restart: RestartAlways, Node: "n1",
		Project: "bank", Environment: "production", Volumes: []rt.Volume{{Name: "data", Path: "/data"}}})
	return m
}

func grants(gs ...string) *authz.Principal {
	p := &authz.Principal{UserID: "u"}
	for _, g := range gs {
		a, r, _ := strings.Cut(g, "@")
		p.Grants = append(p.Grants, authz.Grant{Action: a, Resource: r})
	}
	return p
}

func TestCheckSpecVolumesFrom(t *testing.T) {
	m := newCheckMod(t)
	user := grants("pods.*@project:shop")
	spec := Spec{Name: "app", Volumes: []rt.Volume{{Name: "data", Path: "/d", From: "vault"}}}
	if err := m.checkSpec(user, nil, &spec); err == nil {
		t.Fatal("borrowed another project's pod volume without permission on it")
	}
	spec.Volumes[0].From = "web"
	if err := m.checkSpec(user, nil, &spec); err != nil {
		t.Fatalf("own project's volume: %v", err)
	}
	reader := grants("pods.files.read@pod:vault")
	ro := Spec{Name: "app", Volumes: []rt.Volume{{Name: "data", Path: "/d", From: "vault", ReadOnly: true}}}
	if err := m.checkSpec(reader, nil, &ro); err != nil {
		t.Fatalf("read-only with read access: %v", err)
	}
	ro.Volumes[0].ReadOnly = false
	if err := m.checkSpec(reader, nil, &ro); err == nil {
		t.Fatal("writable mount with read access only")
	}
	// Unchanged on update: not checked again (but making it writable is).
	old := &Pod{Name: "app", Volumes: []rt.Volume{{Name: "data", Path: "/d", From: "vault", ReadOnly: true}}}
	keep := Spec{Name: "app", Volumes: []rt.Volume{{Name: "data", Path: "/other", From: "vault", ReadOnly: true}}}
	if err := m.checkSpec(user, old, &keep); err != nil {
		t.Fatalf("unchanged borrowed volume rechecked: %v", err)
	}
	keep.Volumes[0].ReadOnly = false
	if err := m.checkSpec(user, old, &keep); err == nil {
		t.Fatal("read-only borrowed volume made writable without permission")
	}
	if err := m.checkSpec(nil, nil, &spec); err == nil {
		t.Fatal("no principal passed")
	}
	if err := m.checkSpec(System, nil, &Spec{Name: "app", Volumes: []rt.Volume{{Name: "data", Path: "/d", From: "vault"}}}); err != nil {
		t.Fatalf("Cloudify's own change refused: %v", err)
	}
}

func TestUpdateProjectMove(t *testing.T) {
	m := newCheckMod(t)
	manager := grants("pods.manage@pod:web")
	move := func(by *authz.Principal, project, env string) error {
		_, _, err := m.Update(Spec{Name: "web", Image: "nginx", Project: project, Environment: env,
			Volumes: []rt.Volume{{Name: "data", Path: "/data"}}}, by)
		return err
	}
	if err := move(manager, "bank", "production"); err == nil || !strings.Contains(err.Error(), "moving") {
		t.Fatal("moved a pod into a project without pods.create there")
	}
	if err := move(manager, "shop", "production"); err == nil || !strings.Contains(err.Error(), "moving") {
		t.Fatal("moved a pod into an environment without pods.create there")
	}
	if err := move(manager, "", ""); err == nil || !strings.Contains(err.Error(), "moving") {
		t.Fatal("moved a pod out of its project without pods.create")
	}
	if err := move(manager, "shop", "staging"); err != nil {
		t.Fatalf("an update that stays put: %v", err)
	}
	if err := move(grants("pods.manage@pod:web", "pods.create@project:shop/production"), "shop", "production"); err != nil {
		t.Fatalf("move with pods.create on the target: %v", err)
	}
}

func TestCheckSpecSecrets(t *testing.T) {
	m := newCheckMod(t)
	user := grants("pods.*@project:shop")
	spec := Spec{Name: "web", Secrets: []SecretRef{{Name: "CF_API_TOKEN", Env: "T"}, {Name: "DB", Env: "DB"}}}
	old := &Pod{Name: "web", Secrets: []SecretRef{{Name: "DB", Env: "DB"}}}
	inheritSecretScopes(old, &spec)
	if err := m.checkSpec(user, old, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Secrets[0].Scope != SecretScopeProject {
		t.Fatalf("a new reference of someone who may not reveal secrets reaches server-wide ones: %+v", spec.Secrets[0])
	}
	if spec.Secrets[1].Scope != "" {
		t.Fatalf("an unchanged reference was changed: %+v", spec.Secrets[1])
	}
	// A pinned reference stays pinned when an edit leaves the scope out.
	pinned := &Pod{Name: "web", Secrets: spec.Secrets}
	again := Spec{Name: "web", Secrets: []SecretRef{{Name: "CF_API_TOKEN", Env: "T"}}}
	inheritSecretScopes(pinned, &again)
	if again.Secrets[0].Scope != SecretScopeProject {
		t.Fatal("an edit widened a pinned reference")
	}
	admin := grants("secrets.reveal@*")
	open := Spec{Name: "web", Secrets: []SecretRef{{Name: "CF_API_TOKEN", Env: "T"}}}
	if err := m.checkSpec(admin, nil, &open); err != nil || open.Secrets[0].Scope != "" {
		t.Fatalf("someone who may reveal secrets: %v %+v", err, open.Secrets[0])
	}
	bad := Spec{Name: "web", Image: "x", Secrets: []SecretRef{{Name: "A", Env: "A", Scope: "global"}}}
	if err := bad.Normalize(); err == nil {
		t.Fatal("unknown secret scope accepted")
	}
}

func TestNormalizeConfigFileVolume(t *testing.T) {
	for _, vol := range []string{"../../../../etc", "other"} {
		s := Spec{Name: "mc", Image: "x", Volumes: []rt.Volume{{Name: "data", Path: "/data"}},
			ConfigFiles: []ConfigFile{{File: "cron.d/x", Parser: "file", Volume: vol}}}
		if err := s.Normalize(); err == nil {
			t.Fatalf("config file volume %q accepted", vol)
		}
	}
	s := Spec{Name: "mc", Image: "x", Volumes: []rt.Volume{{Path: "/data"}},
		ConfigFiles: []ConfigFile{{File: "server.properties", Parser: "properties", Volume: "data"}}}
	if err := s.Normalize(); err != nil {
		t.Fatalf("the pod's own volume: %v", err)
	}
}
