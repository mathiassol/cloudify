package catalog

import (
	"context"
	"fmt"
	"io/fs"
	"math/rand"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mathiassol/cloudify/internal/compose"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/store"
)

// values fills an app's variables the way the console does.
func values(a App) map[string]string {
	out := map[string]string{}
	for _, v := range a.Variables {
		switch {
		case v.Generate > 0:
			out[v.Name] = strings.Repeat("x", v.Generate)
		case v.Default != "":
			out[v.Name] = v.Default
		case v.Required:
			out[v.Name] = "https://example.com"
		}
	}
	return out
}

func TestBuiltinAppsConvert(t *testing.T) {
	apps := BuiltinApps()
	if len(apps) < 20 {
		t.Fatalf("only %d built-in apps", len(apps))
	}
	ids := map[string]bool{}
	for _, a := range apps {
		t.Run(a.ID, func(t *testing.T) {
			if a.Error != "" {
				t.Fatalf("invalid: %s", a.Error)
			}
			if ids[a.ID] {
				t.Fatal("duplicate id")
			}
			ids[a.ID] = true
			if a.Category == "Other" || a.Icon == "" || a.Website == "" || a.Resources.MemoryMB == 0 {
				t.Errorf("metadata incomplete: category %q icon %q website %q memory %d", a.Category, a.Icon, a.Website, a.Resources.MemoryMB)
			}
			p, err := compose.MakePlan(context.Background(), a.ID, "production", compose.Source{Compose: a.Compose, Variables: values(a)})
			if err != nil {
				t.Fatalf("does not convert: %v", err)
			}
			for _, v := range p.Variables {
				if v.Required && !v.Set {
					t.Errorf("variable %s is needed but not declared in app.yaml", v.Name)
				}
			}
			checked := 0
			for _, pp := range p.Pods {
				if err := pp.Spec.Normalize(); err != nil {
					t.Errorf("%s: %v", pp.Service, err)
				}
				if pp.Spec.HealthCheck != nil {
					checked++
				}
			}
			if checked == 0 {
				t.Error("no service has a health check (add a cloudify.health label)")
			}
			for _, w := range p.Warnings {
				if strings.Contains(w, "not uploaded") || strings.Contains(w, "left out") {
					t.Errorf("warning: %s", w)
				}
			}
		})
	}
}

func TestParseRejects(t *testing.T) {
	for name, meta := range map[string]string{
		"bad id":       "id: Bad_ID\nname: x\ndescription: y\ncompose: 'services: {a: {image: x}}'",
		"no compose":   "id: a\nname: x\ndescription: y",
		"bad variable": "id: a\nname: x\ndescription: y\ncompose: 'services: {a: {image: x}}'\nvariables: [{name: 'A-B'}]",
		"no name":      "id: a\ndescription: y\ncompose: x",
	} {
		if _, err := parse([]byte(meta), nil, "s"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func newMod(t *testing.T) *Module {
	st, err := store.OpenMemory(fmt.Sprintf("cat%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	c := core.New(core.Config{NodeID: "n1"}, st, nil)
	m := New()
	if err := m.Init(c); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCommunitySource(t *testing.T) {
	m := newMod(t)
	repo := fstest.MapFS{
		"apps/hello/app.yaml":     {Data: []byte("id: hello\nname: Hello\ndescription: A test app.\ncategory: Websites\n")},
		"apps/hello/compose.yaml": {Data: []byte("services:\n  web:\n    image: nginx\n")},
		"apps/broken/app.yaml":    {Data: []byte("id: broken\nname: Broken\n")},
		"README.md":               {Data: []byte("catalog")},
	}
	commit := "c1"
	m.fetch = func(context.Context, string, string) (fs.FS, string, func(), error) {
		return repo, commit, func() {}, nil
	}
	_ = m.sources.Put("s1", Source{ID: "s1", Name: "test", URL: "https://example.com/catalog"})
	s, err := m.Sync(context.Background(), "s1")
	if err != nil || s.Apps != 2 || s.Commit != "c1" || s.Error != "" {
		t.Fatalf("sync: %+v %v", s, err)
	}
	a, ok := m.App("s1", "hello")
	if !ok || !strings.Contains(a.Compose, "nginx") || a.Source != "s1" {
		t.Fatalf("app: %+v %v", a, ok)
	}
	if b, ok := m.App("s1", "broken"); !ok || b.Error == "" {
		t.Fatalf("broken app should be listed with its error: %+v", b)
	}
	// An app removed from the repository disappears on the next sync.
	delete(repo, "apps/broken/app.yaml")
	commit = "c2"
	if s, _ = m.Sync(context.Background(), "s1"); s.Apps != 1 {
		t.Fatalf("after removal: %+v", s)
	}
	if _, ok := m.App("s1", "broken"); ok {
		t.Fatal("removed app still listed")
	}
	n := 0
	for _, a := range m.Apps() {
		if a.Source == Builtin {
			n++
		}
	}
	if n < 20 || len(m.Apps()) != n+1 {
		t.Fatalf("apps: %d built-in, %d total", n, len(m.Apps()))
	}
}
