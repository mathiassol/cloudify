package compose

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

func plan(t *testing.T, name string, src Source) *Plan {
	t.Helper()
	proj, dir, cleanup, err := Load(context.Background(), name, src)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	defer cleanup()
	p, err := Convert(proj, dir, name, "", src)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	return p
}

func read(t *testing.T, f string) string {
	b, err := os.ReadFile("testdata/" + f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func byService(p *Plan) map[string]Planned {
	out := map[string]Planned{}
	for _, pp := range p.Pods {
		out[pp.Service] = pp
	}
	return out
}

func TestNextcloud(t *testing.T) {
	p := plan(t, "cloud", Source{Compose: read(t, "nextcloud.yml"), Files: map[string]string{"db.env": read(t, "nextcloud.db.env")}})
	s := byService(p)
	if len(s) != 4 {
		t.Fatalf("services: %v", len(s))
	}
	app, cron := s["app"].Spec, s["cron"].Spec
	if app.Name != "cloud-app" || len(app.Volumes) != 1 || app.Volumes[0].Name != "nextcloud" || app.Volumes[0].From != "" {
		t.Errorf("app volumes: %+v", app.Volumes)
	}
	if len(cron.Volumes) != 1 || cron.Volumes[0].From != "cloud-app" || cron.Volumes[0].Path != "/var/www/html" {
		t.Errorf("cron shares app's volume: %+v", cron.Volumes)
	}
	if strings.Join(cron.Entrypoint, " ") != "/cron.sh" || len(cron.Args) != 0 {
		t.Errorf("cron entrypoint %v args %v", cron.Entrypoint, cron.Args)
	}
	db := s["db"].Spec
	if strings.Join(db.Args, " ") != "--transaction-isolation=READ-COMMITTED" || len(db.Entrypoint) != 0 {
		t.Errorf("db command keeps the image entrypoint: %v / %v", db.Entrypoint, db.Args)
	}
	if db.Env["MYSQL_DATABASE"] != "nextcloud" || app.Env["MYSQL_HOST"] != "db" {
		t.Errorf("env_file not applied: db %v app %v", db.Env, app.Env)
	}
	if len(p.Endpoints) != 1 || p.Endpoints[0].Port != 80 || p.Endpoints[0].Kind != "http" || p.Endpoints[0].Pod != "cloud-app" {
		t.Errorf("endpoints: %+v", p.Endpoints)
	}
	// The volume owner is created before the pod that borrows it.
	pos := map[string]int{}
	for i, pp := range p.Pods {
		pos[pp.Service] = i
	}
	if pos["app"] > pos["cron"] {
		t.Errorf("order: app %d, cron %d", pos["app"], pos["cron"])
	}
	for _, pp := range p.Pods {
		if err := pp.Spec.Normalize(); err != nil {
			t.Errorf("%s: %v", pp.Service, err)
		}
	}
	// The example leaves passwords empty: they are asked for, once per name.
	need := map[string]bool{}
	for _, v := range p.Variables {
		if v.Required && !v.Set && v.Empty {
			need[v.Name] = true
		}
	}
	if !need["MYSQL_ROOT_PASSWORD"] || !need["MYSQL_PASSWORD"] {
		t.Errorf("empty passwords not asked for: %v", p.Variables)
	}
	filled := plan(t, "cloud", Source{Compose: read(t, "nextcloud.yml"), Files: map[string]string{"db.env": read(t, "nextcloud.db.env")},
		Variables: map[string]string{"MYSQL_ROOT_PASSWORD": "r00t", "MYSQL_PASSWORD": "pw"}})
	fs := byService(filled)
	if fs["db"].Spec.Env["MYSQL_PASSWORD"] != "pw" || fs["app"].Spec.Env["MYSQL_PASSWORD"] != "pw" || fs["db"].Spec.Env["MYSQL_ROOT_PASSWORD"] != "r00t" {
		t.Errorf("filled passwords: db %v app %v", fs["db"].Spec.Env, fs["app"].Spec.Env)
	}
}

func TestImmich(t *testing.T) {
	env := strings.ReplaceAll(read(t, "immich.env"), "DB_PASSWORD=postgres", "DB_PASSWORD=s3cret")
	p := plan(t, "immich", Source{Compose: read(t, "immich.yml"), DotEnv: env})
	s := byService(p)
	srv := s["immich-server"].Spec
	if !strings.HasPrefix(srv.Image, "ghcr.io/immich-app/immich-server:") || strings.Contains(srv.Image, "$") {
		t.Errorf("image not interpolated: %s", srv.Image)
	}
	for _, v := range srv.Volumes {
		if v.Path == "/etc/localtime" {
			t.Error("/etc/localtime must not become a volume")
		}
	}
	dbs := s["database"].Spec
	if dbs.Env["POSTGRES_PASSWORD"] != "s3cret" || dbs.ShmMB != 128 {
		t.Errorf("database env %v shm %d", dbs.Env, dbs.ShmMB)
	}
	if s["redis"].Spec.HealthCheck == nil || s["redis"].Spec.HealthCheck.Type != pods.CheckCommand {
		t.Errorf("redis healthcheck: %+v", s["redis"].Spec.HealthCheck)
	}
	if len(p.Endpoints) != 1 || p.Endpoints[0].Port != 2283 || p.Endpoints[0].Kind != "http" {
		t.Errorf("endpoints %+v", p.Endpoints)
	}
	for _, pp := range p.Pods {
		if err := pp.Spec.Normalize(); err != nil {
			t.Errorf("%s: %v", pp.Service, err)
		}
	}
	for _, v := range p.Variables {
		if v.Required && !v.Set {
			t.Errorf("variable %s still needed with the example .env", v.Name)
		}
	}
	// Without the .env, the required variables are reported.
	bare, err := MakePlan(context.Background(), "immich", "", Source{Compose: read(t, "immich.yml")})
	var nv *NeedsVariables
	if !errors.As(err, &nv) || bare == nil || len(nv.Missing) < 3 {
		t.Fatalf("missing variables not reported: %v", err)
	}
	if !strings.Contains(strings.Join(nv.Missing, ","), "UPLOAD_LOCATION") {
		t.Errorf("missing %v", nv.Missing)
	}
}

func TestGitea(t *testing.T) {
	p := plan(t, "git", Source{Compose: read(t, "gitea.yml")})
	s := byService(p)
	srv := s["server"].Spec
	has := map[string]bool{}
	for _, a := range srv.Aliases {
		has[a] = true
	}
	if !has["server"] || !has["gitea"] {
		t.Errorf("aliases %v", srv.Aliases)
	}
	if len(srv.Volumes) != 1 || srv.Volumes[0].Path != "/data" {
		t.Errorf("volumes %+v (time zone mounts must be skipped)", srv.Volumes)
	}
	kinds := map[int]string{}
	for _, e := range p.Endpoints {
		kinds[e.Port] = e.Kind
	}
	if kinds[3000] != "http" || kinds[22] != "tcp" {
		t.Errorf("endpoints %+v", p.Endpoints)
	}
	if srv.Restart != pods.RestartAlways {
		t.Errorf("restart %s", srv.Restart)
	}
}

func TestWarningsAndErrors(t *testing.T) {
	src := Source{Compose: `
services:
  web:
    image: nginx
    privileged: true
    cap_add: [NET_ADMIN]
    network_mode: host
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - ./site:/usr/share/nginx/html
      - ./nginx.conf:/etc/nginx/nginx.conf:ro
    deploy:
      replicas: 3
      resources:
        limits: {cpus: "0.5", memory: 256M}
  migrate:
    image: busybox
    command: ["sh", "-c", "echo migrate"]
  app:
    image: busybox
    depends_on:
      migrate: {condition: service_completed_successfully}
      web: {condition: service_healthy}
`, Files: map[string]string{"nginx.conf": "events {}"}}
	p := plan(t, "x", src)
	s := byService(p)
	web := s["web"].Spec
	if web.CPU != 0.5 || web.MemoryMB != 256 {
		t.Errorf("limits %v %v", web.CPU, web.MemoryMB)
	}
	if len(web.Files) != 1 || web.Files[0].Content != "events {}" {
		t.Errorf("config file %+v", web.Files)
	}
	all := strings.Join(p.Warnings, "\n")
	for _, want := range []string{"privileged", "capabilities", "network_mode host", "Docker socket", "one copy"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing warning about %s in:\n%s", want, all)
		}
	}
	if s["migrate"].Spec.Restart != pods.RestartNever {
		t.Errorf("one-shot job restart %s", s["migrate"].Spec.Restart)
	}
	conds := map[string]string{}
	for _, d := range s["app"].DependsOn {
		conds[d.Pod] = d.Condition
	}
	if conds["x-migrate"] != "completed" || conds["x-web"] != "healthy" {
		t.Errorf("conditions %v", conds)
	}
	if _, err := Convert(mustLoad(t, "services: {a: {build: .}}"), "", "x", "", Source{}); err == nil || !strings.Contains(err.Error(), "built from source") {
		t.Errorf("build-only service: %v", err)
	}
}

func mustLoad(t *testing.T, compose string) *types.Project {
	t.Helper()
	proj, _, cleanup, err := Load(context.Background(), "x", Source{Compose: compose})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	return proj
}

// Media servers and home automation need devices, GPUs and the host network.
func TestAdvancedOptions(t *testing.T) {
	p := plan(t, "media", Source{Compose: `
services:
  jellyfin:
    image: jellyfin/jellyfin
    init: true
    devices: ["/dev/dri:/dev/dri"]
    deploy:
      resources:
        reservations:
          devices:
            - driver: nvidia
              count: all
              capabilities: [gpu]
    ulimits:
      nofile: {soft: 4096, hard: 8192}
      nproc: 512
    sysctls:
      net.core.somaxconn: "1024"
    extra_hosts: ["metadata.local:10.0.0.9"]
  homeassistant:
    image: ghcr.io/home-assistant/home-assistant:stable
    network_mode: host
    privileged: true
    read_only: true
    cap_add: [net_admin, CAP_NET_RAW]
    devices: ["/dev/ttyUSB0:/dev/ttyACM0:rw"]
    security_opt: ["seccomp:unconfined"]
`})
	byService := map[string]Planned{}
	for _, pp := range p.Pods {
		byService[pp.Service] = pp
	}
	j := byService["jellyfin"].Spec.Advanced
	if j == nil || !j.Init || j.GPUs != "nvidia" || len(j.Devices) != 1 || j.Devices[0] != "/dev/dri" ||
		j.Ulimits["nofile"] != (rt.Ulimit{Soft: 4096, Hard: 8192}) || j.Ulimits["nproc"] != (rt.Ulimit{Soft: 512, Hard: 512}) ||
		j.Sysctls["net.core.somaxconn"] != "1024" || len(j.ExtraHosts) != 1 || j.ExtraHosts[0] != "metadata.local:10.0.0.9" {
		t.Fatalf("jellyfin: %+v", j)
	}
	h := byService["homeassistant"]
	a := h.Spec.Advanced
	if a == nil || !a.HostNetwork || !a.Privileged || !a.ReadOnlyRootFS || strings.Join(a.CapAdd, ",") != "NET_ADMIN,NET_RAW" ||
		a.Devices[0] != "/dev/ttyUSB0:/dev/ttyACM0:rw" || !a.SeccompUnconfined {
		t.Fatalf("home assistant: %+v", a)
	}
	if h.Spec.Project != "" || len(h.Spec.Aliases) != 0 {
		t.Fatalf("host-network pod kept project networking: %+v", h.Spec)
	}
	all := strings.Join(p.Warnings, "\n")
	for _, want := range []string{"jellyfin: needs advanced container options", "homeassistant: uses the server's network"} {
		if !strings.Contains(all, want) {
			t.Errorf("warning %q missing in:\n%s", want, all)
		}
	}
}

func TestReplicas(t *testing.T) {
	p := plan(t, "x", Source{Compose: `
services:
  api:
    image: nginx
    deploy: {replicas: 3}
  worker:
    image: busybox
    scale: 2
    volumes: [cache:/cache]
  files:
    image: busybox
    deploy: {replicas: 2}
    volumes: [shared:/data]
  reader:
    image: busybox
    volumes: [shared:/data]
volumes: {cache: {}, shared: {}}
`})
	s := byService(p)
	if s["api"].Spec.Replicas != 3 {
		t.Errorf("api replicas = %d, want 3", s["api"].Spec.Replicas)
	}
	if s["worker"].Spec.Replicas != 2 {
		t.Errorf("worker replicas = %d, want 2", s["worker"].Spec.Replicas)
	}
	// files and reader share a volume: neither runs copies.
	if s["files"].Spec.Replicas > 1 || s["reader"].Spec.Replicas > 1 {
		t.Errorf("a service sharing a volume runs copies: files %d, reader %d", s["files"].Spec.Replicas, s["reader"].Spec.Replicas)
	}
	// One of files/reader borrows the other's volume: whichever borrows runs one copy.
	for _, n := range []string{"files", "reader"} {
		sp := s[n].Spec
		for _, v := range sp.Volumes {
			if v.From != "" && sp.Replicas > 1 {
				t.Errorf("%s borrows a volume but runs %d copies", n, sp.Replicas)
			}
		}
	}
	all := strings.Join(p.Warnings, "\n")
	if !strings.Contains(all, "each has its own volumes") {
		t.Errorf("no note about per-copy volumes:\n%s", all)
	}
}
