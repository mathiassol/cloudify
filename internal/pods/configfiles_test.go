package pods

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigFiles(t *testing.T) {
	root := t.TempDir()
	write := func(name, s string) { _ = os.WriteFile(filepath.Join(root, name), []byte(s), 0o644) }
	read := func(name string) string { b, _ := os.ReadFile(filepath.Join(root, name)); return string(b) }
	env := map[string]string{"SERVER_PORT": "25570", "SERVER_MEMORY": "2048", "MOTD": "Hi"}
	write("server.properties", "#Minecraft\nserver-port=25565\nmotd=A Minecraft Server\nquery.port=25565\n")
	write("config.yml", "listeners:\n- host: 0.0.0.0:25577\n  query_port: 25577\nonline_mode: true\n")
	write("settings.json", `{"server":{"port":1,"name":"x"}}`)
	write("start.cfg", "port 1\nname x\n")
	files := []ConfigFile{
		{File: "server.properties", Parser: "properties", Find: map[string]string{"server-port": "{{server.build.default.port}}", "query.port": "{{server.build.default.port}}", "motd": "{{server.build.env.MOTD}}", "enable-query": "true"}},
		{File: "config.yml", Parser: "yaml", Find: map[string]string{"listeners[0].query_port": "{{server.build.default.port}}", "listeners[0].host": "0.0.0.0:{{server.build.default.port}}"}},
		{File: "settings.json", Parser: "json", Find: map[string]string{"server.port": "{{server.build.default.port}}", "server.memory": "{{server.build.memory}}"}},
		{File: "start.cfg", Parser: "file", Find: map[string]string{"port": "port {{env.SERVER_PORT}}"}},
		{File: "eula.txt", Parser: "properties", Create: true, Find: map[string]string{"eula": "true"}},
		{File: "missing.properties", Parser: "properties", Find: map[string]string{"a": "b"}},
		{File: "../escape.txt", Parser: "properties", Create: true, Find: map[string]string{"x": "y"}},
	}
	for _, f := range files {
		if err := applyConfigFile(root, f, env); err != nil {
			t.Fatal(f.File, err)
		}
	}
	if p := read("server.properties"); !strings.Contains(p, "server-port=25570") || !strings.Contains(p, "query.port=25570") || !strings.Contains(p, "motd=Hi") ||
		!strings.Contains(p, "enable-query=true") || !strings.HasPrefix(p, "#Minecraft") {
		t.Fatalf("properties:\n%s", p)
	}
	if y := read("config.yml"); !strings.Contains(y, "query_port: 25570") || !strings.Contains(y, "host: 0.0.0.0:25570") || !strings.Contains(y, "online_mode: true") {
		t.Fatalf("yaml:\n%s", y)
	}
	if j := read("settings.json"); !strings.Contains(j, `"port": 25570`) || !strings.Contains(j, `"memory": 2048`) || !strings.Contains(j, `"name": "x"`) {
		t.Fatalf("json:\n%s", j)
	}
	if c := read("start.cfg"); c != "port 25570\nname x\n" {
		t.Fatalf("file:\n%q", c)
	}
	if e := read("eula.txt"); e != "eula=true\n" {
		t.Fatalf("eula: %q", e)
	}
	if _, err := os.Stat(filepath.Join(root, "missing.properties")); err == nil {
		t.Fatal("a missing file was created without create")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "escape.txt")); err == nil {
		t.Fatal("a config file escaped the volume")
	}
}
