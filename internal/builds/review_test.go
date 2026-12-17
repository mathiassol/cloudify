package builds

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mathiassol/cloudify/internal/nodes"
)

// The Git host client never dials this machine, link-local (cloud metadata)
// or multicast addresses, whatever a name resolves to.
func TestHostClientGuard(t *testing.T) {
	m := New()
	for _, a := range []string{"127.0.0.1:80", "[::1]:443", "169.254.169.254:80", "[fe80::1]:80", "0.0.0.0:80", "224.0.0.1:80"} {
		if err := m.dialControl("tcp", a, nil); err == nil {
			t.Errorf("%s allowed", a)
		}
	}
	for _, a := range []string{"192.168.1.20:3000", "10.0.0.5:443", "140.82.112.3:443"} {
		if err := m.dialControl("tcp", a, nil); err != nil {
			t.Errorf("%s refused: %v", a, err)
		}
	}
	// A real request to a loopback server is refused at dial time.
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	h := &hostAPI{prov: ProviderGitea, base: srv.URL, token: "t", hc: m.httpc}
	if err := h.call(context.Background(), "GET", "/user", nil, nil); err == nil || hits.Load() != 0 {
		t.Fatalf("loopback reached: %v (hits %d)", err, hits.Load())
	}
}

// This cluster's own servers on their peer ports are not Git hosts.
func TestHostClientGuardOwnPorts(t *testing.T) {
	m := newTestModule(t)
	m.allowLoopback = false
	nm := nodes.New()
	_ = nm.Init(m.c)
	m.nodes = nm
	_ = nm.Collection().Put("n2", nodes.Node{ID: "n2", Name: "two", Addresses: []string{"192.168.1.12:7443"}})
	if err := m.dialControl("tcp", "192.168.1.12:7443", nil); err == nil {
		t.Fatal("a peer port was allowed")
	}
	if err := m.dialControl("tcp", "192.168.1.12:3000", nil); err != nil {
		t.Fatalf("another port on that server: %v", err)
	}
}

