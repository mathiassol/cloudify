package migrate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/hardware"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/store"
)

func newMod(t *testing.T) (*Module, *pods.Module) {
	t.Helper()
	st, err := store.OpenMemory(fmt.Sprintf("mig%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	c := core.New(core.Config{NodeID: "n1", NodeName: "srv1", DataDir: t.TempDir()}, st, nil)
	nm, pm, m := nodes.New(), pods.New(), New()
	m.HTTP = &http.Client{Timeout: time.Minute} // the stand-in servers listen on loopback
	c.Register(nm, pm, m)
	if err := c.Init(); err != nil {
		t.Fatal(err)
	}
	_ = nm.Collection().Put("n1", nodes.Node{ID: "n1", Name: "srv1", SubnetIndex: 1, LastSeen: time.Now(),
		Hardware: hardware.Info{MemoryMB: 16384, Runtimes: hardware.Runtimes{Container: true}}})
	return m, pm
}

func tarGz(t *testing.T, files map[string]string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Uid: 988, Gid: 988, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.WriteHeader(&tar.Header{Name: "../escape.txt", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("x"))
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestPterodactylImport(t *testing.T) {
	m, pm := newMod(t)
	var srv *httptest.Server
	compressed, deleted, stopped := false, false, false
	mux := http.NewServeMux()
	auth := func(w http.ResponseWriter, r *http.Request, key string) bool {
		if r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, "no", 401)
			return false
		}
		return true
	}
	mux.HandleFunc("/api/application/servers", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r, "ptla_x") {
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"attributes":{"id":7,"identifier":"abc123","name":"Survival World","limits":{"memory":4096,"disk":10240,"cpu":200},
		 "egg":3,"nest":1,"allocation":11,"container":{"startup_command":"java -jar {{SERVER_JARFILE}}","image":"ghcr.io/pterodactyl/yolks:java_21",
		 "environment":{"SERVER_JARFILE":"server.jar","MINECRAFT_VERSION":"1.21.4","P_SERVER_LOCATION":"x"}},
		 "relationships":{"allocations":{"data":[{"attributes":{"id":11,"port":25565}},{"attributes":{"id":12,"port":25575}}]}}}}],
		 "meta":{"pagination":{"total_pages":1}}}`))
	})
	mux.HandleFunc("/api/application/servers/7", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"attributes":{"id":7,"identifier":"abc123"}}`))
	})
	mux.HandleFunc("/api/application/nests/1/eggs/3", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"attributes":{"name":"Paper","startup":"java -jar {{SERVER_JARFILE}}","features":["eula"],
		 "config":{"files":"{\"server.properties\":{\"parser\":\"properties\",\"find\":{\"server-port\":\"{{server.build.default.port}}\"}}}","stop":"stop"},
		 "script":{"install":"echo hi","container":"ghcr.io/pterodactyl/installers:alpine","entry":"ash"}}}`))
	})
	mux.HandleFunc("/api/client/servers/abc123/power", func(w http.ResponseWriter, r *http.Request) {
		if auth(w, r, "ptlc_y") {
			stopped = true
		}
	})
	mux.HandleFunc("/api/client/servers/abc123/resources", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"attributes":{"current_state":"offline"}}`))
	})
	mux.HandleFunc("/api/client/servers/abc123/files/list", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"attributes":{"name":"world"}},{"attributes":{"name":"server.properties"}}]}`))
	})
	mux.HandleFunc("/api/client/servers/abc123/files/compress", func(w http.ResponseWriter, r *http.Request) {
		compressed = true
		_, _ = w.Write([]byte(`{"attributes":{"name":"archive-1.tar.gz"}}`))
	})
	mux.HandleFunc("/api/client/servers/abc123/files/download", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"attributes":{"url":"` + srv.URL + `/wings/download"}}`))
	})
	mux.HandleFunc("/api/client/servers/abc123/files/delete", func(w http.ResponseWriter, r *http.Request) { deleted = true })
	mux.HandleFunc("/wings/download", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(tarGz(t, map[string]string{"world/level.dat": "LVL", "server.properties": "server-port=25565\n", "archive-1.tar.gz": "self"}))
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	p, _ := m.panel(pteroInput{URL: srv.URL, AppKey: "ptla_x", ClientKey: "ptlc_y"})
	plans, err := m.pteroScan(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 1 {
		t.Fatalf("plans %+v", plans)
	}
	pl := plans[0]
	s := pl.Spec
	switch {
	case pl.Pod != "survival-world" || pl.Port != 25565 || pl.Egg != "Paper":
		t.Fatalf("plan %+v", pl)
	case s.Env["STARTUP"] != "java -jar {{SERVER_JARFILE}}" || s.Env["SERVER_PORT"] != "25565" || s.Env["MINECRAFT_VERSION"] != "1.21.4" || s.Env["P_SERVER_LOCATION"] != "":
		t.Fatalf("env %v", s.Env)
	case s.MemoryMB != 4096 || s.CPU != 2 || s.DiskGB != 10 || !s.Console || s.StopCommand != "stop" || s.Query == nil || s.Install == nil:
		t.Fatalf("spec %+v", s)
	case len(s.Ports) != 2 || s.Ports[1].Port != 25575 || len(s.ConfigFiles) != 1:
		t.Fatalf("ports %+v config %+v", s.Ports, s.ConfigFiles)
	}
	in := pteroInput{URL: srv.URL, AppKey: "ptla_x", ClientKey: "ptlc_y", CopyFiles: true, StopSource: true,
		Servers: []PteroChoice{{ID: 7, Pod: "mc"}}}
	job := m.newJob("pterodactyl", "u", []string{"mc"})
	m.runPteroImport(context.Background(), &job, p, func() []PteroPlan {
		x := plans[0]
		x.Pod, x.Spec.Name = "mc", "mc"
		return []PteroPlan{x}
	}(), in, &authz.Principal{UserID: "u", Owner: true})
	got, _, _ := m.jobs.Get(job.ID)
	if got.State != "done" || got.Steps[0].State != "done" {
		t.Fatalf("job %+v", got)
	}
	pod, ok := pm.Get("mc")
	if !ok || pod.Console != true || pod.Desired != pods.DesiredStopped {
		t.Fatalf("pod %+v", pod)
	}
	dir := filepath.Join(pm.PodDir("mc"), "volumes", "data")
	if b, _ := os.ReadFile(filepath.Join(dir, "world", "level.dat")); string(b) != "LVL" {
		t.Fatal("files not copied")
	}
	if _, err := os.Stat(filepath.Join(dir, rt.InstalledMarker)); err != nil {
		t.Fatal("imported server would be installed again")
	}
	if _, err := os.Stat(filepath.Join(dir, "archive-1.tar.gz")); err == nil {
		t.Fatal("the archive was unpacked into itself")
	}
	if !compressed || !deleted || !stopped {
		t.Fatalf("panel calls: compress %v delete %v stop %v", compressed, deleted, stopped)
	}
}

func TestUntarStaysInside(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "vol")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "../escape.txt", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("x"))
	_ = tw.WriteHeader(&tar.Header{Name: "link", Linkname: "../../etc", Typeflag: tar.TypeSymlink})
	_ = tw.WriteHeader(&tar.Header{Name: "ok", Linkname: "sub/file", Typeflag: tar.TypeSymlink})
	tw.Close()
	gz.Close()
	if _, err := untarGz(&buf, dir, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(parent, "escape.txt")); err == nil {
		t.Fatal("a file escaped the volume")
	}
	if _, err := os.Lstat(filepath.Join(dir, "link")); err == nil {
		t.Fatal("a link out of the volume was made")
	}
	if _, err := os.Lstat(filepath.Join(dir, "escape.txt")); err != nil {
		t.Fatal("the cleaned path should land inside")
	}
}

