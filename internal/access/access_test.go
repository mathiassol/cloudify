package access

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	mrand "math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/store"
)

func newKey(t *testing.T, comment string) (line, fp string) {
	t.Helper()
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return authorizedLine(k) + " " + comment, ssh.FingerprintSHA256(k)
}

// ---- pure functions ----

func TestRenderKeyFile(t *testing.T) {
	mine, myFP := newKey(t, "me@laptop")
	other, otherFP := newKey(t, "old@box")
	restricted, _ := newKey(t, "backup")
	orig := "# my notes\n" + other + "\ncommand=\"/bin/backup\" " + restricted + "\n"
	k, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(mine))
	want := []ManagedKey{{Key: authorizedLine(k), Comment: "cloudify:mathias/laptop"}}

	out, changed, _ := renderKeyFile(orig, want, nil)
	if !changed || !strings.HasPrefix(out, "# my notes\n"+other+"\n") || !strings.Contains(out, blockBegin+"\n"+authorizedLine(k)+" cloudify:mathias/laptop\n"+blockEnd) {
		t.Fatalf("add block:\n%s", out)
	}
	if _, again, _ := renderKeyFile(out, want, nil); again {
		t.Fatal("render is not idempotent")
	}
	found := keysIn("root", out)
	if len(found) != 3 || !found[2].Managed || found[2].Fingerprint != myFP || !found[1].Restricted || found[0].Managed {
		t.Fatalf("keysIn %+v", found)
	}
	// Removing a key outside the block; managed list empty clears the block.
	out2, _, removed := renderKeyFile(out, nil, map[string]bool{otherFP: true})
	if removed != 1 || strings.Contains(out2, otherFP) || strings.Contains(out2, blockBegin) || !strings.Contains(out2, "# my notes") || !strings.Contains(out2, "backup") {
		t.Fatalf("remove + clear:\n%s", out2)
	}
	// An adopted key (same key outside the block) is deduplicated.
	k2, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(other))
	out3, _, _ := renderKeyFile(orig, []ManagedKey{{Key: authorizedLine(k2)}}, nil)
	if strings.Count(out3, authorizedLine(k2)) != 1 {
		t.Fatalf("adopted key duplicated:\n%s", out3)
	}
}

func TestParsePublicKey(t *testing.T) {
	line, fp := newKey(t, "me@laptop")
	key, typ, gotFP, comment, err := ParsePublicKey("  " + line + "\n")
	if err != nil || typ != ssh.KeyAlgoED25519 || gotFP != fp || comment != "me@laptop" || strings.Contains(key, "laptop") {
		t.Fatalf("parse: %v %s %s %q", err, typ, gotFP, comment)
	}
	if _, _, _, _, err := ParsePublicKey("-----BEGIN OPENSSH PRIVATE KEY-----\nabc"); err == nil || !strings.Contains(err.Error(), "private key") {
		t.Fatalf("private key: %v", err)
	}
	rk, _ := rsa.GenerateKey(rand.Reader, 1024)
	pk, _ := ssh.NewPublicKey(&rk.PublicKey)
	if _, _, _, _, err := ParsePublicKey(authorizedLine(pk)); err == nil {
		t.Fatal("1024-bit RSA accepted")
	}
	if _, _, _, _, err := ParsePublicKey("hello"); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestParseLogs(t *testing.T) {
	logs := `2026-12-03T14:03:15+0000 waw sshd-session[1201]: Accepted publickey for root from 203.0.113.9 port 51544 ssh2: ED25519 SHA256:abcDEF123+/xyz
2026-12-03T15:00:01+00:00 waw sshd[99]: Accepted password for deploy from 198.51.100.7 port 2222 ssh2
2026-12-03T15:00:02+00:00 waw sshd[99]: Connection closed by 1.2.3.4`
	ls := parseLogins(logs)
	if len(ls) != 2 || ls[0].Fingerprint != "SHA256:abcDEF123+/xyz" || ls[0].Account != "root" || ls[0].From != "203.0.113.9" ||
		ls[1].Method != "password" || ls[1].Fingerprint != "" || ls[0].Time.IsZero() || ls[1].Time.Hour() != 15 {
		t.Fatalf("logins %+v", ls)
	}
	fails := `x sshd[1]: Failed password for root from 45.1.1.1 port 1 ssh2
x sshd[1]: Failed password for invalid user admin from 45.1.1.2 port 1 ssh2
x sshd[1]: Invalid user test from 45.1.1.2 port 1
x sshd[1]: Accepted publickey for root from 9.9.9.9 port 1 ssh2`
	if n, ips := countFailures(fails); n != 3 || ips != 2 {
		t.Fatalf("failures %d from %d", n, ips)
	}
	cfg := parseSSHDConfig("port 22\npermitrootlogin without-password\npasswordauthentication yes\n")
	if cfg["port"] != "22" || cfg["passwordauthentication"] != "yes" {
		t.Fatalf("sshd -T %v", cfg)
	}
}

// ---- module with a fake server ----

type fakeHost struct {
	mu       sync.Mutex
	files    map[string]string
	sshd     string
	logins   string
	failures string
	pwOff    bool // password login turned off by the admin, outside Cloudify
	dropIn   bool // Cloudify's drop-in installed
	writes   int
}

func (f *fakeHost) supported() bool { return true }
func (f *fakeHost) accounts() []account {
	return []account{{Name: "root", Home: "/root"}, {Name: "deploy", Home: "/home/deploy", UID: 1000, GID: 1000}}
}
func (f *fakeHost) readKeys(a account) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[a.Name], nil
}
func (f *fakeHost) writeKeys(a account, c string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[a.Name] = c
	f.writes++
	return nil
}
func (f *fakeHost) sshdConfig() (string, error) {
	if f.pwOff || f.dropIn {
		return strings.Replace(f.sshd, "passwordauthentication yes", "passwordauthentication no", 1), nil
	}
	return f.sshd, nil
}
func (f *fakeHost) authLog(_ time.Time, pattern string) (string, error) {
	if strings.HasPrefix(pattern, "Accepted") {
		return f.logins, nil
	}
	return f.failures, nil
}
func (f *fakeHost) setPasswordLogin(off bool) (bool, error) {
	ch := f.dropIn != off
	f.dropIn = off
	return ch, nil
}
func (f *fakeHost) file(a string) string { f.mu.Lock(); defer f.mu.Unlock(); return f.files[a] }

