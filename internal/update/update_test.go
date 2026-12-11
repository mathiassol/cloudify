package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func testKey(t *testing.T) (pub, priv string) {
	p, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(p), base64.StdEncoding.EncodeToString(k)
}

func manifestFor(version string, assets map[string][]byte) []byte {
	m := Manifest{Schema: 1, Version: version, Channel: "stable", PublishedAt: time.Now().UTC(), Priority: PriorityNormal,
		Summary: "test", Impact: Impact{Pods: PodsNone}, Assets: map[string]Asset{}}
	for name, b := range assets {
		h := sha256.Sum256(b)
		m.Assets[name] = Asset{SHA256: hex.EncodeToString(h[:]), Size: int64(len(b))}
	}
	out, _ := json.Marshal(m)
	return out
}

func TestSignVerify(t *testing.T) {
	pub, priv := testKey(t)
	data := manifestFor("1.2.3", map[string][]byte{"x": []byte("bin")})
	sig, err := Sign(data, priv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseSigned(data, sig, pub); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if _, err := ParseSigned(data, sig); err == nil {
		t.Fatal("signature from untrusted key accepted")
	}
	tampered := append([]byte{}, data...)
	tampered[len(tampered)-3] ^= 1
	if _, err := ParseSigned(tampered, sig, pub); err == nil {
		t.Fatal("tampered manifest accepted")
	}
}

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.2.3", "1.2.4", -1}, {"v1.10.0", "1.9.9", 1}, {"1.0.0", "1.0.0-beta.1", 1},
		{"1.0.0-beta.2", "1.0.0-beta.1", 1}, {"dev", "0.0.1", -1}, {"2.0.0", "v2.0.0", 0},
	}
	for _, c := range cases {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%s,%s)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}

func testLayout(t *testing.T) Layout {
	if runtime.GOOS == "windows" {
		t.Skip("symlink layout is Linux-only")
	}
	d := t.TempDir()
	return Layout{Root: filepath.Join(d, "versions"), State: filepath.Join(d, "update"), Link: filepath.Join(d, "bin", "cloudifyd"), CLILink: filepath.Join(d, "bin", "cloudify")}
}

func TestLayoutSwitchAndPrune(t *testing.T) {
	l := testLayout(t)
	exe := filepath.Join(t.TempDir(), "cloudifyd")
	os.WriteFile(exe, []byte("v1"), 0o755)
	if err := l.Adopt("1.0.0", exe); err != nil {
		t.Fatal(err)
	}
	if l.Current() != "1.0.0" {
		t.Fatalf("current %q", l.Current())
	}
	for _, v := range []string{"1.1.0", "1.2.0", "1.3.0", "1.4.0"} {
		os.MkdirAll(l.Dir(v), 0o755)
		os.WriteFile(l.Binary(v), []byte(v), 0o755)
	}
	if err := l.Switch("1.4.0"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(l.Link); string(b) != "1.4.0" || l.Current() != "1.4.0" {
		t.Fatalf("switch: %q %q", b, l.Current())
	}
	if err := l.Switch("9.9.9"); err == nil {
		t.Fatal("switch to missing version allowed")
	}
	l.Prune(2, "1.4.0", "1.0.0")
	got := l.Installed()
	if len(got) != 4 || got[0] != "1.4.0" { // 1.4.0(keep) 1.3.0 1.2.0 1.0.0(keep)
		t.Fatalf("prune kept %v", got)
	}
}

func TestDownloadVerifies(t *testing.T) {
	body := []byte("the real binary")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			w.Write([]byte("evil binary!!!!"))
			return
		}
		w.Write(body)
	}))
	defer srv.Close()
	var m Manifest
	json.Unmarshal(manifestFor("1.0.0", map[string][]byte{"cloudifyd-linux-amd64": body}), &m)
	dst := filepath.Join(t.TempDir(), "cloudifyd")
	rel := Release{Manifest: &m, URLs: map[string]string{"cloudifyd-linux-amd64": srv.URL + "/good"}}
	if err := Download(context.Background(), rel, "cloudifyd-linux-amd64", dst); err != nil {
		t.Fatal(err)
	}
	rel.URLs["cloudifyd-linux-amd64"] = srv.URL + "/bad"
	if err := Download(context.Background(), rel, "cloudifyd-linux-amd64", dst+"2"); err == nil {
		t.Fatal("tampered download accepted")
	}
	if _, err := os.Stat(dst + "2"); err == nil {
		t.Fatal("tampered file left on disk")
	}
}

