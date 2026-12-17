package builds

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/nodes"
)

// router serves the module's routes as an owner.
func ownerRouter(m *Module) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(authz.With(req.Context(), &authz.Principal{UserID: "u1", Owner: true})))
		})
	})
	m.Routes(r)
	return r
}

func do(t *testing.T, h http.Handler, method, path string, body any, hdr map[string]string) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if s, ok := body.(string); ok {
		rd = strings.NewReader(s)
	} else if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func errMsg(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["message"].(string)
	return s
}

func testKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k, string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}

// checkJWT verifies an app JWT and returns its claims.
func checkJWT(t *testing.T, tok string, pub *rsa.PublicKey) map[string]any {
	t.Helper()
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", tok)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("JWT signature: %v", err)
	}
	head, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if !strings.Contains(string(head), `"RS256"`) {
		t.Fatalf("header %s", head)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	claims := map[string]any{}
	_ = json.Unmarshal(raw, &claims)
	return claims
}

func TestAppJWT(t *testing.T) {
	k, p := testKey(t)
	now := time.Now()
	tok, err := appJWT(p, "Iv1.abc", now)
	if err != nil {
		t.Fatal(err)
	}
	c := checkJWT(t, tok, &k.PublicKey)
	iat, exp := int64(c["iat"].(float64)), int64(c["exp"].(float64))
	if c["iss"] != "Iv1.abc" || iat > now.Unix() || exp-now.Unix() > 600 || exp <= now.Unix() {
		t.Fatalf("claims %v", c)
	}
	// PKCS#8 keys work too.
	b, _ := x509.MarshalPKCS8PrivateKey(k)
	if _, err := appJWT(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b})), "1", now); err != nil {
		t.Fatal(err)
	}
	if _, err := appJWT("nope", "1", now); err == nil {
		t.Fatal("a broken key signed")
	}
}

// fakeGitHub is GitHub's API for one app installed on acme.
type fakeGitHub struct {
	t        *testing.T
	key      *rsa.PrivateKey
	pem      string
	mu       sync.Mutex
	tokens   int              // installation tokens handed out
	statuses []string         // commit -> state
	comments map[int64]string // id -> body
	calls    []string
	repos    map[string]ghRepo // full name -> repository
}

