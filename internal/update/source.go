package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultRepo hosts official releases.
const DefaultRepo = "mathiassol/cloudify"

// Release is a verified release and where to fetch its files.
type Release struct {
	Manifest   *Manifest         `json:"manifest"`
	Prerelease bool              `json:"prerelease"`
	URLs       map[string]string `json:"-"`
	// Raw and Sig are the exact signed manifest bytes and signature.
	Raw     []byte `json:"-"`
	Sig     string `json:"-"`
	PageURL string `json:"pageUrl,omitempty"`
}

// Source lists releases.
type Source interface {
	// Releases returns verified releases, newest first.
	Releases(ctx context.Context) ([]Release, error)
}

var httpClient = &http.Client{Timeout: 60 * time.Second}

func get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "cloudify-updater")
	req.Header.Set("Accept", "application/vnd.github+json, application/json, */*")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

// GitHub addresses (variables for tests).
var (
	githubAPI = "https://api.github.com"
	githubWeb = "https://github.com"
)

// GitHubSource reads GitHub releases of a repository.
type GitHubSource struct {
	Repo      string
	ExtraKeys []string

	mu    sync.Mutex
	cache map[string]*cached // tag -> verified manifest
}

type ghRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	HTMLURL    string `json:"html_url"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func (g *GitHubSource) Releases(ctx context.Context) ([]Release, error) {
	repo := g.Repo
	if repo == "" {
		repo = DefaultRepo
	}
	b, err := get(ctx, githubAPI+"/repos/"+repo+"/releases?per_page=40", 8<<20)
	if err != nil {
		// The API allows 60 unauthenticated requests an hour per address, which
		// shared addresses (large NATs, CI runners) run out of. Release
		// downloads have no such limit: offer at least the latest release.
		if r, derr := g.byDownload(ctx, repo, "latest"); derr == nil {
			return []Release{*r}, nil
		}
		return nil, err
	}
	var list []ghRelease
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	g.mu.Lock()
	if g.cache == nil {
		g.cache = map[string]*cached{}
	}
	g.mu.Unlock()
	var out []Release
	for _, r := range list {
		if r.Draft {
			continue
		}
		urls := map[string]string{}
		for _, a := range r.Assets {
			urls[a.Name] = a.URL
		}
		if urls["manifest.json"] == "" || urls["manifest.json.sig"] == "" {
			continue // not an updatable release
		}
		g.mu.Lock()
		c := g.cache[r.TagName]
		g.mu.Unlock()
		if c == nil {
			data, err := get(ctx, urls["manifest.json"], 1<<20)
			if err != nil {
				continue
			}
			sig, err := get(ctx, urls["manifest.json.sig"], 4096)
			if err != nil {
				continue
			}
			m, err := ParseSigned(data, string(sig), g.ExtraKeys...)
			if err != nil {
				continue // unsigned or tampered: never offered
			}
			c = &cached{m: m, raw: data, sig: string(sig)}
			g.mu.Lock()
			g.cache[r.TagName] = c
			g.mu.Unlock()
		}
		out = append(out, Release{Manifest: c.m, Raw: c.raw, Sig: c.sig, Prerelease: r.Prerelease, URLs: urls, PageURL: r.HTMLURL})
	}
	sortReleases(out)
	return out, nil
}

// Release fetches one version straight from its release downloads, for when
// the release list (GitHub API) is unavailable.
func (g *GitHubSource) Release(ctx context.Context, version string) (*Release, error) {
	repo := g.Repo
	if repo == "" {
		repo = DefaultRepo
	}
	return g.byDownload(ctx, repo, "v"+Normalize(version))
}

// byDownload reads a release's signed manifest from its download URLs; ref
// is a tag (v1.2.3) or "latest".
func (g *GitHubSource) byDownload(ctx context.Context, repo, ref string) (*Release, error) {
	base := githubWeb + "/" + repo + "/releases/download/" + ref + "/"
	if ref == "latest" {
		base = githubWeb + "/" + repo + "/releases/latest/download/"
	}
	data, err := get(ctx, base+"manifest.json", 1<<20)
	if err != nil {
		return nil, err
	}
	sig, err := get(ctx, base+"manifest.json.sig", 4096)
	if err != nil {
		return nil, err
	}
	m, err := ParseSigned(data, string(sig), g.ExtraKeys...)
	if err != nil {
		return nil, err
	}
	if ref != "latest" && "v"+m.Version != ref {
		return nil, fmt.Errorf("release %s carries the manifest of %s", ref, m.Version)
	}
	tag := githubWeb + "/" + repo + "/releases/download/v" + m.Version + "/"
	urls := map[string]string{"manifest.json": tag + "manifest.json", "manifest.json.sig": tag + "manifest.json.sig"}
	for name := range m.Assets {
		urls[name] = tag + name
	}
	g.mu.Lock()
	if g.cache == nil {
		g.cache = map[string]*cached{}
	}
	g.cache["v"+m.Version] = &cached{m: m, raw: data, sig: string(sig)}
	g.mu.Unlock()
	return &Release{Manifest: m, Raw: data, Sig: string(sig), URLs: urls,
		PageURL: githubWeb + "/" + repo + "/releases/tag/v" + m.Version}, nil
}

// StaticSource reads <base>/index.json ({"releases":["0.1.0",...]}) and
// <base>/<version>/<file>. Used for mirrors, private channels and tests.
type StaticSource struct {
	Base      string
	ExtraKeys []string
}

func (s *StaticSource) Releases(ctx context.Context) ([]Release, error) {
	base := strings.TrimRight(s.Base, "/")
	b, err := get(ctx, base+"/index.json", 1<<20)
	if err != nil {
		return nil, err
	}
	var idx struct {
		Releases []string `json:"releases"`
	}
	if err := json.Unmarshal(b, &idx); err != nil {
		return nil, err
	}
	var out []Release
	for _, v := range idx.Releases {
		dir := base + "/" + Normalize(v)
		data, err := get(ctx, dir+"/manifest.json", 1<<20)
		if err != nil {
			continue
		}
		sig, err := get(ctx, dir+"/manifest.json.sig", 4096)
		if err != nil {
			continue
		}
		m, err := ParseSigned(data, string(sig), s.ExtraKeys...)
		if err != nil {
			continue
		}
		urls := map[string]string{}
		for name := range m.Assets {
			urls[name] = dir + "/" + name
		}
		pv, _ := ParseVersion(m.Version)
		out = append(out, Release{Manifest: m, Raw: data, Sig: string(sig), Prerelease: pv.Pre != "", URLs: urls})
	}
	sortReleases(out)
	return out, nil
}

func sortReleases(rs []Release) {
	sort.Slice(rs, func(i, j int) bool { return Compare(rs[i].Manifest.Version, rs[j].Manifest.Version) > 0 })
}

// Download fetches asset of rel into dst, verifying size and SHA-256 from the
// signed manifest. The file is written atomically with mode 0755.
func Download(ctx context.Context, rel Release, asset, dst string) error {
	want, ok := rel.Manifest.Assets[asset]
	if !ok {
		return fmt.Errorf("release %s has no asset %s", rel.Manifest.Version, asset)
	}
	url := rel.URLs[asset]
	if url == "" {
		return fmt.Errorf("no download URL for %s", asset)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "cloudify-updater")
	client := &http.Client{Timeout: 30 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: HTTP %d", asset, resp.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, want.Size+1))
	f.Close()
	if err == nil && n != want.Size {
		err = fmt.Errorf("%s: size %d, expected %d", asset, n, want.Size)
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != want.SHA256 {
		err = errors.New(asset + ": checksum mismatch (download corrupted or tampered)")
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

type cached struct {
	m   *Manifest
	raw []byte
	sig string
}
