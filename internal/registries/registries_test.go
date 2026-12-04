package registries

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/store"
)

func newMod(t *testing.T) *Module {
	st, err := store.OpenMemory(fmt.Sprintf("reg%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	k, _ := keyring.New(keyring.Generate())
	c := core.New(core.Config{NodeID: "n1"}, st, nil)
	c.Keys = k
	m := New()
	if err := m.Init(c); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestHosts(t *testing.T) {
	for in, want := range map[string]string{
		"https://GHCR.io/": "ghcr.io", "registry-1.docker.io": "docker.io", "index.docker.io": "docker.io",
		"registry.example.com:5000/v2": "registry.example.com:5000",
	} {
		if got := rt.RegistryHost(in); got != want {
			t.Errorf("RegistryHost(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"nginx": "docker.io", "user/app:1": "docker.io", "ghcr.io/o/app": "ghcr.io",
		"localhost/app": "localhost", "reg.local:5000/a/b": "reg.local:5000", "docker.io/library/redis": "docker.io",
	} {
		if got := rt.ImageHost(in); got != want {
			t.Errorf("ImageHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSealedAndLookup(t *testing.T) {
	m := newMod(t)
	if _, err := m.Set(Input{Host: "https://ghcr.io", Username: "me", Secret: "ghp_topsecret"}, "u"); err != nil {
		t.Fatal(err)
	}
	raw, _, _ := m.c.Store.GetRaw("registries", "ghcr.io")
	if len(raw) == 0 || strings.Contains(string(raw), "ghp_topsecret") {
		t.Fatalf("secret stored in plain text: %s", raw)
	}
	if u, p, err := m.Credentials("ghcr.io"); err != nil || u != "me" || p != "ghp_topsecret" {
		t.Fatalf("credentials = %q %q %v", u, p, err)
	}
	// Docker Hub aliases share one login; unknown hosts are anonymous.
	if _, err := m.Set(Input{Host: "docker.io", Username: "hub", Secret: "x"}, "u"); err != nil {
		t.Fatal(err)
	}
	if u, _, _ := m.Credentials("registry-1.docker.io"); u != "hub" {
		t.Fatalf("docker hub alias not matched: %q", u)
	}
	if u, _, _ := m.Credentials("quay.io"); u != "" {
		t.Fatalf("unexpected login for quay.io")
	}
	// Changing the username keeps the stored secret.
	if _, err := m.Set(Input{Host: "ghcr.io", Username: "other"}, "u"); err != nil {
		t.Fatal(err)
	}
	if u, p, _ := m.Credentials("ghcr.io"); u != "other" || p != "ghp_topsecret" {
		t.Fatalf("after rename: %q %q", u, p)
	}
	if _, err := m.Set(Input{Host: "new.example.com", Username: "a"}, "u"); err == nil {
		t.Fatal("a new login without a secret must be refused")
	}
	if _, err := m.Set(Input{Host: "bad host!", Username: "a", Secret: "b"}, "u"); err == nil {
		t.Fatal("bad host accepted")
	}
	// A plain-HTTP registry on a private network may have no login.
	if _, err := m.Set(Input{Host: "reg.lan:5000", Insecure: true}, "u"); err != nil {
		t.Fatal(err)
	}
	if !m.Insecure("reg.lan:5000") || m.Insecure("ghcr.io") {
		t.Fatal("insecure flag not kept per host")
	}
	if u, _, _ := m.Credentials("reg.lan:5000"); u != "" {
		t.Fatal("anonymous registry returned a login")
	}
	if _, err := m.Set(Input{Host: "reg.lan:5000", Username: "bot", Insecure: true}, "u"); err == nil {
		t.Fatal("adding a username without a secret must be refused")
	}
	if _, err := m.Set(Input{Host: "docker.io", Username: "hub", Insecure: true}, "u"); err == nil {
		t.Fatal("docker hub over plain HTTP accepted")
	}
}

// TestResolveWithLogin runs the resolver against a registry that wants a
// basic-auth login.
func TestResolveWithLogin(t *testing.T) {
	const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "bot" || p != "s3cret" {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/v2/team/app/manifests/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", digest)
		w.Header().Set("Content-Length", "2")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("{}"))
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	image := host + "/team/app:1.0"
	m := newMod(t)
	ctx := context.Background()

	res, err := m.Test(ctx, TestInput{Image: image})
	if err != nil || res.OK || res.Login != "anonymous" {
		t.Fatalf("anonymous should fail: %+v %v", res, err)
	}
	if _, err := m.Set(Input{Host: host, Username: "bot", Secret: "s3cret"}, "u"); err != nil {
		t.Fatal(err)
	}
	res, err = m.Test(ctx, TestInput{Image: image})
	if err != nil || !res.OK || res.Digest != digest || res.Login != "stored" {
		t.Fatalf("stored login: %+v %v", res, err)
	}
	res, _ = m.Test(ctx, TestInput{Image: image, Username: "bot", Secret: "wrong"})
	if res.OK || !strings.Contains(res.Message, "refused the login") {
		t.Fatalf("wrong secret: %+v", res)
	}
	// Retyping only the username reuses the stored secret.
	res, _ = m.Test(ctx, TestInput{Image: image, Username: "bot", Host: host})
	if !res.OK {
		t.Fatalf("stored secret reuse: %+v", res)
	}
}