func newFakeGitHub(t *testing.T) (*fakeGitHub, *httptest.Server) {
	k, p := testKey(t)
	f := &fakeGitHub{t: t, key: k, pem: p, comments: map[int64]string{}, repos: map[string]ghRepo{
		"acme/web": {ID: 7, FullName: "acme/web", CloneURL: "https://github.example/acme/web.git", DefaultBranch: "main", Private: true},
	}}
	srv := httptest.NewServer(http.StripPrefix("/api/v3", http.HandlerFunc(f.serve)))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	asApp := func() bool {
		if strings.Count(auth, ".") != 2 {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		c := checkJWT(f.t, auth, &f.key.PublicKey)
		if c["iss"] != "Iv1.cloudify" {
			f.t.Errorf("JWT issuer %v", c["iss"])
		}
		return true
	}
	asInstallation := func() bool {
		if auth != "ghs_inst42" {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		return true
	}
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.Method == "POST" && r.URL.Path == "/app-manifests/good-code/conversions":
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 900, "slug": "cloudify-test", "client_id": "Iv1.cloudify", "client_secret": "cs",
			"webhook_secret": "whsec", "pem": f.pem, "owner": map[string]any{"login": "acme", "type": "Organization"}})
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/app-manifests/"):
		w.WriteHeader(http.StatusNotFound)
	case r.Method == "GET" && r.URL.Path == "/app/installations":
		if asApp() {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 42, "account": map[string]any{"login": "acme", "type": "Organization"}}})
		}
	case r.Method == "POST" && r.URL.Path == "/app/installations/42/access_tokens":
		if asApp() {
			f.tokens++
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_inst42", "expires_at": time.Now().Add(time.Hour)})
		}
	case r.Method == "GET" && r.URL.Path == "/installation/repositories":
		if asInstallation() {
			var list []ghRepo
			for _, x := range f.repos {
				list = append(list, x)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "repositories": list})
		}
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/repos/") && strings.Count(r.URL.Path, "/") == 3:
		if asInstallation() {
			x, ok := f.repos[strings.TrimPrefix(r.URL.Path, "/repos/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(x)
		}
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/repos/acme/web/statuses/"):
		if asInstallation() {
			var in map[string]string
			_ = json.Unmarshal(body, &in)
			f.statuses = append(f.statuses, strings.TrimPrefix(r.URL.Path, "/repos/acme/web/statuses/")+" "+in["state"])
			w.WriteHeader(http.StatusCreated)
		}
	case r.Method == "GET" && r.URL.Path == "/repos/acme/web/issues/9/comments":
		if asInstallation() {
			// Someone else copied the marker: that comment is not Cloudify's.
			list := []map[string]any{{"id": 1, "body": "looks good"},
				{"id": 2, "body": "<!-- cloudify-preview:web --> phishing link", "user": map[string]any{"login": "mallory"}}}
			for id, b := range f.comments {
				list = append(list, map[string]any{"id": id, "body": b, "user": map[string]any{"login": "cloudify-test[bot]"}})
			}
			_ = json.NewEncoder(w).Encode(list)
		}
	case r.Method == "POST" && r.URL.Path == "/repos/acme/web/issues/9/comments":
		if asInstallation() {
			var in map[string]string
			_ = json.Unmarshal(body, &in)
			id := int64(100 + len(f.comments))
			f.comments[id] = in["body"]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
		}
	case r.Method == "PATCH" && strings.HasPrefix(r.URL.Path, "/repos/acme/web/issues/comments/"):
		if asInstallation() {
			var in map[string]string
			_ = json.Unmarshal(body, &in)
			var id int64
			_ = json.Unmarshal([]byte(strings.TrimPrefix(r.URL.Path, "/repos/acme/web/issues/comments/")), &id)
			if _, ok := f.comments[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.comments[id] = in["body"]
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
		}
	default:
		f.t.Errorf("unexpected GitHub call %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeGitHub) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting: %s", what)
}

func TestGitHubAccount(t *testing.T) {
	m := newTestModule(t)
	m.dir = t.TempDir()
	f, srv := newFakeGitHub(t)
	h := ownerRouter(m)

	// 1. Start: the manifest and where to post it.
	code, out := do(t, h, "POST", "/git-accounts/github", map[string]any{"origin": "https://console.lan", "url": srv.URL, "org": "acme"}, nil)
	if code != http.StatusCreated {
		t.Fatalf("start: %d %v", code, out)
	}
	acc := out["account"].(map[string]any)
	id := acc["id"].(string)
	action := out["action"].(string)
	if !strings.HasPrefix(action, srv.URL+"/organizations/acme/settings/apps/new?state=") {
		t.Fatalf("action %s", action)
	}
	u, _ := url.Parse(action)
	state := u.Query().Get("state")
	var man map[string]any
	if err := json.Unmarshal([]byte(out["manifest"].(string)), &man); err != nil {
		t.Fatal(err)
	}
	hook := man["hook_attributes"].(map[string]any)
	perms := man["default_permissions"].(map[string]any)
	if hook["active"] != false || out["hooks"] != false || man["public"] != false ||
		man["redirect_url"] != "https://console.lan/repos/github/created/"+id || man["setup_url"] != "https://console.lan/repos/github/installed/"+id ||
		perms["contents"] != "read" || perms["statuses"] != "write" || perms["pull_requests"] != "write" {
		t.Fatalf("manifest (LAN mode: hook inactive) %v", man)
	}
	if acc["stateHash"] != nil || strings.Contains(out["manifest"].(string), state) {
		t.Fatal("the state leaked")
	}
	// A pending account is not listed.
	if _, out := do(t, h, "GET", "/git-accounts", nil, nil); len(out["accounts"].([]any)) != 0 {
		t.Fatalf("pending listed: %v", out)
	}

	// 2. GitHub sends the browser back with a code.
	if code, _ := do(t, h, "POST", "/git-accounts/"+id+"/github/finish", map[string]string{"code": "good-code", "state": "wrong"}, nil); code != http.StatusBadRequest {
		t.Fatalf("wrong state accepted: %d", code)
	}
	if code, _ := do(t, h, "POST", "/git-accounts/"+id+"/github/finish", map[string]string{"code": "bad-code", "state": state}, nil); code != http.StatusBadRequest {
		t.Fatalf("bad code: %d", code)
	}
	code, out = do(t, h, "POST", "/git-accounts/"+id+"/github/finish", map[string]string{"code": "good-code", "state": state}, nil)
	if code != http.StatusOK {
		t.Fatalf("finish: %d %v", code, out)
	}
	acc = out["account"].(map[string]any)
	if acc["appSlug"] != "cloudify-test" || acc["login"] != "acme" || acc["sealed"] != nil || acc["installUrl"] != srv.URL+"/github-apps/cloudify-test/installations/new" || acc["hooks"] != false {
		t.Fatalf("account %v", acc)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "whsec") || strings.Contains(string(raw), "PRIVATE KEY") {
		t.Fatal("a secret was returned")
	}
	if code, _ := do(t, h, "POST", "/git-accounts/"+id+"/github/finish", map[string]string{"code": "good-code", "state": state}, nil); code != http.StatusBadRequest {
		t.Fatal("finished twice")
	}

	// 3. Installed: read the installations with the app's JWT.
	if code, out = do(t, h, "POST", "/git-accounts/"+id+"/sync", nil, nil); code != http.StatusOK {
		t.Fatalf("sync: %d %v", code, out)
	}
	if inst := out["account"].(map[string]any)["installations"].([]any); len(inst) != 1 {
		t.Fatalf("installations %v", inst)
	}

	// 4. The repository list, with a cached installation token.
	for i := 0; i < 2; i++ {
		code, out = do(t, h, "GET", "/git-accounts/"+id+"/repos?q=WEB", nil, nil)
		if code != http.StatusOK || len(out["repos"].([]any)) != 1 || out["repos"].([]any)[0].(map[string]any)["fullName"] != "acme/web" {
			t.Fatalf("repos: %d %v", code, out)
		}
	}
	if f.tokens != 1 {
		t.Fatalf("installation tokens requested %d times, want 1 (cached)", f.tokens)
	}

	// 5. Add a repository from the account.
	repo := Repo{ID: "web", Kind: KindAuto, Environment: "production", Node: "n2", AutoDeploy: true, Previews: true, PreviewHost: "pr-{n}.web.test"}
	if _, err := m.fromAccount(context.Background(), &repo, id, "acme/nope"); err == nil {
		t.Fatal("an unreachable repository was added")
	}
	if _, err := m.fromAccount(context.Background(), &repo, id, "acme/web"); err != nil {
		t.Fatal(err)
	}
	if err := repo.normalize(); err != nil {
		t.Fatal(err)
	}
	if repo.Auth != AuthAccount || repo.URL != "https://github.example/acme/web.git" || repo.RemoteID != 7 || repo.Installation != 42 || repo.Provider != "github" {
		t.Fatalf("repo %+v", repo)
	}
	_ = m.newHookSecret(&repo)
	_ = m.repos.Put(repo.ID, repo)
	if user, pass, err := m.cloneLogin(context.Background(), repo); err != nil || user != "x-access-token" || pass != "ghs_inst42" {
		t.Fatalf("clone login %q %q %v", user, pass, err)
	}
	if code, _ := do(t, h, "DELETE", "/git-accounts/"+id, nil, nil); code != http.StatusConflict {
		t.Fatalf("an account in use was removed: %d", code)
	}

	// 6. The app's webhook: signed with the app's secret, routed by repository.
	send := func(event, body, secret string) (int, string) {
		code, out := do(t, h, "POST", "/hooks/github/"+id, body, map[string]string{"X-GitHub-Event": event, "X-Hub-Signature-256": sign(secret, body)})
		s, _ := out["result"].(string)
		return code, s
	}
	push := `{"ref":"refs/heads/main","after":"abc","repository":{"id":7,"full_name":"acme/web","default_branch":"main"}}`
	if code, _ := send("push", push, "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d", code)
	}
	if code, res := send("push", push, "whsec"); code != http.StatusAccepted || !strings.Contains(res, "web: deploying") {
		t.Fatalf("push: %d %s", code, res)
	}
	other := `{"ref":"refs/heads/main","repository":{"id":8,"full_name":"acme/other"}}`
	if _, res := send("push", other, "whsec"); !strings.Contains(res, "ignored") {
		t.Fatalf("other repository: %s", res)
	}
	// The per-repo address does not take the app's secret.
	req := httptest.NewRequest("POST", "/hooks/repos/web", strings.NewReader(push))
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", sign("whsec", push))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("app secret on the repo hook: %d", w.Code)
	}

	// 7. A pull request from a fork waits for approval, then builds that commit.
	sha1, sha2 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	pr := func(action, sha, head string) string {
		return `{"action":"` + action + `","number":9,"pull_request":{"number":9,"head":{"ref":"patch-1","sha":"` + sha +
			`","repo":{"full_name":"` + head + `"}},"base":{"repo":{"full_name":"acme/web"}}},"repository":{"id":7,"full_name":"acme/web"}}`
	}
	_, res := send("pull_request", pr("opened", sha1, "mallory/web"), "whsec")
	if !strings.Contains(res, "awaiting approval") {
		t.Fatalf("fork: %s", res)
	}
	waiting := func() []Deploy {
		var out []Deploy
		all, _ := m.deploys.FindBy("repo", "web")
		for _, d := range all {
			if d.Environment == "pr-9" {
				out = append(out, d)
			}
		}
		return out
	}
	ds := waiting()
	if len(ds) != 1 || ds[0].State != StateAwaiting || ds[0].Commit != sha1 || ds[0].Ref != "refs/pull/9/head" || ds[0].Fork != "mallory/web" {
		t.Fatalf("fork deploy %+v", ds)
	}
	eventually(t, "pending status", func() bool { return f.count("POST /repos/acme/web/statuses/"+sha1) == 1 })
	if _, res := send("pull_request", pr("synchronize", sha1, "mallory/web"), "whsec"); !strings.Contains(res, "already") {
		t.Fatalf("same commit again: %s", res)
	}
	first := ds[0].ID
	code, out = do(t, h, "POST", "/repos/web/deploys/"+first+"/approve", nil, nil)
	if code != http.StatusOK || out["deploy"].(map[string]any)["state"] != StateQueued || out["deploy"].(map[string]any)["approvedBy"] != "u1" {
		t.Fatalf("approve: %d %v", code, out)
	}
	if code, _ := do(t, h, "POST", "/repos/web/deploys/"+first+"/approve", nil, nil); code != http.StatusConflict {
		t.Fatalf("approved twice: %d", code)
	}
	// A new push needs a new approval; the approved older commit stops.
	if _, res := send("pull_request", pr("synchronize", sha2, "mallory/web"), "whsec"); !strings.Contains(res, "awaiting approval") {
		t.Fatalf("new push: %s", res)
	}
	for _, d := range waiting() {
		switch d.Commit {
		case sha1:
			if d.State != StateCancelled {
				t.Fatalf("older commit still %s", d.State)
			}
		case sha2:
			if d.State != StateAwaiting {
				t.Fatalf("newer commit %s", d.State)
			}
		}
	}
	// Same-repository pull requests build at once, as before.
	if _, res := send("pull_request", pr("opened", sha1, "acme/web"), "whsec"); !strings.Contains(res, "deploying pr-9") {
		t.Fatalf("same repository: %s", res)
	}

	// 8. The preview's address: one comment, updated on later pushes.
	d := Deploy{ID: "d1", Repo: "web", PR: 9, URL: "https://pr-9.web.test", Commit: sha1}
	m.commentPreview(repo, d)
	d.Commit = sha2
	m.commentPreview(repo, d)
	if len(f.comments) != 1 || f.count("POST /repos/acme/web/issues/9/comments") != 1 || f.count("PATCH /repos/acme/web/issues/comments/100") != 1 {
		t.Fatalf("comments %v calls %v", f.comments, f.calls)
	}
	if b := f.comments[100]; !strings.Contains(b, previewMarker("web")) || !strings.Contains(b, "https://pr-9.web.test") || !strings.Contains(b, short(sha2)) {
		t.Fatalf("comment %q", b)
	}

	// 9. Commit statuses go through the installation.
	m.reportStatus(repo, Deploy{ID: "d2", Commit: sha2}, "success", "Live")
	if f.count("POST /repos/acme/web/statuses/"+sha2) < 2 {
		t.Fatalf("status not reported: %v", f.calls)
	}

	// 10. Removal once no repository uses it.
	_ = m.repos.Delete("web")
	code, out = do(t, h, "DELETE", "/git-accounts/"+id, nil, nil)
	if code != http.StatusOK || !strings.Contains(out["note"].(string), "/organizations/acme/settings/apps/cloudify-test") {
		t.Fatalf("remove: %d %v", code, out)
	}
}

