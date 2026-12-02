package secrets

import (
	"context"
	"fmt"
	"math/rand"
	"testing"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/keyring"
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