// TestUntarLinkChain: links that each look like they stay inside, but lead
// out when followed one after another, must not let an entry escape.
func TestUntarLinkChain(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "p", "vol")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "x/y/", Mode: 0o755, Typeflag: tar.TypeDir})
	_ = tw.WriteHeader(&tar.Header{Name: "x/y/b", Linkname: "../..", Typeflag: tar.TypeSymlink})
	_ = tw.WriteHeader(&tar.Header{Name: "e", Linkname: "x/y/b/../../..", Typeflag: tar.TypeSymlink})
	_ = tw.WriteHeader(&tar.Header{Name: "e/etc/cron.d/evil", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("x"))
	tw.Close()
	gz.Close()
	// On Linux the write fails; Windows resolves ".." in link targets by
	// name, so there the chain simply stays inside. Either way nothing may
	// land outside the volume.
	_, err := untarGz(&buf, dir, "")
	if _, serr := os.Stat(filepath.Join(parent, "etc", "cron.d", "evil")); serr == nil {
		t.Fatal("a file escaped the volume through a chain of links")
	}
	if err == nil && runtime.GOOS != "windows" {
		t.Fatal("writing through a link out of the volume should fail")
	}
}

// TestCopyTreeLinks: links in a container's volume are copied as links,
// never followed, and a link already in the destination is not written
// through.
func TestCopyTreeLinks(t *testing.T) {
	tmp := t.TempDir()
	src, dst, secret, outside := filepath.Join(tmp, "src"), filepath.Join(tmp, "dst"), filepath.Join(tmp, "secret"), filepath.Join(tmp, "outside")
	for _, d := range []string{filepath.Join(src, "d"), dst, secret, outside} {
		_ = os.MkdirAll(d, 0o755)
	}
	_ = os.WriteFile(filepath.Join(secret, "key"), []byte("host"), 0o600)
	_ = os.WriteFile(filepath.Join(src, "d", "f"), []byte("data"), 0o644)
	if err := os.Symlink(secret, filepath.Join(src, "esc")); err != nil {
		t.Skip("symlinks are not available here:", err)
	}
	if err := copyTree(src, dst); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(dst, "esc")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was not copied as a link: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "d", "f")); string(b) != "data" {
		t.Fatal("file not copied")
	}
	// A destination whose folder is a link out must not be written through.
	dst2 := filepath.Join(tmp, "dst2")
	_ = os.MkdirAll(dst2, 0o755)
	_ = os.Symlink(outside, filepath.Join(dst2, "d"))
	_ = copyTree(src, dst2)
	if _, err := os.Stat(filepath.Join(outside, "f")); err == nil {
		t.Fatal("a file was written outside the destination")
	}
}