func TestStaticSourceSkipsUnsigned(t *testing.T) {
	pub, priv := testKey(t)
	good := manifestFor("1.1.0", map[string][]byte{"a": []byte("x")})
	sig, _ := Sign(good, priv)
	bad := manifestFor("1.2.0", map[string][]byte{"a": []byte("y")})
	mux := http.NewServeMux()
	mux.HandleFunc("/index.json", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"releases":["1.1.0","1.2.0"]}`)) })
	mux.HandleFunc("/1.1.0/manifest.json", func(w http.ResponseWriter, r *http.Request) { w.Write(good) })
	mux.HandleFunc("/1.1.0/manifest.json.sig", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(sig)) })
	mux.HandleFunc("/1.2.0/manifest.json", func(w http.ResponseWriter, r *http.Request) { w.Write(bad) })
	mux.HandleFunc("/1.2.0/manifest.json.sig", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(sig)) }) // wrong sig
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rs, err := (&StaticSource{Base: srv.URL, ExtraKeys: []string{pub}}).Releases(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 1 || rs[0].Manifest.Version != "1.1.0" {
		t.Fatalf("expected only the signed release, got %d", len(rs))
	}
}

func TestJournalRoundtrip(t *testing.T) {
	l := Layout{State: t.TempDir()}
	if l.LoadJournal() != nil {
		t.Fatal("phantom journal")
	}
	j := &Journal{Phase: PhaseProbation, From: "1.0.0", To: "1.1.0", Deadline: time.Now().Add(time.Minute), Baseline: Baseline{RunningPods: []string{"mc"}}}
	if err := l.SaveJournal(j); err != nil {
		t.Fatal(err)
	}
	got := l.LoadJournal()
	if got == nil || got.To != "1.1.0" || len(got.Baseline.RunningPods) != 1 {
		t.Fatalf("%+v", got)
	}
}

// TestGitHubRateLimited: when the API refuses (60 requests an hour per
// address), the latest release still comes from its downloads, and a given
// version can be fetched directly.
func TestGitHubRateLimited(t *testing.T) {
	pub, priv := testKey(t)
	files := map[string][]byte{}
	for _, v := range []string{"1.2.3", "1.2.4"} {
		data := manifestFor(v, map[string][]byte{"cloudifyd-linux-amd64": []byte("bin " + v)})
		sig, _ := Sign(data, priv)
		files["/o/r/releases/download/v"+v+"/manifest.json"] = data
		files["/o/r/releases/download/v"+v+"/manifest.json.sig"] = []byte(sig)
	}
	files["/o/r/releases/latest/download/manifest.json"] = files["/o/r/releases/download/v1.2.4/manifest.json"]
	files["/o/r/releases/latest/download/manifest.json.sig"] = files["/o/r/releases/download/v1.2.4/manifest.json.sig"]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/o/r/releases" {
			http.Error(w, "rate limited", http.StatusForbidden)
			return
		}
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	githubAPI, githubWeb = srv.URL, srv.URL
	defer func() { githubAPI, githubWeb = "https://api.github.com", "https://github.com" }()

	g := &GitHubSource{Repo: "o/r", ExtraKeys: []string{pub}}
	rels, err := g.Releases(context.Background())
	if err != nil || len(rels) != 1 || rels[0].Manifest.Version != "1.2.4" {
		t.Fatalf("latest by download: %v %+v", err, rels)
	}
	if u := rels[0].URLs["cloudifyd-linux-amd64"]; u != srv.URL+"/o/r/releases/download/v1.2.4/cloudifyd-linux-amd64" {
		t.Fatalf("asset url %q", u)
	}
	r, err := g.Release(context.Background(), "1.2.3")
	if err != nil || r.Manifest.Version != "1.2.3" {
		t.Fatalf("one version: %v", err)
	}
	if _, err := (&GitHubSource{Repo: "o/r"}).Release(context.Background(), "1.2.3"); err == nil {
		t.Fatal("a manifest signed by an untrusted key was accepted")
	}
}
