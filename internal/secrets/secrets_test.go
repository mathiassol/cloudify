package secrets

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
)

func newMod(t *testing.T) *Module {
	st, err := store.OpenMemory(fmt.Sprintf("sec%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	k, _ := keyring.New(keyring.Generate())
	c := core.New(core.Config{NodeID: "n1"}, st, nil)
	c.Keys = k
	m := New()
	if err := m.Init(c); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSecretEncryptRoundtrip(t *testing.T) {
	m := newMod(t)
	if _, err := m.Set(SetInput{Scope: ScopeGlobal, Name: "DB_PASS", Value: "hunter2"}, "u"); err != nil {
		t.Fatal(err)
	}
	raw, _, _ := m.c.Store.GetRaw("secrets", ID(ScopeGlobal, "", "DB_PASS"))
	if string(raw) == "" || contains(string(raw), "hunter2") {
		t.Fatalf("plaintext stored: %s", raw)
	}
	env, _, err := m.Resolve(context.Background(), "web", []pods.SecretRef{{Name: "DB_PASS", Env: "PGPASSWORD"}})
	if err != nil || env["PGPASSWORD"] != "hunter2" {
		t.Fatalf("%v %v", env, err)
	}
	if _, err := m.Set(SetInput{Scope: ScopeGlobal, Name: "1bad", Value: "x"}, "u"); err == nil {
		t.Fatal("bad name accepted")
	}
}

func TestSecretScopeResolution(t *testing.T) {
	m := newMod(t)
	m.Set(SetInput{Scope: ScopeGlobal, Name: "TOKEN", Value: "global"}, "u")
	m.Set(SetInput{Scope: ScopeMachine, Name: "TOKEN", Value: "machine"}, "u")
	env, files, err := m.Resolve(context.Background(), "web", []pods.SecretRef{{Name: "TOKEN", Env: "T", File: "token"}})
	if err != nil || env["T"] != "machine" || string(files["token"]) != "machine" {
		t.Fatalf("machine should beat global: %v %v", env, err)
	}
	// pod scope requires the pod to exist on this node; write directly.
	sealed, _ := m.seal(ID(ScopePod, "web", "TOKEN"), "pod")
	m.local.Put(ID(ScopePod, "web", "TOKEN"), Secret{ID: ID(ScopePod, "web", "TOKEN"), Name: "TOKEN", Scope: ScopePod, Target: "web", Sealed: sealed})
	env, _, _ = m.Resolve(context.Background(), "web", []pods.SecretRef{{Name: "TOKEN", Env: "T"}})
	if env["T"] != "pod" {
		t.Fatalf("pod should beat machine: %v", env)
	}
	if _, _, err := m.Resolve(context.Background(), "web", []pods.SecretRef{{Name: "MISSING", Env: "X"}}); err == nil {
		t.Fatal("missing secret resolved")
	}
	// A reference limited to the project never reaches machine or global
	// secrets (added by someone who may not reveal them).
	if env, _, err := m.Resolve(context.Background(), "other", []pods.SecretRef{{Name: "TOKEN", Env: "T", Scope: pods.SecretScopeProject}}); err == nil {
		t.Fatalf("a project-limited reference read a server-wide secret: %v", env)
	}
	env, _, _ = m.Resolve(context.Background(), "web", []pods.SecretRef{{Name: "TOKEN", Env: "T", Scope: pods.SecretScopeProject}})
	if env["T"] != "pod" {
		t.Fatalf("a project-limited reference misses the pod's own secret: %v", env)
	}
	v1, _ := m.Generate(ScopeMachine, "n1", "GEN", 16, "u")
	v2, _ := m.Generate(ScopeMachine, "n1", "GEN", 16, "u")
	if len(v1) != 16 || v1 != v2 {
		t.Fatalf("generate not idempotent: %q %q", v1, v2)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || indexOf(s, sub) >= 0)
}
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func newWithPods(t *testing.T) (*Module, *pods.Module) {
	st, err := store.OpenMemory(fmt.Sprintf("secp%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	k, _ := keyring.New(keyring.Generate())
	c := core.New(core.Config{NodeID: "n1"}, st, nil)
	c.Keys = k
	pm, m := pods.New(), New()
	c.Register(nodes.New(), pm, m)
	if err := c.Init(); err != nil {
		t.Fatal(err)
	}
	return m, pm
}

func TestProjectSecrets(t *testing.T) {
	m, pm := newWithPods(t)
	projects := store.NewCollection[pods.Project](m.c.Store, "projects")
	_ = projects.Put("shop", pods.Project{ID: "shop", Environments: []string{"production", "staging"}})
	col := store.NewCollection[pods.Pod](m.c.Store, "pods")
	_ = col.Put("web", pods.Pod{Name: "web", Project: "shop", Environment: "staging"})
	_ = col.Put("api", pods.Pod{Name: "api", Project: "shop", Environment: "production"})
	_ = col.Put("solo", pods.Pod{Name: "solo"})
	m.Set(SetInput{Scope: ScopeGlobal, Name: "KEY", Value: "global"}, "u")
	if _, err := m.Set(SetInput{Scope: ScopeProject, Target: "shop", Name: "KEY", Value: "project"}, "u"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Set(SetInput{Scope: ScopeProject, Target: "shop/staging", Name: "KEY", Value: "staging"}, "u"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Set(SetInput{Scope: ScopeProject, Target: "shop/dev", Name: "KEY", Value: "x"}, "u"); err == nil {
		t.Fatal("unknown environment accepted")
	}
	if _, err := m.Set(SetInput{Scope: ScopeProject, Target: "nope", Name: "KEY", Value: "x"}, "u"); err == nil {
		t.Fatal("unknown project accepted")
	}
	for pod, want := range map[string]string{"web": "staging", "api": "project", "solo": "global"} {
		env, _, err := m.Resolve(context.Background(), pod, []pods.SecretRef{{Name: "KEY", Env: "K"}})
		if err != nil || env["K"] != want {
			t.Fatalf("%s resolved %v %v, want %s", pod, env, err, want)
		}
	}
	// Only the project's people see its secrets, through project grants.
	authz.SetParents(func(res string) []string {
		if p, ok := pm.Get(strings.TrimPrefix(res, "pod:")); ok && p.Project != "" {
			return []string{authz.ProjectResource(p.Project, p.Environment), authz.ProjectResource(p.Project, "")}
		}
		return nil
	})
	dev := &authz.Principal{Grants: []authz.Grant{{Action: ActView, Resource: "project:shop/staging"}}}
	if !dev.Can(ActView, resource(ScopeProject, "shop/staging")) || dev.Can(ActView, resource(ScopeProject, "shop")) || dev.Can(ActView, resource(ScopeGlobal, "")) {
		t.Fatal("staging developer sees the wrong secrets")
	}
}
