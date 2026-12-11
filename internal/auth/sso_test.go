package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/mathiassol/cloudify/internal/authz"
)

// fakeIdP is a minimal OpenID Connect provider: it signs in whoever the test
// says, checks PKCE, and can be told to misbehave.
type fakeIdP struct {
	srv       *httptest.Server
	key       *rsa.PrivateKey
	mu        sync.Mutex
	user      map[string]any // claims of the next sign-in
	codes     map[string]authReq
	badNonce  bool
	challenge string
}

type authReq struct{ nonce, challenge, redirect string }

func newFakeIdP(t *testing.T) *fakeIdP {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	f := &fakeIdP{key: key, codes: map[string]authReq{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/authorize",
			"token_endpoint": f.srv.URL + "/token", "jwks_uri": f.srv.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "cloudify" {
			http.Error(w, "bad request", 400)
			return
		}
		code := "code-" + q.Get("state")[:8]
		f.mu.Lock()
		f.codes[code] = authReq{nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri")}
		f.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		req, ok := f.codes[r.Form.Get("code")]
		delete(f.codes, r.Form.Get("code"))
		claims := map[string]any{}
		for k, v := range f.user {
			claims[k] = v
		}
		bad := f.badNonce
		f.mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		id, secret, _ := r.BasicAuth()
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != req.challenge || id != "cloudify" || secret != "s3cret" || r.Form.Get("redirect_uri") != req.redirect {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		claims["iss"], claims["aud"], claims["iat"], claims["exp"] = f.srv.URL, "cloudify", time.Now().Unix(), time.Now().Add(5*time.Minute).Unix()
		claims["nonce"] = req.nonce
		if bad {
			claims["nonce"] = "someone-else"
		}
		signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
		payload, _ := json.Marshal(claims)
		obj, _ := signer.Sign(payload)
		tok, _ := obj.CompactSerialize()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 300, "id_token": tok})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIdP) as(claims map[string]any) { f.mu.Lock(); f.user = claims; f.mu.Unlock() }

// browser follows redirects like a browser, keeping cookies.
func (e *env) browser() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

func get(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func me(t *testing.T, e *env, c *http.Client) (int, map[string]any) {
	t.Helper()
	resp, err := c.Get(e.srv.URL + "/api/v1/auth/me")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestSSOOpenIDConnect(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	idp := newFakeIdP(t)
	oc := e.tokenClient(owner)
	role := Role{ID: "devs", Name: "devs", Grants: []authz.Grant{{Action: "pods.view", Resource: "*"}}}
	_ = e.m.roles.Put(role.ID, role)
	// Everyone must have two factors here: SSO sign-ins rely on the provider's.
	if err := e.c.Store.Put(colSettings, "auth", map[string]any{"require2fa": true, "sessionHours": 24}); err != nil {
		t.Fatal(err)
	}

	cfg := map[string]any{"name": "Keycloak", "kind": "oidc", "issuer": idp.srv.URL, "clientId": "cloudify", "clientSecret": "s3cret",
		"autoCreate": true, "allowedGroups": []string{"devs", "ops"}, "roleMap": map[string][]string{"devs": {"devs"}}, "enabled": true}
	if st, out := oc.do("PUT", "/api/v1/auth/sso/providers/kc", cfg); st != 200 {
		t.Fatalf("save provider: %d %v", st, out)
	}
	if st, out := oc.do("GET", "/api/v1/auth/sso/providers", nil); st != 200 || strings.Contains(toJSON(out), "s3cret") || strings.Contains(toJSON(out), "secretSealed\":\"") {
		t.Fatalf("providers list leaks the secret: %v", out)
	}
	if st, out := e.client().do("GET", "/api/v1/auth/sso", nil); st != 200 || len(out["providers"].([]any)) != 1 {
		t.Fatalf("public list: %d %v", st, out)
	}

	// Alice is in "devs": an account is made, with the mapped role, and no
	// second factor is asked.
	idp.as(map[string]any{"sub": "alice-1", "email": "alice@example.com", "email_verified": true, "name": "Alice A", "preferred_username": "Alice", "groups": []string{"devs"}})
	b := e.browser()
	st, body := get(t, b, e.srv.URL+"/api/v1/auth/sso/kc/start?next=/pods")
	if st != 200 || !strings.Contains(body, `url=/pods`) {
		t.Fatalf("sign-in did not finish: %d %s", st, body)
	}
	st, out := me(t, e, b)
	if st != 200 || out["user"].(map[string]any)["username"] != "alice" || out["mustEnroll2fa"] == true {
		t.Fatalf("me after SSO: %d %v", st, out)
	}
	if !strings.Contains(toJSON(out["grants"]), "pods.view") {
		t.Fatalf("role from group missing: %v", out["grants"])
	}
	if st, _ := e.httpGetWith(b, "/api/v1/users"); st != 403 { // signed in, but only pods.view
		t.Fatalf("users list: %d", st)
	}

	// Leaving the group takes the role away at the next sign-in.
	idp.as(map[string]any{"sub": "alice-1", "email": "alice@example.com", "email_verified": true, "groups": []string{"ops"}})
	b2 := e.browser()
	get(t, b2, e.srv.URL+"/api/v1/auth/sso/kc/start")
	if _, out := me(t, e, b2); strings.Contains(toJSON(out["grants"]), "pods.view") {
		t.Fatalf("role kept after leaving the group: %v", out["grants"])
	}

	// Bob is in no allowed group.
	idp.as(map[string]any{"sub": "bob-1", "email": "bob@example.com", "email_verified": true, "groups": []string{"sales"}})
	if st, body := get(t, e.browser(), e.srv.URL+"/api/v1/auth/sso/kc/start"); st != 403 || !strings.Contains(body, "only members of") {
		t.Fatalf("bob let in: %d %s", st, body)
	}
	// A token for another sign-in (wrong nonce) is refused.
	idp.mu.Lock()
	idp.badNonce = true
	idp.mu.Unlock()
	idp.as(map[string]any{"sub": "alice-1", "groups": []string{"devs"}})
	if st, _ := get(t, e.browser(), e.srv.URL+"/api/v1/auth/sso/kc/start"); st != 401 {
		t.Fatalf("wrong nonce accepted: %d", st)
	}
	idp.mu.Lock()
	idp.badNonce = false
	idp.mu.Unlock()
	// A callback without this browser's sign-in cookie is refused.
	if st, _ := get(t, e.browser(), e.srv.URL+"/api/v1/auth/sso/kc/callback?code=x&state=y"); st != 400 {
		t.Fatalf("callback without state cookie: %d", st)
	}
	// Redirects stay on this site.
	for _, n := range []string{"//evil.example/x", "https://evil.example", "/\\evil"} {
		if safeNext(n) != "/" {
			t.Fatalf("next %q allowed", n)
		}
	}

	// Carol has a password account and links the provider to it; with
	// automatic accounts off, her provider sign-in then opens her account.
	cfg["autoCreate"], cfg["allowedGroups"] = false, []string{}
	cfg["clientSecret"] = ""
	if st, out := oc.do("PUT", "/api/v1/auth/sso/providers/kc", cfg); st != 200 {
		t.Fatalf("update provider (secret kept): %d %v", st, out)
	}
	carol, _ := e.m.CreateUser(CreateUserInput{Username: "carol", Password: "0123456789ab"})
	_ = e.c.Store.Put(colSettings, "auth", map[string]any{"require2fa": false, "sessionHours": 24})
	cb := e.client()
	if st, out := cb.do("POST", "/api/v1/auth/login", map[string]any{"username": "carol", "password": "0123456789ab"}); st != 200 {
		t.Fatalf("carol login: %d %v", st, out)
	}
	idp.as(map[string]any{"sub": "carol-9", "email": "carol@corp.example", "groups": []string{}})
	cb.h.CheckRedirect = nil
	if st, body := get(t, cb.h, e.srv.URL+"/api/v1/auth/sso/kc/start?link=1"); st != 200 || !strings.Contains(body, "/account?linked=kc") {
		t.Fatalf("link: %d %s", st, body)
	}
	if u := mustUser(t, e, carol.ID); u.SSO["kc"] != "carol-9" {
		t.Fatalf("not linked: %v", u.SSO)
	}
	b3 := e.browser()
	get(t, b3, e.srv.URL+"/api/v1/auth/sso/kc/start")
	if _, out := me(t, e, b3); out["user"].(map[string]any)["username"] != "carol" {
		t.Fatalf("linked sign-in: %v", out)
	}
	// Unknown people are not let in without automatic accounts.
	idp.as(map[string]any{"sub": "dave", "groups": []string{}})
	if st, body := get(t, e.browser(), e.srv.URL+"/api/v1/auth/sso/kc/start"); st != 403 || !strings.Contains(body, "no Cloudify account is linked") {
		t.Fatalf("dave: %d %s", st, body)
	}
	// Alice's account has no password: she cannot drop her only sign-in.
	alice, _ := e.m.userByName("alice")
	ac := e.client()
	ac.h = b
	if st, _ := ac.do("DELETE", "/api/v1/auth/sso/links/kc", nil); st != 400 {
		t.Fatalf("only sign-in removed: %d (%s)", st, alice.ID)
	}

	// Saving the provider unchanged keeps the links.
	if st, out := oc.do("PUT", "/api/v1/auth/sso/providers/kc", cfg); st != 200 {
		t.Fatalf("save again: %d %v", st, out)
	}
	if u := mustUser(t, e, carol.ID); u.SSO["kc"] != "carol-9" {
		t.Fatalf("link lost on an unchanged save: %v", u.SSO)
	}
	// Pointing the provider at another identity service drops every link:
	// that service saying "carol-9" must not open Carol's account.
	evil := newFakeIdP(t)
	cfg["issuer"] = evil.srv.URL
	if st, out := oc.do("PUT", "/api/v1/auth/sso/providers/kc", cfg); st != 200 {
		t.Fatalf("change issuer: %d %v", st, out)
	}
	if u := mustUser(t, e, carol.ID); len(u.SSO) != 0 {
		t.Fatalf("link kept after the issuer changed: %v", u.SSO)
	}
	if u := mustUser(t, e, alice.ID); len(u.SSO) != 0 {
		t.Fatalf("alice's link kept after the issuer changed: %v", u.SSO)
	}
	evil.as(map[string]any{"sub": "carol-9", "groups": []string{}})
	if st, body := get(t, e.browser(), e.srv.URL+"/api/v1/auth/sso/kc/start"); st != 403 || !strings.Contains(body, "no Cloudify account is linked") {
		t.Fatalf("replayed subject let in: %d %s", st, body)
	}
}

func TestSafeNext(t *testing.T) {
	for _, n := range []string{"//evil.example/x", "https://evil.example", "/\\evil", "/\t/evil.example", "/\n/evil.example",
		"/\r/evil.example", "/x\\y", "", "evil", "/\x00", "javascript:alert(1)"} {
		if got := safeNext(n); got != "/" {
			t.Errorf("safeNext(%q) = %q", n, got)
		}
	}
	for _, n := range []string{"/", "/pods", "/pods/web?tab=logs", "/account?linked=kc#x"} {
		if got := safeNext(n); got != n {
			t.Errorf("safeNext(%q) = %q", n, got)
		}
	}
}

func (e *env) httpGetWith(c *http.Client, path string) (int, string) {
	resp, err := c.Get(e.srv.URL + path)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestSSOGitHub(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	gh := http.NewServeMux()
	var srv *httptest.Server
	gh.HandleFunc("/login/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=gh&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	gh.HandleFunc("/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"gho_x","token_type":"bearer"}`))
	})
	reply := func(path, body string) {
		gh.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer gho_x" {
				http.Error(w, "no", 401)
				return
			}
			_, _ = w.Write([]byte(body))
		})
	}
	reply("/api/v3/user", `{"id":4242,"login":"Octo-Cat","name":"Octo"}`)
	reply("/api/v3/user/emails", `[{"email":"octo@corp.example","primary":true,"verified":true}]`)
	reply("/api/v3/user/orgs", `[{"login":"corp"}]`)
	reply("/api/v3/user/teams", `[{"slug":"platform","organization":{"login":"corp"}}]`)
	srv = httptest.NewServer(gh)
	defer srv.Close()
	_ = e.m.roles.Put("plat", Role{ID: "plat", Name: "platform", Grants: []authz.Grant{{Action: "nodes.view", Resource: "*"}}})
	oc := e.tokenClient(owner)
	if st, out := oc.do("PUT", "/api/v1/auth/sso/providers/github", map[string]any{"name": "GitHub", "kind": "github", "issuer": srv.URL,
		"clientId": "cloudify", "clientSecret": "s3cret", "autoCreate": true, "allowedDomains": []string{"corp.example"},
		"allowedGroups": []string{"corp/platform"}, "roleMap": map[string][]string{"corp/platform": {"plat"}}, "enabled": true}); st != 200 {
		t.Fatalf("save: %d %v", st, out)
	}
	b := e.browser()
	if st, body := get(t, b, e.srv.URL+"/api/v1/auth/sso/github/start"); st != 200 {
		t.Fatalf("github sign-in: %d %s", st, body)
	}
	_, out := me(t, e, b)
	if out["user"].(map[string]any)["username"] != "octo-cat" || !strings.Contains(toJSON(out["grants"]), "nodes.view") {
		t.Fatalf("github account: %v", out)
	}
}

func TestSSORestrictedPaths(t *testing.T) {
	for path, want := range map[string]bool{
		"/api/v1/auth/sso/kc/start": true, "/api/v1/auth/sso/kc/callback": true,
		"/api/v1/auth/sso/providers/kc": false, "/api/v1/auth/sso/providers": false, "/api/v1/auth/sso/links/kc": false,
	} {
		if allowedRestricted(path) != want {
			t.Errorf("allowedRestricted(%s) != %v", path, want)
		}
	}
}
