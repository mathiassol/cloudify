package auth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/store"
)

type env struct {
	t   *testing.T
	m   *Module
	srv *httptest.Server
	c   *core.Core
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.OpenMemory(fmt.Sprintf("auth%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	k, _ := keyring.New(keyring.Generate())
	c := core.New(core.Config{NodeID: "n1", Dev: true}, st, nil)
	c.Keys = k
	m := New()
	c.Register(m)
	if err := c.Init(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(c.Handler())
	t.Cleanup(srv.Close)
	return &env{t: t, m: m, srv: srv, c: c}
}

type client struct {
	e     *env
	h     *http.Client
	token string
}

func (e *env) client() *client {
	jar, _ := cookiejar.New(nil)
	return &client{e: e, h: &http.Client{Jar: jar}}
}

func (c *client) do(method, path string, body any) (int, map[string]any) {
	c.e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.e.srv.URL+path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(CSRFHeader, "1")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.h.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *env) owner() *User {
	u, err := e.m.CreateUser(CreateUserInput{Username: "Owner", Password: "correct horse battery", Owner: true})
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

func errCode(out map[string]any) string {
	if e, ok := out["error"].(map[string]any); ok {
		return fmt.Sprint(e["code"])
	}
	return ""
}

func TestPasswordHashVerify(t *testing.T) {
	h := HashPassword("s3cret-password")
	if !CheckPassword(h, "s3cret-password") || CheckPassword(h, "wrong") || CheckPassword("garbage", "x") {
		t.Fatal("hash/verify broken")
	}
}

// enrollTOTP walks the owner through TOTP enrolment and returns the secret.
func enrollTOTP(t *testing.T, c *client) string {
	st, out := c.do("POST", "/api/v1/auth/totp/setup", nil)
	if st != 200 {
		t.Fatalf("setup %d %v", st, out)
	}
	secret := out["secret"].(string)
	code, _ := totp.GenerateCodeCustom(secret, time.Now(), totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	st, out = c.do("POST", "/api/v1/auth/totp/confirm", map[string]any{"code": code})
	if st != 200 || len(out["recoveryCodes"].([]any)) != 10 {
		t.Fatalf("confirm %d %v", st, out)
	}
	return secret
}

func TestOwnerMustEnroll2FA(t *testing.T) {
	e := newEnv(t)
	e.owner()
	c := e.client()
	st, out := c.do("POST", "/api/v1/auth/login", map[string]any{"username": "owner", "password": "correct horse battery"})
	if st != 200 || out["status"] != "ok" || out["mustEnroll2fa"] != true {
		t.Fatalf("login %d %v", st, out)
	}
	st, out = c.do("GET", "/api/v1/users", nil)
	if st != 403 || errCode(out) != "enroll_2fa_required" {
		t.Fatalf("restricted access allowed: %d %v", st, out)
	}
	if st, _ := c.do("GET", "/api/v1/auth/me", nil); st != 200 {
		t.Fatalf("me blocked: %d", st)
	}
	enrollTOTP(t, c)
	if st, out := c.do("GET", "/api/v1/users", nil); st != 200 {
		t.Fatalf("after enrol %d %v", st, out)
	}
}

func TestLoginFlowWith2FA(t *testing.T) {
	e := newEnv(t)
	e.owner()
	c := e.client()
	c.do("POST", "/api/v1/auth/login", map[string]any{"username": "owner", "password": "correct horse battery"})
	secret := enrollTOTP(t, c)
	c.do("POST", "/api/v1/auth/logout", nil)
	if st, _ := c.do("GET", "/api/v1/auth/me", nil); st != 401 {
		t.Fatalf("logout did not end session: %d", st)
	}
	c2 := e.client()
	st, out := c2.do("POST", "/api/v1/auth/login", map[string]any{"username": "owner", "password": "correct horse battery"})
	if st != 200 || out["status"] != "mfa" {
		t.Fatalf("expected mfa: %d %v", st, out)
	}
	ticket := out["ticket"].(string)
	if st, _ := c2.do("POST", "/api/v1/auth/login/mfa", map[string]any{"ticket": ticket, "method": "totp", "code": "000000"}); st != 401 {
		t.Fatalf("bad code accepted: %d", st)
	}
	// The enrolment code's step is consumed; use the next step to avoid replay rejection.
	code, _ := totp.GenerateCodeCustom(secret, time.Now().Add(30*time.Second), totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	st, out = c2.do("POST", "/api/v1/auth/login/mfa", map[string]any{"ticket": ticket, "method": "totp", "code": code})
	if st != 200 || out["status"] != "ok" {
		t.Fatalf("mfa login %d %v", st, out)
	}
	// Replay of the same code fails.
	st, _ = c2.do("POST", "/api/v1/auth/login/mfa", map[string]any{"ticket": ticket, "method": "totp", "code": code})
	if st != 401 {
		t.Fatalf("replay accepted: %d", st)
	}
	if st, _ := c2.do("GET", "/api/v1/users", nil); st != 200 {
		t.Fatalf("session not working: %d", st)
	}
}

func TestCSRFHeaderRequired(t *testing.T) {
	e := newEnv(t)
	e.m.CreateUser(CreateUserInput{Username: "bob", Password: "0123456789ab"})
	c := e.client()
	c.do("POST", "/api/v1/auth/login", map[string]any{"username": "bob", "password": "0123456789ab"})
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/auth/logout", nil)
	resp, _ := c.h.Do(req)
	if resp.StatusCode != 403 {
		t.Fatalf("missing CSRF header accepted: %d", resp.StatusCode)
	}
}

func TestRoleGrantsMerge(t *testing.T) {
	e := newEnv(t)
	role := Role{ID: "r1", Name: "viewer", Grants: []authz.Grant{{Action: "pods.view", Resource: "*"}}}
	e.m.roles.Put("r1", role)
	u, _ := e.m.CreateUser(CreateUserInput{Username: "amy", Password: "0123456789ab", Roles: []string{"r1"},
		Grants: []authz.Grant{{Action: "pods.files.write", Resource: "pod:mc"}}})
	p := e.m.principalFor(u)
	if !p.Can("pods.view", "pod:x") || !p.Can("pods.files.write", "pod:mc") || p.Can("pods.files.write", "pod:x") || p.Can("users.manage", "*") {
		t.Fatalf("grants wrong: %+v", p.Grants)
	}
}

func TestDelegationPreventsEscalation(t *testing.T) {
	e := newEnv(t)
	e.m.CreateUser(CreateUserInput{Username: "mgr", Password: "0123456789ab", Grants: []authz.Grant{{Action: "users.manage", Resource: "*"}, {Action: "pods.view", Resource: "*"}}})
	c := e.client()
	c.do("POST", "/api/v1/auth/login", map[string]any{"username": "mgr", "password": "0123456789ab"})
	st, _ := c.do("POST", "/api/v1/users", map[string]any{"username": "evil", "password": "0123456789ab", "grants": []map[string]string{{"action": "*", "resource": "*"}}})
	if st != 403 {
		t.Fatalf("escalation allowed: %d", st)
	}
	st, out := c.do("POST", "/api/v1/users", map[string]any{"username": "ok", "password": "0123456789ab", "grants": []map[string]string{{"action": "pods.view", "resource": "pod:mc"}}})
	if st != 201 {
		t.Fatalf("legit create failed: %d %v", st, out)
	}
}

func TestInviteSingleUse(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	// Owner has 2FA requirement; create invite via API with an owner PAT to skip enrolment.
	_, tok, _ := e.m.CreatePAT(owner.ID, "test", 0, nil)
	oc := e.client()
	oc.token = tok
	st, out := oc.do("POST", "/api/v1/invites", map[string]any{"note": "friend"})
	if st != 201 {
		t.Fatalf("invite create %d %v", st, out)
	}
	token := out["token"].(string)
	if !strings.HasPrefix(token, InvitePrefix) {
		t.Fatalf("token prefix: %s", token)
	}
	f := e.client()
	if st, _ := f.do("GET", "/api/v1/invites/accept/"+token, nil); st != 200 {
		t.Fatalf("invite info %d", st)
	}
	st, out = f.do("POST", "/api/v1/invites/accept/"+token, map[string]any{"username": "friend", "password": "0123456789ab"})
	if st != 200 || out["status"] != "ok" {
		t.Fatalf("accept %d %v", st, out)
	}
	// Friend starts with zero grants.
	st, out = f.do("GET", "/api/v1/auth/me", nil)
	if st != 200 || len(out["grants"].([]any)) != 0 {
		t.Fatalf("friend grants: %v", out)
	}
	if st, _ := f.do("GET", "/api/v1/users", nil); st != 403 {
		t.Fatalf("friend can list users: %d", st)
	}
	g := e.client()
	if st, _ := g.do("POST", "/api/v1/invites/accept/"+token, map[string]any{"username": "second", "password": "0123456789ab"}); st != 410 {
		t.Fatalf("invite reused: %d", st)
	}
}

func TestPATAuth(t *testing.T) {
	e := newEnv(t)
	u, _ := e.m.CreateUser(CreateUserInput{Username: "cli", Password: "0123456789ab", Grants: []authz.Grant{{Action: "users.view", Resource: "*"}}})
	_, tok, _ := e.m.CreatePAT(u.ID, "laptop", 0, nil)
	c := e.client()
	c.token = tok
	if st, _ := c.do("GET", "/api/v1/users", nil); st != 200 {
		t.Fatalf("pat rejected: %d", st)
	}
	c.token = tok[:len(tok)-2] + "xx"
	if st, _ := c.do("GET", "/api/v1/users", nil); st != 401 {
		t.Fatalf("tampered pat accepted: %d", st)
	}
	c.token = tok
	st, out := c.do("GET", "/api/v1/tokens", nil)
	id := out["tokens"].([]any)[0].(map[string]any)["id"].(string)
	if st, _ := c.do("DELETE", "/api/v1/tokens/"+id, nil); st != 200 {
		t.Fatalf("revoke %d", st)
	}
	if st, _ = c.do("GET", "/api/v1/users", nil); st != 401 {
		t.Fatalf("revoked pat accepted: %d", st)
	}
}

func TestDeviceFlow(t *testing.T) {
	e := newEnv(t)
	e.m.CreateUser(CreateUserInput{Username: "dev", Password: "0123456789ab"})
	cli := e.client()
	st, out := cli.do("POST", "/api/v1/auth/device/start", map[string]any{"clientName": "laptop"})
	if st != 200 {
		t.Fatalf("start %d %v", st, out)
	}
	dc, uc := out["deviceCode"].(string), out["userCode"].(string)
	if st, out := cli.do("POST", "/api/v1/auth/device/poll", map[string]any{"deviceCode": dc}); st != 400 || errCode(out) != "authorization_pending" {
		t.Fatalf("poll pending %d %v", st, out)
	}
	browser := e.client()
	browser.do("POST", "/api/v1/auth/login", map[string]any{"username": "dev", "password": "0123456789ab"})
	if st, out := browser.do("POST", "/api/v1/auth/device/"+uc+"/approve", nil); st != 200 {
		t.Fatalf("approve %d %v", st, out)
	}
	st, out = cli.do("POST", "/api/v1/auth/device/poll", map[string]any{"deviceCode": dc})
	if st != 200 || !strings.HasPrefix(out["token"].(string), PATPrefix) {
		t.Fatalf("poll approved %d %v", st, out)
	}
	cli.token = out["token"].(string)
	if st, out := cli.do("GET", "/api/v1/auth/me", nil); st != 200 || out["viaToken"] != true {
		t.Fatalf("device token unusable %d %v", st, out)
	}
	if st, _ := e.client().do("POST", "/api/v1/auth/device/poll", map[string]any{"deviceCode": dc}); st != 410 {
		t.Fatalf("token issued twice: %d", st)
	}
}

func TestLoginThrottle(t *testing.T) {
	e := newEnv(t)
	e.m.CreateUser(CreateUserInput{Username: "tt", Password: "0123456789ab"})
	c := e.client()
	for i := 0; i < 5; i++ {
		c.do("POST", "/api/v1/auth/login", map[string]any{"username": "tt", "password": "nope-nope-nope"})
	}
	st, _ := c.do("POST", "/api/v1/auth/login", map[string]any{"username": "tt", "password": "0123456789ab"})
	if st != 429 {
		t.Fatalf("expected throttle, got %d", st)
	}
}

// Guessing one account's password from many addresses is limited too, and
// a CF-Connecting-IP header from a client does not give a new address.
func TestLoginThrottlePerAccount(t *testing.T) {
	e := newEnv(t)
	e.m.CreateUser(CreateUserInput{Username: "uu", Password: "0123456789ab"})
	try := func(ip, pw string) int {
		req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/auth/login", strings.NewReader(`{"username":"uu","password":"`+pw+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("CF-Connecting-IP", ip)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// The test server is on loopback, so the header counts there: each
	// address gets its own per-address limit, the account's limit still hits.
	for i := 0; i < 20; i++ {
		if st := try(fmt.Sprintf("198.51.100.%d", i), "wrong-password"); st != 401 {
			t.Fatalf("attempt %d: %d", i, st)
		}
	}
	if st := try("198.51.100.200", "0123456789ab"); st != 429 {
		t.Fatalf("per-account limit: %d", st)
	}
	// From elsewhere than this machine, the header is ignored.
	r := httptest.NewRequest("POST", "/", nil)
	r.RemoteAddr = "203.0.113.5:1234"
	r.Header.Set("CF-Connecting-IP", "1.1.1.1")
	if ip := clientIP(r); ip != "203.0.113.5" {
		t.Fatalf("spoofed address believed: %s", ip)
	}
}

func TestSessionRevocationAcrossNodes(t *testing.T) {
	// A session minted on node A is accepted on node B within the grace window
	// before replication, and rejected on B once the revocation replicates.
	a := newEnv(t)
	b := newEnv(t)
	b.c.Keys = a.c.Keys
	b.m.keys = a.c.Keys
	u, _ := a.m.CreateUser(CreateUserInput{Username: "xavier", Password: "0123456789ab"})
	sync := func(dst, src *env) {
		vv, _ := dst.c.Store.VersionVector()
		ch, _ := src.c.Store.ChangesSince(vv, 0)
		dst.c.Store.Apply(ch)
	}
	sync(b, a) // user exists on b
	ca := a.client()
	ca.do("POST", "/api/v1/auth/login", map[string]any{"username": "xavier", "password": "0123456789ab"})
	cookie := ca.h.Jar.Cookies(mustURL(a.srv.URL))[0]
	cb := b.client()
	cb.h.Jar.SetCookies(mustURL(b.srv.URL), []*http.Cookie{cookie})
	if st, _ := cb.do("GET", "/api/v1/auth/me", nil); st != 200 {
		t.Fatalf("grace acceptance failed: %d", st)
	}
	ca.do("POST", "/api/v1/auth/logout", nil)
	sync(b, a)
	if st, _ := cb.do("GET", "/api/v1/auth/me", nil); st != 401 {
		t.Fatalf("revoked session accepted on other node: %d", st)
	}
	_ = u
}

func TestUsernameConflictResolution(t *testing.T) {
	a := newEnv(t)
	b := newEnv(t)
	ua, _ := a.m.CreateUser(CreateUserInput{Username: "alex", Password: "0123456789ab"})
	ub, _ := b.m.CreateUser(CreateUserInput{Username: "alex", Password: "0123456789ab"})
	sync := func(dst, src *env) {
		vv, _ := dst.c.Store.VersionVector()
		ch, _ := src.c.Store.ChangesSince(vv, 0)
		dst.c.Store.Apply(ch)
	}
	sync(a, b)
	sync(b, a)
	a.m.ResolveUsernameConflicts()
	b.m.ResolveUsernameConflicts()
	sync(a, b)
	sync(b, a)
	la, _ := a.m.users.List()
	lb, _ := b.m.users.List()
	names := func(l []User) string {
		s := ""
		for _, u := range l {
			s += u.ID + ":" + u.Username + " "
		}
		return s
	}
	if names(la) != names(lb) {
		t.Fatalf("diverged: %s | %s", names(la), names(lb))
	}
	count := 0
	for _, u := range la {
		if u.Username == "alex" {
			count++
		}
	}
	if count != 1 || len(la) != 2 {
		t.Fatalf("expected exactly one alex: %s", names(la))
	}
	_, _ = ua, ub
}

// An access token, even a restricted one, must not add or change the ways
// its user signs in: a passkey added with it would give full sign-ins.
func TestTokensCannotChangeSignIn(t *testing.T) {
	e := newEnv(t)
	u, _ := e.m.CreateUser(CreateUserInput{Username: "tok", Password: "0123456789ab", Grants: []authz.Grant{{Action: "users.manage", Resource: "*"}}})
	_, tok, _ := e.m.CreatePAT(u.ID, "narrow", 0, []authz.Grant{{Action: "pods.view", Resource: "pod:web"}})
	c := e.client()
	c.token = tok
	for _, path := range []string{"/api/v1/auth/passkeys/register/begin", "/api/v1/auth/passkeys/register/finish", "/api/v1/auth/totp/setup",
		"/api/v1/auth/totp/confirm", "/api/v1/auth/totp/disable", "/api/v1/auth/recovery/regenerate", "/api/v1/auth/password"} {
		if st, out := c.do("POST", path, map[string]any{}); st != 403 || errCode(out) != "session_required" {
			t.Errorf("POST %s with a token: %d %v", path, st, out)
		}
	}
	for _, path := range []string{"/api/v1/auth/passkeys/x", "/api/v1/auth/sso/links/kc"} {
		if st, out := c.do("DELETE", path, nil); st != 403 || errCode(out) != "session_required" {
			t.Errorf("DELETE %s with a token: %d %v", path, st, out)
		}
	}
	// The same user in a browser session can.
	b := e.client()
	if st, out := b.do("POST", "/api/v1/auth/login", map[string]any{"username": "tok", "password": "0123456789ab"}); st != 200 {
		t.Fatalf("login: %d %v", st, out)
	}
	enrollTOTP(t, b)
}

// users.manage must not take over or lock out an account that holds more.
func TestUsersManageCannotTakeOverMorePrivileged(t *testing.T) {
	e := newEnv(t)
	_ = e.m.roles.Put("admins", Role{ID: "admins", Name: "admins", Grants: []authz.Grant{{Action: "*", Resource: "*"}}})
	admin, _ := e.m.CreateUser(CreateUserInput{Username: "admin", Password: "0123456789ab", Roles: []string{"admins"}})
	peer, _ := e.m.CreateUser(CreateUserInput{Username: "peer", Password: "0123456789ab", Grants: []authz.Grant{{Action: "pods.view", Resource: "*"}}})
	e.m.CreateUser(CreateUserInput{Username: "mgr", Password: "0123456789ab", Grants: []authz.Grant{{Action: "users.manage", Resource: "*"}, {Action: "pods.view", Resource: "*"}}})
	c := e.client()
	if st, out := c.do("POST", "/api/v1/auth/login", map[string]any{"username": "mgr", "password": "0123456789ab"}); st != 200 {
		t.Fatalf("login: %d %v", st, out)
	}
	for _, x := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/users/" + admin.ID + "/password", map[string]any{"password": "taken-over-now"}},
		{"POST", "/api/v1/users/" + admin.ID + "/reset-2fa", nil},
		{"PATCH", "/api/v1/users/" + admin.ID, map[string]any{"disabled": true}},
		{"DELETE", "/api/v1/users/" + admin.ID, nil},
	} {
		if st, out := c.do(x.method, x.path, x.body); st != 403 {
			t.Errorf("%s %s: %d %v", x.method, x.path, st, out)
		}
	}
	if u := mustUser(t, e, admin.ID); u.Disabled || !CheckPassword(u.PasswordHash, "0123456789ab") {
		t.Fatal("admin account changed")
	}
	// Someone who holds no more than the manager stays manageable.
	if st, out := c.do("POST", "/api/v1/users/"+peer.ID+"/password", map[string]any{"password": "a-new-password"}); st != 200 {
		t.Fatalf("peer password: %d %v", st, out)
	}
	if st, out := c.do("PATCH", "/api/v1/users/"+peer.ID, map[string]any{"disabled": true}); st != 200 {
		t.Fatalf("peer disable: %d %v", st, out)
	}
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}