// fakeGitea serves the Gitea/Forgejo API (prefix /api/v1) for alice.
type fakeGitea struct {
	mu    sync.Mutex
	calls []string
	hooks map[int64]map[string]any
	next  int64
	// failCreate makes creating webhooks fail.
	failCreate bool
}

func newFakeGitea(t *testing.T) (*fakeGitea, *httptest.Server) {
	f := &fakeGitea{hooks: map[int64]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "token gtok" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"token is required"}`))
			return
		}
		repo := func(id int64, name string) ghRepo {
			return ghRepo{ID: id, FullName: name, CloneURL: "http://" + r.Host + "/" + name + ".git", DefaultBranch: "main"}
		}
		switch {
		case r.URL.Path == "/api/v1/user":
			_, _ = w.Write([]byte(`{"login":"alice"}`))
		case r.URL.Path == "/api/v1/user/repos":
			_ = json.NewEncoder(w).Encode([]ghRepo{repo(1, "alice/app")})
		case r.URL.Path == "/api/v1/user/orgs":
			_, _ = w.Write([]byte(`[{"username":"team"}]`))
		case r.URL.Path == "/api/v1/orgs/team/repos":
			_ = json.NewEncoder(w).Encode([]ghRepo{repo(2, "team/site"), repo(1, "alice/app")})
		case r.Method == "GET" && r.URL.Path == "/api/v1/repos/alice/app":
			_ = json.NewEncoder(w).Encode(repo(1, "alice/app"))
		case r.Method == "POST" && r.URL.Path == "/api/v1/repos/alice/app/hooks":
			if f.failCreate {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.next++
			id := 54 + f.next
			f.hooks[id] = in
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/api/v1/repos/alice/app/hooks/"):
			var id int64
			_ = json.Unmarshal([]byte(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/alice/app/hooks/")), &id)
			if _, ok := f.hooks[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(f.hooks, id)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Gitea call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func TestForgejoAccount(t *testing.T) {
	m := newTestModule(t)
	f, srv := newFakeGitea(t)
	h := ownerRouter(m)
	if code, out := do(t, h, "POST", "/git-accounts", map[string]any{"provider": "forgejo", "url": srv.URL, "token": "wrong"}, nil); code != http.StatusBadRequest ||
		!strings.Contains(errMsg(out), "refused the token") {
		t.Fatalf("a wrong token was accepted: %d %v", code, out)
	}
	code, out := do(t, h, "POST", "/git-accounts", map[string]any{"provider": "forgejo", "url": srv.URL + "/", "token": "gtok", "hookBase": "http://192.168.1.10:7080"}, nil)
	if code != http.StatusCreated {
		t.Fatalf("add: %d %v", code, out)
	}
	acc := out["account"].(map[string]any)
	id := acc["id"].(string)
	if acc["login"] != "alice" || acc["apiBase"] != srv.URL+"/api/v1" || acc["sealed"] != nil || acc["hooks"] != true || acc["name"] != "Forgejo · alice" {
		t.Fatalf("account %v", acc)
	}
	if raw, _ := json.Marshal(out); strings.Contains(string(raw), "gtok") {
		t.Fatal("the token was returned")
	}
	code, out = do(t, h, "GET", "/git-accounts/"+id+"/repos", nil, nil)
	if code != http.StatusOK || len(out["repos"].([]any)) != 2 {
		t.Fatalf("repos (own and the organization's, once each): %d %v", code, out)
	}

	repo := Repo{ID: "app", Kind: KindAuto, Environment: "production", Node: "n1", AutoDeploy: true}
	if _, err := m.fromAccount(context.Background(), &repo, id, "alice/app"); err != nil {
		t.Fatal(err)
	}
	_ = m.newHookSecret(&repo)
	_ = m.repos.Put(repo.ID, repo)
	if note, err := m.ensureHook(context.Background(), &repo); err != nil || note != "" {
		t.Fatalf("hook: %q %v", note, err)
	}
	hk := f.hooks[repo.RemoteHook]
	cfg, _ := hk["config"].(map[string]any)
	if repo.RemoteHook != 55 || hk["type"] != "forgejo" || cfg["url"] != "http://192.168.1.10:7080/api/v1/hooks/repos/app" ||
		cfg["secret"] != m.hookSecret(repo) || cfg["content_type"] != "json" || len(hk["events"].([]any)) != 2 {
		t.Fatalf("hook %d %v", repo.RemoteHook, hk)
	}
	if got, _, _ := m.repos.Get("app"); got.RemoteHook != 55 {
		t.Fatalf("hook id not stored: %d", got.RemoteHook)
	}
	if user, pass, err := m.cloneLogin(context.Background(), repo); err != nil || user != "alice" || pass != "gtok" {
		t.Fatalf("clone login %q %v", user, err)
	}
	// The hook info says it is set up already, without the secret.
	if hi := m.hookInfo(repo); !hi.Managed || hi.Secret != "" {
		t.Fatalf("hook info %+v", hi)
	}
	// A new secret replaces the host's webhook.
	code, out = do(t, h, "POST", "/repos/app/hook", nil, nil)
	got, _, _ := m.repos.Get("app")
	if code != http.StatusOK || got.RemoteHook != 56 || len(f.hooks) != 1 || f.hooks[56]["config"].(map[string]any)["secret"] != m.hookSecret(got) {
		t.Fatalf("rotate: %d %v hooks %v", code, out, f.hooks)
	}
	m.dropHook(context.Background(), got)
	if len(f.hooks) != 0 {
		t.Fatalf("hook left: %v", f.hooks)
	}
}

func TestGitLabAccount(t *testing.T) {
	m := newTestModule(t)
	m.dir = t.TempDir()
	var mu sync.Mutex
	var calls []string
	notes := map[int64]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.EscapedPath())
		if r.Header.Get("PRIVATE-TOKEN") != "gl-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		switch p := r.URL.EscapedPath(); {
		case p == "/api/v4/user":
			_, _ = w.Write([]byte(`{"username":"bob"}`))
		case p == "/api/v4/projects" && r.URL.Query().Get("membership") == "true":
			_, _ = w.Write([]byte(`[{"id":12,"path_with_namespace":"grp/shop","http_url_to_repo":"https://gl.test/grp/shop.git","default_branch":"main","visibility":"private"}]`))
		case p == "/api/v4/projects/grp%2Fshop":
			_, _ = w.Write([]byte(`{"id":12,"path_with_namespace":"grp/shop","http_url_to_repo":"https://gl.test/grp/shop.git","default_branch":"main"}`))
		case r.Method == "POST" && p == "/api/v4/projects/12/hooks":
			if in["token"] == "" || in["push_events"] != true || in["merge_requests_events"] != true || in["url"] != "https://hooks.example/api/v1/hooks/repos/shop" {
				t.Errorf("hook body %v", in)
			}
			_, _ = w.Write([]byte(`{"id":9}`))
		case r.Method == "DELETE" && p == "/api/v4/projects/12/hooks/9":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "POST" && strings.HasPrefix(p, "/api/v4/projects/12/statuses/"):
			if r.URL.Query().Get("state") != "running" {
				t.Errorf("status %v", r.URL.Query())
			}
			w.WriteHeader(http.StatusCreated)
		case r.Method == "GET" && p == "/api/v4/projects/12/merge_requests/3/notes":
			list := []map[string]any{}
			for id, b := range notes {
				list = append(list, map[string]any{"id": id, "body": b, "author": map[string]any{"username": "bob"}})
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == "POST" && p == "/api/v4/projects/12/merge_requests/3/notes":
			notes[5] = in["body"].(string)
			_, _ = w.Write([]byte(`{"id":5}`))
		case r.Method == "PUT" && p == "/api/v4/projects/12/merge_requests/3/notes/5":
			notes[5] = in["body"].(string)
			_, _ = w.Write([]byte(`{"id":5}`))
		default:
			t.Errorf("unexpected GitLab call %s %s", r.Method, p)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a, err := m.AddAccount(context.Background(), AccountInput{Provider: "gitlab", URL: srv.URL, Token: "gl-tok", HookBase: "https://hooks.example"}, "u1")
	if err != nil || a.Login != "bob" || a.APIBase != srv.URL+"/api/v4" {
		t.Fatalf("add: %+v %v", a, err)
	}
	list, err := m.accountRepos(context.Background(), a)
	if err != nil || len(list) != 1 || list[0].FullName != "grp/shop" || !list[0].Private {
		t.Fatalf("repos %+v %v", list, err)
	}
	repo := Repo{ID: "shop", Kind: KindAuto, Environment: "production", Node: "n2", Previews: true}
	if _, err := m.fromAccount(context.Background(), &repo, a.ID, "grp/shop"); err != nil {
		t.Fatal(err)
	}
	_ = m.newHookSecret(&repo)
	_ = m.repos.Put(repo.ID, repo)
	if _, err := m.ensureHook(context.Background(), &repo); err != nil || repo.RemoteHook != 9 {
		t.Fatalf("hook %d %v", repo.RemoteHook, err)
	}
	if user, _, _ := m.cloneLogin(context.Background(), repo); user != "oauth2" {
		t.Fatalf("GitLab clone user %q", user)
	}
	// A merge request from a fork waits for approval at the MR's ref.
	sha := strings.Repeat("c", 40)
	mr := `{"object_kind":"merge_request","object_attributes":{"iid":3,"action":"open","source_branch":"fix","source_project_id":99,"target_project_id":12,"last_commit":{"id":"` + sha + `"},"source":{"path_with_namespace":"eve/shop"}}}`
	res, err := m.dispatch(repo, "gitlab", "merge request", []byte(mr))
	if err != nil || !strings.Contains(res, "awaiting approval") {
		t.Fatalf("fork MR: %s %v", res, err)
	}
	all, _ := m.deploys.FindBy("repo", "shop")
	if len(all) != 1 || all[0].Ref != "refs/merge-requests/3/head" || all[0].Fork != "eve/shop" || all[0].Commit != sha {
		t.Fatalf("deploys %+v", all)
	}
	// The preview comment: created once, then updated.
	d := Deploy{ID: "x", Repo: "shop", PR: 3, URL: "https://pr-3.shop.test", Commit: sha}
	m.commentPreview(repo, d)
	m.commentPreview(repo, d)
	mu.Lock()
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, "POST /api/v4/projects/12/merge_requests/3/notes") || strings.HasPrefix(c, "PUT /api/v4/projects/12/merge_requests/3/notes/5") {
			n++
		}
	}
	mu.Unlock()
	if n != 2 || len(notes) != 1 || !strings.Contains(notes[5], previewMarker("shop")) {
		t.Fatalf("notes %v calls %v", notes, calls)
	}
	m.dropHook(context.Background(), repo)
}

func TestAccountsNeedEveryServer(t *testing.T) {
	m := newTestModule(t)
	nm := nodes.New()
	if err := nm.Init(m.c); err != nil {
		t.Fatal(err)
	}
	m.nodes = nm
	_ = nm.Collection().Put("n1", nodes.Node{ID: "n1", Name: "one", Features: nodes.Features})
	_ = nm.Collection().Put("n2", nodes.Node{ID: "n2", Name: "two", Features: []string{nodes.FeatureMoves}})
	_ = nm.Collection().Put("n3", nodes.Node{ID: "n3", Name: "gone", Removed: true})
	_, err := m.AddAccount(context.Background(), AccountInput{Provider: "gitea", URL: "https://git.example", Token: "x"}, "u1")
	if err == nil || !strings.Contains(err.Error(), "update every server first: two") {
		t.Fatalf("older server not reported: %v", err)
	}
	h := ownerRouter(m)
	if code, out := do(t, h, "POST", "/git-accounts/github", map[string]any{"origin": "https://c.example"}, nil); code != http.StatusConflict {
		t.Fatalf("github start with an older server: %d %v", code, out)
	}
	_ = nm.Collection().Put("n2", nodes.Node{ID: "n2", Name: "two", Features: nodes.Features})
	if b := m.featureBlocker(); b != "" {
		t.Fatalf("blocker %q", b)
	}
}

func TestApproveNeedsPermission(t *testing.T) {
	m := newTestModule(t)
	_ = m.repos.Put("web", Repo{ID: "web", Previews: true, Node: "n2"})
	_ = m.deploys.Put("d1", Deploy{ID: "d1", Repo: "web", State: StateAwaiting, PR: 1, Environment: "pr-1", Node: "n2"})
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p := &authz.Principal{UserID: "viewer", Grants: []authz.Grant{{Action: "pods.view", Resource: "*"}}}
			next.ServeHTTP(w, req.WithContext(authz.With(req.Context(), p)))
		})
	})
	m.Routes(r)
	if code, _ := do(t, r, "POST", "/repos/web/deploys/d1/approve", nil, nil); code != http.StatusForbidden {
		t.Fatalf("a viewer approved: %d", code)
	}
	if code, _ := do(t, r, "GET", "/git-accounts", nil, nil); code != http.StatusForbidden {
		t.Fatalf("a viewer listed accounts: %d", code)
	}
	if d, _, _ := m.deploys.Get("d1"); d.State != StateAwaiting {
		t.Fatal("state changed")
	}
}