func TestDockerAdopt(t *testing.T) {
	m, pm := newMod(t)
	vol := t.TempDir()
	_ = os.MkdirAll(filepath.Join(vol, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(vol, "sub", "data.db"), []byte("rows"), 0o600)
	cfg := filepath.Join(t.TempDir(), "nginx.conf")
	_ = os.WriteFile(cfg, []byte("server {}"), 0o644)
	stopped, updated := false, false
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.41/containers/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"Id":"c0ffee1234"}]`))
	})
	mux.HandleFunc("/v1.41/containers/c0ffee1234/json", func(w http.ResponseWriter, r *http.Request) {
		c := map[string]any{"Id": "c0ffee1234", "Name": "/shop_web_1", "State": map[string]any{"Running": true},
			"Config": map[string]any{"Image": "nginx:1.27", "Env": []string{"PATH=/usr/bin", "MODE=prod"}, "Cmd": []string{"nginx", "-g", "daemon off;"},
				"ExposedPorts": map[string]any{"80/tcp": map[string]any{}}, "Labels": map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": "web"}},
			"HostConfig": map[string]any{"PortBindings": map[string]any{"80/tcp": []map[string]string{{"HostIp": "", "HostPort": "8080"}}},
				"RestartPolicy": map[string]string{"Name": "unless-stopped"}, "Memory": 268435456},
			"Mounts": []map[string]any{{"Type": "volume", "Name": "shop_data", "Source": vol, "Destination": "/data", "RW": true},
				{"Type": "bind", "Source": cfg, "Destination": "/etc/nginx/nginx.conf", "RW": false}}}
		_ = json.NewEncoder(w).Encode(c)
	})
	mux.HandleFunc("/v1.41/images/nginx:1.27/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"RepoDigests":["nginx@sha256:x"],"Config":{"Env":["PATH=/usr/bin"],"Cmd":["nginx","-g","daemon off;"]}}`))
	})
	mux.HandleFunc("/v1.41/containers/c0ffee1234/update", func(w http.ResponseWriter, r *http.Request) { updated = true })
	mux.HandleFunc("/v1.41/containers/c0ffee1234/stop", func(w http.ResponseWriter, r *http.Request) { stopped = true })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	m.DockerAPI = srv.URL + "/v1.41"
	d, _ := m.docker()
	plans, err := m.dockerScan(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	p := plans[0]
	s := p.Spec
	switch {
	case p.Pod != "shop-web-1" || p.Project != "shop" || p.LocalOnly:
		t.Fatalf("plan %+v", p)
	case s.Env["MODE"] != "prod" || s.Env["PATH"] != "" || len(s.Args) != 0 || s.Restart != pods.RestartAlways || s.MemoryMB != 256:
		t.Fatalf("spec %+v", s)
	case s.Project != "shop" || len(s.Aliases) != 1 || s.Aliases[0] != "web":
		t.Fatalf("project %q aliases %v", s.Project, s.Aliases)
	case len(s.Volumes) != 1 || s.Volumes[0].Name != "shop-data" || len(s.Files) != 1 || s.Files[0].Content != "server {}":
		t.Fatalf("mounts %+v files %+v", s.Volumes, s.Files)
	case len(p.Publish) != 1 || p.Publish[0].Public != 8080 || p.Publish[0].Port != 80:
		t.Fatalf("publish %+v", p.Publish)
	}
	var published []string
	m.Endpoints = func(_ context.Context, host, pod string, pb Publish, _ string) error {
		published = append(published, fmt.Sprintf("%s %s %d->%d", host, pod, pb.Public, pb.Port))
		return nil
	}
	pr := &authz.Principal{UserID: "u", Owner: true}
	p.Spec.Node = "n1"
	_ = p.Spec.Normalize()
	job := m.newJob("docker", "u", []string{p.Name})
	m.runAdopt(context.Background(), &job, d, []DockerPlan{p}, AdoptInput{Domain: "example.dev"}, pr)
	got, _, _ := m.jobs.Get(job.ID)
	if got.State != "done" {
		t.Fatalf("job %+v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(pm.PodDir("shop-web-1"), "volumes", "shop-data", "sub", "data.db")); string(b) != "rows" {
		t.Fatal("volume not copied")
	}
	if !stopped || !updated {
		t.Fatal("the Docker container was left running or set to restart")
	}
	if _, ok := pm.GetProject("shop"); !ok {
		t.Fatal("compose project not created")
	}
	if len(published) != 1 || published[0] != "shop-web-1.example.dev shop-web-1 8080->80" {
		t.Fatalf("published %v", published)
	}
}

func TestPlatformScans(t *testing.T) {
	m, _ := newMod(t)
	mux := http.NewServeMux()
	// Coolify
	mux.HandleFunc("/coolify/api/v1/resources", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ctok" {
			http.Error(w, "no", 401)
			return
		}
		_, _ = w.Write([]byte(`[{"uuid":"a1","name":"Web","type":"application","fqdn":"https://web.example.dev","environment":{"name":"production","project":{"name":"Shop"}}},
		 {"uuid":"s1","name":"Plausible","type":"service"},{"uuid":"d1","name":"db","type":"standalone-postgresql","image":"postgres:16","postgres_user":"u","postgres_password":"p","postgres_db":"shop"}]`))
	})
	mux.HandleFunc("/coolify/api/v1/applications/a1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"uuid":"a1","build_pack":"nixpacks","git_repository":"me/web","git_branch":"main","ports_exposes":"3000","fqdn":"https://web.example.dev"}`))
	})
	mux.HandleFunc("/coolify/api/v1/applications/a1/envs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"key":"NODE_ENV","value":"production","real_value":"production"},{"key":"X","value":"p","is_preview":true}]`))
	})
	mux.HandleFunc("/coolify/api/v1/services/s1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"uuid":"s1","docker_compose_raw":"` + "c2VydmljZXM6CiAgYXBwOgogICAgaW1hZ2U6IHBsYXVzaWJsZTp2Mgo=" + `"}`))
	})
	mux.HandleFunc("/coolify/api/v1/services/s1/envs", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`[]`)) })
	// Dokploy
	mux.HandleFunc("/dokploy/api/project.all", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "dtok" {
			http.Error(w, "no", 401)
			return
		}
		_, _ = w.Write([]byte(`[{"name":"Blog","environments":[{"name":"production","applications":[{"applicationId":"ap1"}],"compose":[{"composeId":"cp1"}],"redis":[{"redisId":"r1"}]}]}]`))
	})
	mux.HandleFunc("/dokploy/api/application.one", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"applicationId":"ap1","name":"ghost","sourceType":"docker","dockerImage":"ghost:5","env":"url=https://blog.example.dev\n","ports":[{"targetPort":2368}],
		 "domains":[{"host":"blog.example.dev","port":2368}],"mounts":[{"type":"volume","volumeName":"ghost-content","mountPath":"/var/lib/ghost/content"}]}`))
	})
	mux.HandleFunc("/dokploy/api/compose.one", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"composeId":"cp1","name":"umami","sourceType":"raw","composeFile":"services:\n  umami:\n    image: umami:v2\n","env":"A=1"}`))
	})
	mux.HandleFunc("/dokploy/api/redis.one", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"name":"cache","dockerImage":"redis:7","databasePassword":"pw"}`))
	})
	// CapRover
	mux.HandleFunc("/caprover/api/v2/login", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":100,"data":{"token":"cap-token"}}`))
	})
	mux.HandleFunc("/caprover/api/v2/user/apps/appDefinitions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-captain-auth") != "cap-token" {
			http.Error(w, "no", 401)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"appDefinitions":[{"appName":"wiki","instanceCount":2,"containerHttpPort":3000,"deployedVersion":1,
		 "versions":[{"version":1,"deployedImageName":"requarks/wiki:2"}],"envVars":[{"key":"DB_TYPE","value":"sqlite"}],
		 "volumes":[{"containerPath":"/wiki/data","volumeName":"wiki-data"}],"customDomain":[{"publicDomain":"wiki.example.dev"}]}]}}`))
	})
	// Portainer
	mux.HandleFunc("/portainer/api/stacks", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "ptok" {
			http.Error(w, "no", 401)
			return
		}
		_, _ = w.Write([]byte(`[{"Id":4,"Name":"monitoring","Type":2,"Env":[{"name":"GF_PW","value":"x"}]}]`))
	})
	mux.HandleFunc("/portainer/api/stacks/4/file", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"StackFileContent":"services:\n  grafana:\n    image: grafana/grafana:11\n"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx := context.Background()

	apps, err := m.platformScan(ctx, platformInput{Platform: PlatformCoolify, URL: srv.URL + "/coolify", Token: "ctok"})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]PlatformApp{}
	for _, a := range apps {
		by[a.ID] = a
	}
	if a := by["a1"]; a.Kind != "git" || a.Repo.URL != "https://github.com/me/web" || a.Repo.Port != 3000 || a.Env["NODE_ENV"] != "production" || a.Env["X"] != "" ||
		a.Project != "shop" || len(a.Domains) != 1 || a.Domains[0].Host != "web.example.dev" {
		t.Fatalf("coolify app %+v %+v", a, a.Repo)
	}
	if a := by["s1"]; a.Kind != "compose" || !strings.Contains(a.Compose, "plausible:v2") {
		t.Fatalf("coolify service %+v", a)
	}
	if a := by["d1"]; a.Kind != "database" || a.Spec.Env["POSTGRES_PASSWORD"] != "p" || a.Spec.Volumes[0].Path != "/var/lib/postgresql/data" {
		t.Fatalf("coolify db %+v", a)
	}

	apps, err = m.platformScan(ctx, platformInput{Platform: PlatformDokploy, URL: srv.URL + "/dokploy", Token: "dtok"})
	if err != nil || len(apps) != 3 {
		t.Fatalf("dokploy %v %+v", err, apps)
	}
	for _, a := range apps {
		switch a.ID {
		case "app:ap1":
			if a.Kind != "image" || a.Spec.Image != "ghost:5" || a.Spec.Env["url"] != "https://blog.example.dev" || a.Spec.Volumes[0].Name != "ghost-content" || a.Domains[0].Port != 2368 {
				t.Fatalf("dokploy app %+v", a)
			}
		case "compose:cp1":
			if a.Kind != "compose" || a.Env["A"] != "1" {
				t.Fatalf("dokploy compose %+v", a)
			}
		case "redis:r1":
			if a.Spec.Image != "redis:7" || a.Spec.Args[2] != "pw" {
				t.Fatalf("dokploy redis %+v", a)
			}
		}
	}

	apps, err = m.platformScan(ctx, platformInput{Platform: PlatformCapRover, URL: srv.URL + "/caprover", Token: "captain42"})
	if err != nil || len(apps) != 1 {
		t.Fatalf("caprover %v %+v", err, apps)
	}
	if a := apps[0]; a.Spec.Image != "requarks/wiki:2" || a.Spec.Replicas != 2 || a.Spec.Env["DB_TYPE"] != "sqlite" || a.Domains[0].Host != "wiki.example.dev" || a.Domains[0].Port != 3000 {
		t.Fatalf("caprover app %+v", a)
	}

	apps, err = m.platformScan(ctx, platformInput{Platform: PlatformPortainer, URL: srv.URL + "/portainer", Token: "ptok"})
	if err != nil || len(apps) != 1 || !strings.Contains(apps[0].Compose, "grafana/grafana:11") || apps[0].Env["GF_PW"] != "x" {
		t.Fatalf("portainer %v %+v", err, apps)
	}

	// An image app imports as a pod in its project.
	pr := &authz.Principal{UserID: "u", Owner: true}
	did, err := m.importApp(ctx, pr, func() PlatformApp {
		a, _ := m.platformScan(ctx, platformInput{Platform: PlatformCapRover, URL: srv.URL + "/caprover", Token: "captain42"})
		return a[0]
	}(), platformInput{})
	if err != nil || !strings.Contains(did, "pod wiki") {
		t.Fatalf("import: %v %s", err, did)
	}
}

func TestDockerAPIVersion(t *testing.T) {
	for _, tc := range []struct{ header, want string }{{"1.52", "1.52"}, {"", "1.41"}, {"junk", "1.41"}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/_ping" {
				t.Errorf("asked %s", r.URL.Path)
			}
			if tc.header != "" {
				w.Header().Set("Api-Version", tc.header)
			}
			_, _ = w.Write([]byte("OK"))
		}))
		if got := apiVersion(srv.Client(), srv.URL); got != tc.want {
			t.Errorf("Api-Version %q: got %s, want %s", tc.header, got, tc.want)
		}
		srv.Close()
	}
}

func TestHTTPClientRefusesLocalAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("secret"))
	}))
	defer srv.Close()
	c := newHTTPClient(10 * time.Second)
	if _, err := c.Get(srv.URL); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("loopback allowed: %v", err)
	}
	for _, a := range []string{"127.0.0.1", "::1", "169.254.169.254", "fe80::1", "0.0.0.0", "::ffff:127.0.0.1"} {
		if !blockedIP(netip.MustParseAddr(a)) {
			t.Errorf("%s not blocked", a)
		}
	}
	for _, a := range []string{"192.168.92.1", "10.0.0.5", "172.16.1.1", "203.0.113.9", "fd00::1"} {
		if blockedIP(netip.MustParseAddr(a)) {
			t.Errorf("%s blocked (LAN and public servers are import sources)", a)
		}
	}
	// Redirects: no downgrade to http, no API key to another host.
	mk := func(u string, h http.Header) *http.Request {
		r, _ := http.NewRequest("GET", u, nil)
		if h != nil {
			r.Header = h
		}
		return r
	}
	first := mk("https://panel.example/api", http.Header{"X-Api-Key": {"k"}})
	if err := checkRedirect(mk("http://panel.example/api", nil), []*http.Request{first}); err == nil {
		t.Error("https to http redirect followed")
	}
	next := mk("https://elsewhere.example/x", http.Header{"X-Api-Key": {"k"}})
	if err := checkRedirect(next, []*http.Request{first}); err != nil || next.Header.Get("X-Api-Key") != "" {
		t.Errorf("API key followed a redirect to another host: %v", err)
	}
	// Errors carry the status and a short message, never the body.
	err := answerError("GET /x", 500, []byte("root:x:0:0:root:/root:/bin/bash"))
	if strings.Contains(err.Error(), "root:") {
		t.Errorf("body echoed: %v", err)
	}
	if err := answerError("GET /x", 422, []byte(`{"errors":[{"detail":"bad egg"}]}`)); !strings.Contains(err.Error(), "bad egg") {
		t.Errorf("JSON message lost: %v", err)
	}
}
