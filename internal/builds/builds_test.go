package builds

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"golang.org/x/crypto/ssh"

	"github.com/mathiassol/cloudify/internal/compose"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDetect(t *testing.T) {
	dir := t.TempDir()
	if k, _, _ := detect(dir, Repo{Kind: KindAuto}); k != KindRailpack {
		t.Fatalf("empty repo: %s", k)
	}
	write(t, dir, "compose.yaml", "services: {}")
	if k, f, _ := detect(dir, Repo{Kind: KindAuto}); k != KindCompose || f != "compose.yaml" {
		t.Fatalf("compose: %s %s", k, f)
	}
	write(t, dir, "Dockerfile", "FROM scratch")
	if k, f, _ := detect(dir, Repo{Kind: KindAuto}); k != KindDockerfile || f != "Dockerfile" {
		t.Fatalf("dockerfile wins: %s %s", k, f)
	}
	write(t, dir, "web/Dockerfile", "FROM scratch")
	if k, f, _ := detect(dir, Repo{Kind: KindAuto, Context: "web"}); k != KindDockerfile || f != "web/Dockerfile" {
		t.Fatalf("context: %s %s", k, f)
	}
	if _, _, err := detect(dir, Repo{Kind: KindDockerfile, Path: "nope/Dockerfile"}); err == nil {
		t.Fatal("missing Dockerfile accepted")
	}
	if k, _, _ := detect(dir, Repo{Kind: KindRailpack}); k != KindRailpack {
		t.Fatal("explicit railpack ignored")
	}
}

