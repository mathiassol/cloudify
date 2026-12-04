package templates

import (
	"strings"
	"testing"
)

func load(t *testing.T) *Module {
	m := New()
	entries, _ := builtinFS.ReadDir("builtin")
	for _, e := range entries {
		b, _ := builtinFS.ReadFile("builtin/" + e.Name())
		tp, err := Parse(b)
		if err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		m.builtin[tp.ID] = tp
	}
	return m
}

func TestMinecraftTemplateRender(t *testing.T) {
	m := load(t)
	tp, _ := m.Get("minecraft-java")
	r, err := tp.Render("mc", map[string]any{
		"type": "neoforge", "version": "1.21.1", "memory": "6G",
		"modrinth": []any{"create", "jei", "sodium"}, "voiceChat": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := r.Spec
	if s.Image != "docker.io/itzg/minecraft-server:latest" || s.Env["TYPE"] != "NEOFORGE" || s.Env["VERSION"] != "1.21.1" ||
		s.Env["MODRINTH_PROJECTS"] != "create,jei,sodium" || s.Env["MEMORY"] != "6G" || s.Env["EULA"] != "TRUE" {
		t.Fatalf("env: %+v", s.Env)
	}
	if s.MemoryMB != 6*1024+1024 {
		t.Fatalf("memory %d", s.MemoryMB)
	}
	if _, ok := s.Env["SEED"]; ok {
		t.Fatal("empty optional env kept")
	}
	if len(s.Ports) != 2 || len(r.Endpoints) != 2 || r.Endpoints[0].PortNum != 25565 || r.Endpoints[0].SRV != "minecraft" {
		t.Fatalf("ports %+v endpoints %+v", s.Ports, r.Endpoints)
	}
	if len(s.Secrets) != 1 || s.Secrets[0].Env != "RCON_PASSWORD" {
		t.Fatalf("secrets %+v", s.Secrets)
	}
	if err := s.Normalize(); err != nil {
		t.Fatalf("rendered spec invalid: %v", err)
	}
	// Voice chat off -> no UDP port or endpoint.
	r2, _ := tp.Render("mc2", map[string]any{"version": "1.21.1"})
	if len(r2.Spec.Ports) != 1 || len(r2.Endpoints) != 1 {
		t.Fatalf("voice chat should be off: %+v", r2.Endpoints)
	}
	if _, err := tp.Render("x", map[string]any{"type": "BUKKIT"}); err == nil || !strings.Contains(err.Error(), "one of") {
		t.Fatalf("enum not validated: %v", err)
	}
	if _, err := tp.Render("x", map[string]any{"bogus": 1}); err == nil {
		t.Fatal("unknown param accepted")
	}
}

func TestAllBuiltinsRender(t *testing.T) {
	m := load(t)
	required := map[string]map[string]any{
		"node-app":   {"repo": "https://github.com/x/y"},
		"python-app": {"repo": "https://github.com/x/y"},
		"container":  {"image": "nginx", "port": 8080},
	}
	for id, tp := range m.builtin {
		r, err := tp.Render("app-"+id, required[id])
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if err := r.Spec.Normalize(); err != nil {
			t.Fatalf("%s spec invalid: %v", id, err)
		}
	}
}

func TestTemplatesShipHealthChecks(t *testing.T) {
	m := load(t)
	want := map[string]string{"minecraft-java": "tcp", "postgres": "command", "redis": "tcp", "static-site": "tcp", "node-app": "tcp", "python-app": "tcp"}
	params := map[string]map[string]any{"node-app": {"repo": "https://github.com/x/y"}, "python-app": {"repo": "https://github.com/x/y"}}
	for id, typ := range want {
		r, err := m.builtin[id].Render("app-"+id, params[id])
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if err := r.Spec.Normalize(); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if r.Spec.HealthCheck == nil || r.Spec.HealthCheck.Type != typ {
			t.Errorf("%s: health check %+v, want %s", id, r.Spec.HealthCheck, typ)
		}
	}
}