type env struct {
	t     *testing.T
	c     *core.Core
	m     *Module
	auth  *auth.Module
	host  *fakeHost
	srv   *httptest.Server
	owner string // token
	ownID string
}

func newEnv(t *testing.T, rootKeys string) *env {
	t.Helper()
	st, err := store.OpenMemory(fmt.Sprintf("access%d", mrand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	k, _ := keyring.New(keyring.Generate())
	c := core.New(core.Config{NodeID: "n1", NodeName: "srv1"}, st, nil)
	c.Keys = k
	am, nm, m := auth.New(), nodes.New(), New()
	h := &fakeHost{files: map[string]string{"root": rootKeys}, sshd: "port 22\npermitrootlogin prohibit-password\npasswordauthentication yes\n"}
	m.host = h
	c.Register(am, nm, m)
	if err := c.Init(); err != nil {
		t.Fatal(err)
	}
	_ = nm.Collection().Put("n1", nodes.Node{ID: "n1", Name: "srv1", SubnetIndex: 1, LastSeen: time.Now()})
	u, err := am.CreateUser(auth.CreateUserInput{Username: "mathias", Password: "supersecret123", Owner: true})
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := am.CreatePAT(u.ID, "test", time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(c.Handler())
	t.Cleanup(srv.Close)
	return &env{t: t, c: c, m: m, auth: am, host: h, srv: srv, owner: tok, ownID: u.ID}
}

func (e *env) do(token, method, path string, body any) (int, map[string]any) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+"/api/v1"+path, rd)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestServerLoginKeysFollowPermission(t *testing.T) {
	existing, existingFP := newKey(t, "hetzner-rescue")
	e := newEnv(t, existing+"\n")
	mine, myFP := newKey(t, "mathias@desktop")

	// The owner adds a key: it is installed for root, existing keys stay.
	if st, out := e.do(e.owner, "POST", "/ssh/keys", map[string]any{"publicKey": mine}); st != 201 {
		t.Fatalf("add key %d %v", st, out)
	}
	e.m.reconcile()
	root := e.host.file("root")
	if !strings.Contains(root, existing) || !strings.Contains(root, blockBegin) || !strings.Contains(root, "cloudify:mathias/mathias@desktop") {
		t.Fatalf("root keys:\n%s", root)
	}
	// Same key twice is refused.
	if st, _ := e.do(e.owner, "POST", "/ssh/keys", map[string]any{"publicKey": mine}); st != http.StatusConflict {
		t.Fatalf("duplicate key: %d", st)
	}
	// A user without Server login gets nothing installed; granting it installs.
	u, _ := e.auth.CreateUser(auth.CreateUserInput{Username: "alex", Password: "supersecret123"})
	_, alexTok, _ := e.auth.CreatePAT(u.ID, "t", time.Hour, nil)
	alexKey, alexFP := newKey(t, "alex@mac")
	if st, _ := e.do(alexTok, "POST", "/ssh/keys", map[string]any{"publicKey": alexKey, "name": "mac"}); st != 201 {
		t.Fatal("alex cannot add own key")
	}
	e.m.reconcile()
	if strings.Contains(e.host.file("root"), alexFP[7:15]) || strings.Count(e.host.file("root"), "cloudify:") != 1 {
		t.Fatalf("key installed without permission:\n%s", e.host.file("root"))
	}
	if st, _ := e.do(alexTok, "GET", "/ssh/servers", nil); st != http.StatusForbidden {
		t.Fatalf("server view without nodes.manage: %d", st)
	}
	users := store.NewCollection[auth.User](e.c.Store, "users")
	_ = users.Patch(u.ID, map[string]any{"grants": []authz.Grant{{Action: nodes.ActNodesSSH, Resource: "*"}}})
	e.m.reconcile()
	if !strings.Contains(e.host.file("root"), "cloudify:alex/mac") {
		t.Fatalf("granted key not installed:\n%s", e.host.file("root"))
	}
	// Disabling the user removes their key everywhere.
	_ = users.Patch(u.ID, map[string]any{"disabled": true})
	e.m.reconcile()
	if strings.Contains(e.host.file("root"), "cloudify:alex/") {
		t.Fatal("disabled user's key still installed")
	}

	// The server view shows the unknown key first with its last login.
	e.host.logins = "2026-12-03T14:03:15+0000 srv1 sshd-session[1]: Accepted publickey for root from 203.0.113.9 port 5 ssh2: ED25519 " + existingFP
	e.host.failures = "x sshd[1]: Failed password for root from 45.1.1.1 port 1 ssh2"
	e.m.lastFull = time.Time{}
	e.m.reconcile()
	st, out := e.do(e.owner, "GET", "/ssh/servers", nil)
	if st != 200 {
		t.Fatalf("servers %d %v", st, out)
	}
	keys := out["keys"].([]any)
	first := keys[0].(map[string]any)
	if first["fingerprint"] != existingFP || first["owner"] != nil || first["lastLogin"] == nil {
		t.Fatalf("unknown key first with login: %v", first)
	}
	srv := out["servers"].([]any)[0].(map[string]any)
	if srv["failed24h"].(float64) != 1 || !srv["sshd"].(map[string]any)["passwordLogin"].(bool) {
		t.Fatalf("server summary %v", srv)
	}

	// Remove the unknown key; managed keys can't be removed this way.
	if st, _ := e.do(e.owner, "POST", "/ssh/servers/remove", map[string]any{"fingerprint": myFP}); st != http.StatusConflict {
		t.Fatalf("removing a managed key: %d", st)
	}
	if st, out := e.do(e.owner, "POST", "/ssh/servers/remove", map[string]any{"fingerprint": existingFP}); st != 200 {
		t.Fatalf("remove %d %v", st, out)
	}
	e.m.reconcile()
	if strings.Contains(e.host.file("root"), existing) || !strings.Contains(e.host.file("root"), "cloudify:mathias/") {
		t.Fatalf("after removal:\n%s", e.host.file("root"))
	}
}

func TestLockoutGuards(t *testing.T) {
	only, onlyFP := newKey(t, "only-key")
	e := newEnv(t, only+"\n")
	e.host.pwOff = true
	e.m.reconcile()
	if st, out := e.do(e.owner, "POST", "/ssh/servers/remove", map[string]any{"fingerprint": onlyFP}); st != http.StatusConflict ||
		!strings.Contains(fmt.Sprint(out), "locked out") {
		t.Fatalf("removing the last root key: %d %v", st, out)
	}
	// Password login can be turned off: root has a key.
	if st, out := e.do(e.owner, "PUT", "/ssh/policy", map[string]any{"disablePasswordLogin": true}); st != 200 {
		t.Fatalf("policy %d %v", st, out)
	}
	e.m.reconcile()
	if !e.host.dropIn {
		t.Fatal("policy not applied")
	}

	e2 := newEnv(t, "")
	e2.m.reconcile()
	if st, _ := e2.do(e2.owner, "PUT", "/ssh/policy", map[string]any{"disablePasswordLogin": true}); st != http.StatusConflict {
		t.Fatalf("disabling password login with no keys anywhere: %d", st)
	}
}

func TestImportFromGitHubAndAdopt(t *testing.T) {
	k1, _ := newKey(t, "")
	k2, _ := newKey(t, "")
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/octo.keys" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, "%s\n%s\n", strings.TrimSpace(k1), strings.TrimSpace(k2))
	}))
	defer gh.Close()
	stray, strayFP := newKey(t, "someone@old-laptop")
	e := newEnv(t, stray+"\n")
	e.m.GitHubBase = gh.URL
	st, out := e.do(e.owner, "POST", "/ssh/keys/github", map[string]any{"username": "octo"})
	if st != 200 || len(out["added"].([]any)) != 2 {
		t.Fatalf("import %d %v", st, out)
	}
	if st, _ := e.do(e.owner, "POST", "/ssh/keys/github", map[string]any{"username": "nobody"}); st != http.StatusNotFound {
		t.Fatalf("unknown GitHub user: %d", st)
	}
	e.m.reconcile()
	// Adopting the stray key makes it the owner's managed key (no duplicate line).
	if st, out := e.do(e.owner, "POST", "/ssh/servers/adopt", map[string]any{"fingerprint": strayFP, "userId": e.ownID}); st != 200 {
		t.Fatalf("adopt %d %v", st, out)
	}
	e.m.reconcile()
	k, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(stray))
	if root := e.host.file("root"); strings.Count(root, authorizedLine(k)) != 1 || !strings.Contains(root, "cloudify:mathias/someone@old-laptop") {
		t.Fatalf("adopted:\n%s", root)
	}
	_, mine := e.do(e.owner, "GET", "/ssh/keys", nil)
	if len(mine["keys"].([]any)) != 3 || mine["serverLogin"] != true {
		t.Fatalf("my keys %v", mine)
	}
}