func TestNormalize(t *testing.T) {
	ok := []Repo{
		{ID: "web", URL: "https://github.com/me/web"},
		{ID: "web", URL: "git@github.com:me/web.git", Auth: AuthSSH},
		{ID: "web", URL: "ssh://git@git.example.com:2222/me/web.git", Auth: AuthSSH},
		{ID: "web", URL: "https://gitlab.com/me/web", Auth: AuthToken, Branch: "release/1.2", Path: "deploy/Dockerfile"},
	}
	for _, r := range ok {
		if err := r.normalize(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	bad := []Repo{
		{ID: "Web", URL: "https://github.com/me/web"},
		{ID: "web", URL: "https://user:pw@github.com/me/web"},
		{ID: "web", URL: "git@github.com:me/web.git"},
		{ID: "web", URL: "ftp://x/y"},
		// Not host:path, so go-git would clone a local folder.
		{ID: "web", URL: "git@x/../../../../etc", Auth: AuthSSH},
		{ID: "web", URL: "git@/etc", Auth: AuthSSH},
		{ID: "web", URL: "ssh:///etc", Auth: AuthSSH},
		{ID: "web", URL: "file:///etc", Auth: AuthSSH},
		{ID: "web", URL: "https:///etc"},
		{ID: "web", URL: "https://github.com/me/web", Path: "../etc/passwd"},
		{ID: "web", URL: "https://github.com/me/web", Kind: "magic"},
		{ID: "web", URL: "https://github.com/me/web", Branch: "a b"},
	}
	for _, r := range bad {
		if err := r.normalize(); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
}

func TestDeployKey(t *testing.T) {
	priv, pub, err := newDeployKey("cloudify-web")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(pub, "ssh-ed25519 ") || !strings.HasSuffix(pub, " cloudify-web") {
		t.Fatalf("public key %q", pub)
	}
	signer, err := ssh.ParsePrivateKey([]byte(priv))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(pub, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))) {
		t.Fatal("keys do not match")
	}
}

func TestSingleCompose(t *testing.T) {
	r := Repo{ID: "web", Port: 3000, HealthPath: "/health", Env: map[string]string{"NODE_ENV": "production"},
		Volumes: []rt.Volume{{Name: "data", Path: "/data"}}, MemoryMB: 256}
	text, err := singleCompose(r, "cloudify.local/web/app:d1", "app")
	if err != nil {
		t.Fatal(err)
	}
	p, err := compose.MakePlan(context.Background(), "web", "production", compose.Source{Compose: text})
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	s := p.Pods[0].Spec
	if s.Name != "web-app" || s.Image != "cloudify.local/web/app:d1" || s.Env["NODE_ENV"] != "production" || s.MemoryMB != 256 ||
		s.HealthCheck == nil || s.HealthCheck.Path != "/health" || s.HealthCheck.Port != 3000 || len(s.Volumes) != 1 {
		t.Fatalf("spec: %+v", s)
	}
}

func TestLoadComposeBuilds(t *testing.T) {
	src := t.TempDir()
	write(t, src, "deploy/compose.yaml", `services:
  web:
    build:
      context: ../app
      dockerfile: docker/Dockerfile.prod
      args: {VERSION: "2"}
      target: runtime
    env_file: web.env
    volumes: ["./conf:/etc/web"]
  cache:
    image: redis:7
`)
	write(t, src, "deploy/web.env", "MODE=prod\n")
	write(t, src, "deploy/conf/a.conf", "a=1\n")
	write(t, src, "app/docker/Dockerfile.prod", "FROM scratch\n")
	cs, builds, err := loadCompose(context.Background(), src, "deploy/compose.yaml", Repo{ID: "shop", Env: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	b, ok := builds["web"]
	if !ok || len(builds) != 1 {
		t.Fatalf("builds: %+v", builds)
	}
	if b.context != "app" || b.dockerfile != "app/docker/Dockerfile.prod" || b.args["VERSION"] != "2" || b.target != "runtime" {
		t.Fatalf("build: %+v", b)
	}
	cs.Images = map[string]string{"web": "cloudify.local/shop/web:d1"}
	p, err := compose.MakePlan(context.Background(), "shop", "production", cs)
	if err != nil {
		t.Fatal(err)
	}
	for _, pp := range p.Pods {
		if pp.Service != "web" {
			continue
		}
		if pp.Spec.Image != "cloudify.local/shop/web:d1" || pp.Spec.Env["MODE"] != "prod" {
			t.Fatalf("web: %+v", pp.Spec)
		}
		found := false
		for _, f := range pp.Spec.Files {
			found = found || (f.Path == "/etc/web/a.conf" && f.Content == "a=1\n")
		}
		if !found {
			t.Fatalf("folder ./conf not mounted as files: %+v", pp.Spec.Files)
		}
	}
}

func TestCloneLocal(t *testing.T) {
	dir := t.TempDir()
	r, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "Dockerfile", "FROM scratch\n")
	wt, _ := r.Worktree()
	_, _ = wt.Add(".")
	sig := &object.Signature{Name: "Ada", Email: "ada@example.com", When: time.Now()}
	if _, err := wt.Commit("first commit\n\nbody", &git.CommitOptions{Author: sig}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "src")
	c, _, err := clone(context.Background(), out, cloneOpts{URL: dir, Auth: AuthNone})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Hash) != 40 || c.Message != "first commit" || c.Author != "Ada" {
		t.Fatalf("commit %+v", c)
	}
	if _, err := os.Stat(filepath.Join(out, "Dockerfile")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := clone(context.Background(), filepath.Join(t.TempDir(), "x"), cloneOpts{URL: dir, Branch: "nope"}); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("missing branch: %v", err)
	}
}

func TestKept(t *testing.T) {
	m := &Module{}
	_ = m
	ds := []Deploy{}
	now := time.Now()
	for i := 0; i < 8; i++ {
		ds = append(ds, Deploy{ID: string(rune('a' + i)), State: StateSuperseded, CreatedAt: now.Add(time.Duration(i) * time.Minute),
			Images: map[string]string{"app": "img-" + string(rune('a'+i))}})
	}
	ds[7].State = StateLive
	ds[6].State = StateFailed
	sortNewest(ds)
	if ds[0].ID != "h" {
		t.Fatal("sort")
	}
}