func TestCheckBase(t *testing.T) {
	m := New()
	ctx := context.Background()
	for raw, ok := range map[string]bool{
		"https://gitlab.example.com":  true,
		"http://192.168.1.10:3000":    true,
		"http://10.1.2.3":             true,
		"http://203.0.113.5:3000":     false, // public: plain http would expose the token
		"http://127.0.0.1:3000":       false,
		"http://169.254.169.254":      false,
		"ftp://git.example.com":       false,
		"https://user:pw@example.com": false,
	} {
		if _, err := m.checkBase(ctx, raw, "address"); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// A failed token check says what went wrong, not what the host answered.
func TestAddAccountErrorsDoNotEchoTheHost(t *testing.T) {
	m := newTestModule(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "token refused" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"internal-secret-banner"}`))
			return
		}
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(`{"message":"internal-secret-banner"}`))
	}))
	defer srv.Close()
	for tok, want := range map[string]string{"refused": "refused the token", "other": "did not answer like a Gitea server"} {
		_, err := m.AddAccount(context.Background(), AccountInput{Provider: "gitea", URL: srv.URL, Token: tok}, "u1")
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "banner") || strings.Contains(err.Error(), "418") {
			t.Errorf("%s: %v", tok, err)
		}
	}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	if _, err := m.AddAccount(context.Background(), AccountInput{Provider: "gitea", URL: "http://" + addr, Token: "x"}, "u1"); err == nil || !strings.Contains(err.Error(), "could not reach") {
		t.Errorf("closed port: %v", err)
	}
}

func TestValidSlug(t *testing.T) {
	for s, ok := range map[string]bool{
		"acme/web": true, "grp/sub/shop": true, "a_b/c.d-e": true,
		"web": false, "acme/../x": false, "acme/.git": false, ".x/y": false, "acme/web?x=1": false,
		"acme//web": false, "/acme/web": false, "acme/web/": false, "acme/w eb": false,
	} {
		if validSlug(s) != ok {
			t.Errorf("%q: want %v", s, ok)
		}
	}
}

// With an id on both sides, a matching name is not enough.
func TestReposOfMatchesIDs(t *testing.T) {
	m := newTestModule(t)
	_ = m.repos.Put("a", Repo{ID: "a", Account: "acc", Remote: "acme/web", RemoteID: 7})
	_ = m.repos.Put("b", Repo{ID: "b", Account: "acc", Remote: "acme/old"})
	if got := m.reposOf("acc", 8, "acme/web"); len(got) != 0 {
		t.Fatalf("a re-created repository with the same name took over: %+v", got)
	}
	if got := m.reposOf("acc", 7, "acme/renamed"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("renamed: %+v", got)
	}
	if got := m.reposOf("acc", 9, "acme/old"); len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("no stored id: %+v", got)
	}
}

func forkPR(n int, sha string) []byte {
	return []byte(`{"action":"synchronize","number":` + itoa(n) + `,"pull_request":{"number":` + itoa(n) + `,"head":{"ref":"main","sha":"` + sha +
		`","repo":{"full_name":"mallory/web"}},"base":{"repo":{"full_name":"me/web"}}}}`)
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// While a server runs an older version, fork pull requests are ignored as
// before and nothing can be approved; fork deploys never carry a branch.
func TestForkApprovalsNeedEveryServer(t *testing.T) {
	m := newTestModule(t)
	nm := nodes.New()
	_ = nm.Init(m.c)
	m.nodes = nm
	_ = nm.Collection().Put("n2", nodes.Node{ID: "n2", Name: "builder", Features: []string{nodes.FeatureMoves}})
	repo := Repo{ID: "web", Previews: true, Node: "n2"}
	_ = m.repos.Put("web", repo)
	sha := strings.Repeat("d", 40)
	res, err := m.dispatch(repo, "github", "pull_request", forkPR(3, sha))
	if err != nil || !strings.Contains(res, "ignored: pull request from a fork") {
		t.Fatalf("older builder: %s %v", res, err)
	}
	if all, _ := m.deploys.FindBy("repo", "web"); len(all) != 0 {
		t.Fatalf("deploys created: %+v", all)
	}
	_ = m.deploys.Put("d1", Deploy{ID: "d1", Repo: "web", State: StateAwaiting, PR: 3, Environment: "pr-3", Node: "n2", Ref: "refs/pull/3/head", Commit: sha})
	h := ownerRouter(m)
	if code, out := do(t, h, "POST", "/repos/web/deploys/d1/approve", nil, nil); code != http.StatusConflict || !strings.Contains(errMsg(out), "builder") {
		t.Fatalf("approved with an older builder: %d %v", code, out)
	}
	_ = nm.Collection().Put("n2", nodes.Node{ID: "n2", Name: "builder", Features: nodes.Features})
	_ = m.deploys.Delete("d1")
	if res, _ := m.dispatch(repo, "github", "pull_request", forkPR(3, sha)); !strings.Contains(res, "awaiting approval") {
		t.Fatalf("updated builder: %s", res)
	}
	all, _ := m.deploys.FindBy("repo", "web")
	if len(all) != 1 || all[0].Branch != "" || !strings.Contains(all[0].Message, "(main)") {
		t.Fatalf("the fork's branch name leaked into Branch: %+v", all)
	}
	// A push to main does not fold into the approved fork deploy.
	all[0].State = StateQueued
	_ = m.deploys.Put(all[0].ID, all[0])
	repo.AutoDeploy = true
	if res, _ := m.onPush(repo, []byte(`{"ref":"refs/heads/main","after":"abc","repository":{"default_branch":"main"}}`)); !strings.Contains(res, "deploying") {
		t.Fatalf("push swallowed: %s", res)
	}
}

// Approval is compare-and-set: after the pull request closed (or a newer
// push), it fails instead of reviving the deploy.
func TestApproveAfterClose(t *testing.T) {
	m := newTestModule(t)
	repo := Repo{ID: "web", Previews: true, Node: "n2"}
	_ = m.repos.Put("web", repo)
	sha := strings.Repeat("e", 40)
	if res, _ := m.dispatch(repo, "github", "pull_request", forkPR(4, sha)); !strings.Contains(res, "awaiting approval") {
		t.Fatal(res)
	}
	all, _ := m.deploys.FindBy("repo", "web")
	id := all[0].ID
	m.stopPreviewDeploys("web", "pr-4") // what closePreview does first
	h := ownerRouter(m)
	if code, _ := do(t, h, "POST", "/repos/web/deploys/"+id+"/approve", nil, nil); code != http.StatusConflict {
		t.Fatalf("approved after close: %d", code)
	}
	if d, _, _ := m.deploys.Get(id); d.State != StateCancelled {
		t.Fatalf("state %s", d.State)
	}
	// The swap itself refuses a state that changed under it.
	_ = m.deploys.Put("d2", Deploy{ID: "d2", Repo: "web", State: StateAwaiting, PR: 5, Environment: "pr-5", Node: "n2", Ref: "refs/pull/5/head", Commit: sha})
	_, _ = m.deploys.PatchLive("d2", map[string]any{"state": StateCancelled})
	if code, _ := do(t, h, "POST", "/repos/web/deploys/d2/approve", nil, nil); code != http.StatusConflict {
		t.Fatalf("approved a cancelled deploy: %d", code)
	}
	_ = m.deploys.Put("d3", Deploy{ID: "d3", Repo: "web", State: StateAwaiting, PR: 6, Environment: "pr-6", Node: "n2", Ref: "refs/pull/6/head", Commit: sha})
	if code, out := do(t, h, "POST", "/repos/web/deploys/d3/approve", nil, nil); code != http.StatusOK {
		t.Fatalf("approve: %d %v", code, out)
	}
	if d, _, _ := m.deploys.Get("d3"); d.State != StateQueued || d.ApprovedBy != "u1" {
		t.Fatalf("approved deploy %+v", d)
	}
}

// GitLab sends "update" for title, label and approval changes too: only new
// commits (oldrev set) deploy.
func TestGitLabUpdateNeedsNewCommits(t *testing.T) {
	m := newTestModule(t)
	repo := Repo{ID: "shop", Previews: true, Node: "n2"}
	_ = m.repos.Put("shop", repo)
	mr := func(oldrev string) []byte {
		return []byte(`{"object_kind":"merge_request","object_attributes":{"iid":2,"action":"update","source_branch":"fix","source_project_id":12,"target_project_id":12,"oldrev":"` + oldrev + `","last_commit":{"id":"` + strings.Repeat("f", 40) + `"}}}`)
	}
	if res, _ := m.dispatch(repo, "gitlab", "merge request", mr("")); !strings.Contains(res, "without new commits") {
		t.Fatalf("title change deployed: %s", res)
	}
	if res, _ := m.dispatch(repo, "gitlab", "merge request", mr(strings.Repeat("0", 39)+"1")); !strings.Contains(res, "deploying pr-2") {
		t.Fatalf("new commit: %s", res)
	}
}

// The same signed delivery sent again is ignored.
func TestWebhookReplay(t *testing.T) {
	m := newTestModule(t)
	repo := Repo{ID: "web", URL: "https://github.com/me/web", Auth: AuthNone, Kind: KindAuto, Environment: "production", Node: "n2", AutoDeploy: true}
	_ = m.newHookSecret(&repo)
	_ = m.repos.Put(repo.ID, repo)
	h := ownerRouter(m)
	body := `{"ref":"refs/heads/main","after":"abc","repository":{"default_branch":"main"}}`
	hdr := map[string]string{"X-GitHub-Event": "push", "X-Hub-Signature-256": sign(m.hookSecret(repo), body), "X-GitHub-Delivery": "72d3162e-cc78-11e3-81ab-4c9367dc0958"}
	if _, out := do(t, h, "POST", "/hooks/repos/web", body, hdr); !strings.Contains(out["result"].(string), "deploying") {
		t.Fatalf("first: %v", out)
	}
	if _, out := do(t, h, "POST", "/hooks/repos/web", body, hdr); !strings.Contains(out["result"].(string), "delivered already") {
		t.Fatalf("replay: %v", out)
	}
	// An unsigned request with that id does not reach the list at all.
	hdr["X-Hub-Signature-256"] = "sha256=00"
	hdr["X-GitHub-Delivery"] = "other"
	if code, _ := do(t, h, "POST", "/hooks/repos/web", body, hdr); code != http.StatusUnauthorized {
		t.Fatalf("unsigned: %d", code)
	}
	if _, ok := m.deliveries["X-GitHub-Delivery:other"]; ok {
		t.Fatal("an unsigned delivery was remembered")
	}
}

// Rotating a managed webhook creates the new one first: when that fails, the
// old webhook and its secret stay as they were.
func TestHookRotationFailureKeepsTheOldHook(t *testing.T) {
	m := newTestModule(t)
	f, srv := newFakeGitea(t)
	a, err := m.AddAccount(context.Background(), AccountInput{Provider: "forgejo", URL: srv.URL, Token: "gtok", HookBase: "http://192.168.1.10:7080"}, "u1")
	if err != nil {
		t.Fatal(err)
	}
	repo := Repo{ID: "app", Kind: KindAuto, Environment: "production", Node: "n1"}
	if _, err := m.fromAccount(context.Background(), &repo, a.ID, "alice/app"); err != nil {
		t.Fatal(err)
	}
	_ = m.newHookSecret(&repo)
	_ = m.repos.Put(repo.ID, repo)
	if _, err := m.ensureHook(context.Background(), &repo); err != nil {
		t.Fatal(err)
	}
	before, _, _ := m.repos.Get("app")
	f.mu.Lock()
	f.failCreate = true
	f.mu.Unlock()
	if code, _ := do(t, ownerRouter(m), "POST", "/repos/app/hook", nil, nil); code == http.StatusOK {
		t.Fatal("rotation reported success")
	}
	after, _, _ := m.repos.Get("app")
	if after.RemoteHook != before.RemoteHook || after.HookSealed != before.HookSealed || len(f.hooks) != 1 || f.hooks[before.RemoteHook] == nil {
		t.Fatalf("state changed: %d→%d, hooks %v", before.RemoteHook, after.RemoteHook, f.hooks)
	}
}
