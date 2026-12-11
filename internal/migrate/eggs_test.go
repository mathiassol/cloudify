package migrate

import (
	"os"
	"strings"
	"testing"

	"github.com/mathiassol/cloudify/internal/templates"
)

func TestEggTemplate(t *testing.T) {
	b, err := os.ReadFile("testdata/paper-egg.json")
	if err != nil {
		t.Fatal(err)
	}
	egg, err := ParseEgg(b)
	if err != nil {
		t.Fatal(err)
	}
	src, err := EggTemplate(egg)
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := templates.Parse([]byte(src))
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	if tpl.ID != "egg-paper" || tpl.Description != "High performance Minecraft server." {
		t.Fatalf("template %+v", tpl)
	}
	r, err := tpl.Render("mc", map[string]any{"port": 25570, "memory": 3072, "eula": true, "v_MINECRAFT_VERSION": "1.21.4"})
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	s := r.Spec
	switch {
	case s.Image != "ghcr.io/pterodactyl/yolks:java_17": // first label in order: "Java 17"
		t.Fatalf("image %s", s.Image)
	case s.Env["STARTUP"] != "java -Xms128M -XX:MaxRAMPercentage=95.0 -jar {{SERVER_JARFILE}}":
		t.Fatalf("startup %q", s.Env["STARTUP"])
	case s.Env["SERVER_PORT"] != "25570" || s.Env["SERVER_MEMORY"] != "3072" || s.MemoryMB != 3072:
		t.Fatalf("port/memory %v %d", s.Env, s.MemoryMB)
	case s.Env["MINECRAFT_VERSION"] != "1.21.4" || s.Env["SERVER_JARFILE"] != "server.jar" || s.Env["BUILD_NUMBER"] != "latest":
		t.Fatalf("variables %v", s.Env)
	case !s.Console || s.StopCommand != "stop" || s.Query == nil || s.Query.Protocol != "minecraft" || s.Query.Port != 25570:
		t.Fatalf("console/query %+v %v %q", s.Query, s.Console, s.StopCommand)
	case s.Install == nil || s.Install.Image != "ghcr.io/pterodactyl/installers:alpine" || s.Install.Entrypoint[0] != "ash" || !strings.Contains(s.Install.Script, "echo done {{nothing}}"):
		t.Fatalf("install %+v", s.Install)
	case len(s.Volumes) != 1 || s.Volumes[0].Path != "/home/container" || len(s.Ports) != 1 || s.Ports[0].Port != 25570:
		t.Fatalf("volumes/ports %+v %+v", s.Volumes, s.Ports)
	case len(s.ConfigFiles) != 2 || s.ConfigFiles[0].Find["server-port"] != "{{server.build.default.port}}" || s.ConfigFiles[1].File != "eula.txt":
		t.Fatalf("config files %+v", s.ConfigFiles)
	}
	if len(r.Endpoints) != 1 || r.Endpoints[0].PortNum != 25570 || r.Endpoints[0].SRV != "minecraft" {
		t.Fatalf("endpoints %+v", r.Endpoints)
	}
	if err := s.Normalize(); err != nil {
		t.Fatal(err)
	}
	// Without the EULA accepted there is no eula.txt.
	r2, _ := tpl.Render("mc", map[string]any{})
	if len(r2.Spec.ConfigFiles) != 1 {
		t.Fatalf("eula written without consent: %+v", r2.Spec.ConfigFiles)
	}
	if _, err := ParseEgg([]byte(`{"meta":{"version":"other"}}`)); err == nil {
		t.Fatal("non-egg accepted")
	}
}
