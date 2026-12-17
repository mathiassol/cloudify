package builds

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/store"
)

func newTestModule(t *testing.T) *Module {
	st, err := store.OpenMemory(fmt.Sprintf("bld%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	k, _ := keyring.New(keyring.Generate())
	c := core.New(core.Config{NodeID: "n1"}, st, nil)
	c.Keys = k
	m := New()
	m.allowLoopback = true // httptest servers listen on 127.0.0.1
	if err := m.Init(c); err != nil {
		t.Fatal(err)
	}
	return m
}

func sign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerify(t *testing.T) {
	body := `{"ref":"refs/heads/main"}`
	r := httptest.NewRequest("POST", "/hooks/repos/web", strings.NewReader(body))
	r.Header.Set("X-Hub-Signature-256", sign("s3", body))
	if !verify(r, []byte(body), "s3") || verify(r, []byte(body), "other") {
		t.Fatal("GitHub signature")
	}
	r = httptest.NewRequest("POST", "/hooks/repos/web", nil)
	r.Header.Set("X-Gitea-Signature", strings.TrimPrefix(sign("s3", body), "sha256="))
	if !verify(r, []byte(body), "s3") {
		t.Fatal("Gitea signature")
	}
	r = httptest.NewRequest("POST", "/hooks/repos/web", nil)
	r.Header.Set("X-Gitlab-Token", "s3")
	if !verify(r, []byte(body), "s3") {
		t.Fatal("GitLab token")
	}
	r = httptest.NewRequest("POST", "/hooks/repos/web?secret=s3", nil)
	if !verify(r, []byte(body), "s3") || verify(httptest.NewRequest("POST", "/x", nil), []byte(body), "s3") || verify(r, []byte(body), "") {
		t.Fatal("query secret / missing secret")
	}
}

func TestHostAndPath(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/me/web.git":     "https github.com me/web",
		"git@gitlab.com:group/sub/app.git":  "https gitlab.com group/sub/app",
		"https://git.example.com/me/web/":   "https git.example.com me/web",
		"ssh://git@codeberg.org/me/web.git": "https codeberg.org me/web",
	} {
		s, h, p := hostAndPath(in)
		if got := s + " " + h + " " + p; got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestPushHook(t *testing.T) {
	m := newTestModule(t)
	repo := Repo{ID: "web", URL: "https://github.com/me/web", Auth: AuthNone, Kind: KindAuto, Environment: "production", Node: "n2", AutoDeploy: true}
	if err := m.newHookSecret(&repo); err != nil {
		t.Fatal(err)
	}
	_ = m.repos.Put(repo.ID, repo)
	secret := m.hookSecret(repo)
	r := chi.NewRouter()
	m.Routes(r)
	send := func(event, body, sig string) (int, string) {
		req := httptest.NewRequest("POST", "/hooks/repos/web", strings.NewReader(body))
		req.Header.Set("X-GitHub-Event", event)
		if sig != "" {
			req.Header.Set("X-Hub-Signature-256", sig)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	push := func(branch string) string {
		return `{"ref":"refs/heads/` + branch + `","after":"abc123","repository":{"default_branch":"main"}}`
	}
	if code, _ := send("push", push("main"), sign("wrong", push("main"))); code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d", code)
	}
	if code, body := send("ping", `{}`, sign(secret, `{}`)); code != http.StatusAccepted || !strings.Contains(body, "pong") {
		t.Fatalf("ping: %d %s", code, body)
	}
	if _, body := send("push", push("feature"), sign(secret, push("feature"))); !strings.Contains(body, "ignored: branch feature") {
		t.Fatalf("other branch: %s", body)
	}
	if _, body := send("push", push("main"), sign(secret, push("main"))); !strings.Contains(body, "deploying") {
		t.Fatalf("push: %s", body)
	}
	if _, body := send("push", push("main"), sign(secret, push("main"))); !strings.Contains(body, "queued already") {
		t.Fatalf("second push should fold into the queued deploy: %s", body)
	}
	all, _ := m.deploys.FindBy("repo", "web")
	if len(all) != 1 || all[0].Trigger != "push" || all[0].Branch != "main" || all[0].Node != "n2" {
		t.Fatalf("deploys: %+v", all)
	}
	got, _, _ := m.repos.Get("web")
	if got.Provider != "github" {
		t.Fatalf("provider not recorded: %q", got.Provider)
	}
	// Push to deploy switched off.
	got.AutoDeploy = false
	_ = m.repos.Put("web", got)
	_ = m.deploys.Delete(all[0].ID)
	if _, body := send("push", push("main"), sign(secret, push("main"))); !strings.Contains(body, "push to deploy is off") {
		t.Fatalf("auto deploy off: %s", body)
	}
}

func TestPullRequestHook(t *testing.T) {
	m := newTestModule(t)
	repo := Repo{ID: "web", URL: "https://github.com/me/web", Auth: AuthNone, Kind: KindAuto, Environment: "production", Node: "n2", Previews: true}
	if err := m.newHookSecret(&repo); err != nil {
		t.Fatal(err)
	}
	_ = m.repos.Put(repo.ID, repo)
	secret := m.hookSecret(repo)
	r := chi.NewRouter()
	m.Routes(r)
	send := func(body string) string {
		req := httptest.NewRequest("POST", "/hooks/repos/web", strings.NewReader(body))
		req.Header.Set("X-GitHub-Event", "pull_request")
		req.Header.Set("X-Hub-Signature-256", sign(secret, body))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Body.String()
	}
	pr := func(action, head string) string {
		return `{"action":"` + action + `","number":7,"pull_request":{"number":7,"head":{"ref":"feature-x","repo":{"full_name":"` + head + `"}},"base":{"repo":{"full_name":"me/web"}}}}`
	}
	if body := send(pr("opened", "someone/web")); !strings.Contains(body, "fork") {
		t.Fatalf("fork: %s", body)
	}
	if body := send(pr("opened", "me/web")); !strings.Contains(body, "deploying pr-7") {
		t.Fatalf("opened: %s", body)
	}
	if body := send(pr("synchronize", "me/web")); !strings.Contains(body, "queued already") {
		t.Fatalf("synchronize folds into the queued deploy: %s", body)
	}
	all, _ := m.deploys.FindBy("repo", "web")
	if len(all) != 1 || all[0].Environment != "pr-7" || all[0].PR != 7 || all[0].Branch != "feature-x" || all[0].Trigger != "preview" {
		t.Fatalf("deploys: %+v", all)
	}
	repo.Previews = false
	_ = m.repos.Put("web", repo)
	if body := send(pr("opened", "me/web")); !strings.Contains(body, "previews are off") {
		t.Fatalf("previews off: %s", body)
	}
	if previewHost(Repo{PreviewHost: "pr-{n}.web.example.com"}, 7) != "pr-7.web.example.com" {
		t.Fatal("preview host")
	}
}
