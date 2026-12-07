package builds

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/edge"
)

// newHookSecret sets a fresh webhook secret.
func (m *Module) newHookSecret(r *Repo) error {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	s, err := m.c.Keys.Seal([]byte(hex.EncodeToString(b)), []byte("repo-hook:"+r.ID))
	if err != nil {
		return err
	}
	r.HookSealed = s
	return nil
}

func (m *Module) hookSecret(r Repo) string {
	if r.HookSealed == "" {
		return ""
	}
	b, err := m.c.Keys.Open(r.HookSealed, []byte("repo-hook:"+r.ID))
	if err != nil {
		return ""
	}
	return string(b)
}

// consoleBase is the console's public address ("" when it has none).
func (m *Module) consoleBase() string {
	if e, ok := m.c.Module("edge").(*edge.Module); ok {
		if h := e.Settings().ConsoleHost; h != "" {
			return "https://" + h
		}
	}
	return ""
}

// HookInfo is what a Git host needs to call Cloudify on a push.
type HookInfo struct {
	URL    string `json:"url"`
	Secret string `json:"secret"`
	Note   string `json:"note,omitempty"`
}

func (m *Module) hookInfo(r Repo) HookInfo {
	path := "/api/v1/hooks/repos/" + r.ID
	h := HookInfo{URL: path, Secret: m.hookSecret(r)}
	if base := m.consoleBase(); base != "" {
		h.URL = base + path
	} else {
		h.Note = "The console has no public address yet; use the address your Git host can reach, followed by " + path
	}
	return h
}

func (m *Module) handleHookInfo(w http.ResponseWriter, r *http.Request) error {
	repo, err := m.get(r)
	if err != nil {
		return err
	}
	if repo.HookSealed == "" || r.Method == http.MethodPost {
		if err := m.newHookSecret(&repo); err != nil {
			return err
		}
		if _, err := m.repos.PatchLive(repo.ID, map[string]any{"hookSealed": repo.HookSealed}); err != nil {
			return err
		}
	}
	api.JSON(w, http.StatusOK, map[string]any{"hook": m.hookInfo(repo)})
	return nil
}

// pushEvent is the part of GitHub, GitLab, Gitea and Forgejo push payloads
// Cloudify reads.
type pushEvent struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	ObjectKind string `json:"object_kind"` // GitLab
	Repository struct {
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
	Project struct {
		DefaultBranch string `json:"default_branch"` // GitLab
	} `json:"project"`
}

// verify checks a webhook's secret: an HMAC signature (GitHub, Gitea,
// Forgejo), a token header (GitLab) or a ?secret= query (anything else).
func verify(r *http.Request, body []byte, secret string) bool {
	if secret == "" {
		return false
	}
	eq := func(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	sum := hex.EncodeToString(mac.Sum(nil))
	if s := r.Header.Get("X-Hub-Signature-256"); s != "" {
		return eq(strings.TrimPrefix(s, "sha256="), sum)
	}
	for _, h := range []string{"X-Gitea-Signature", "X-Forgejo-Signature", "X-Gogs-Signature"} {
		if s := r.Header.Get(h); s != "" {
			return eq(s, sum)
		}
	}
	if t := r.Header.Get("X-Gitlab-Token"); t != "" {
		return eq(t, secret)
	}
	if q := r.URL.Query().Get("secret"); q != "" {
		return eq(q, secret)
	}
	return false
}

// provider names the Git host from the webhook headers.
func provider(r *http.Request) (name, event string) {
	switch {
	case r.Header.Get("X-Forgejo-Event") != "":
		return "forgejo", r.Header.Get("X-Forgejo-Event")
	case r.Header.Get("X-Gitea-Event") != "":
		return "gitea", r.Header.Get("X-Gitea-Event")
	case r.Header.Get("X-GitHub-Event") != "":
		return "github", r.Header.Get("X-GitHub-Event")
	case r.Header.Get("X-Gitlab-Event") != "":
		return "gitlab", strings.ToLower(strings.TrimSuffix(r.Header.Get("X-Gitlab-Event"), " Hook"))
	}
	return "", "push"
}

// handleHook receives a Git host's webhook (no login: the secret proves it).
func (m *Module) handleHook(w http.ResponseWriter, r *http.Request) error {
	repo, ok, _ := m.repos.Get(chi.URLParam(r, "id"))
	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
	if err != nil {
		return api.BadRequest("could not read the body")
	}
	if !ok || !verify(r, body, m.hookSecret(repo)) {
		// The same answer for unknown repositories and wrong secrets.
		return api.E(http.StatusUnauthorized, "bad_signature", "unknown repository or wrong webhook secret")
	}
	prov, event := provider(r)
	if prov != "" && repo.Provider != prov {
		_, _ = m.repos.PatchLive(repo.ID, map[string]any{"provider": prov})
		repo.Provider = prov
	}
	reply := func(status string) error {
		api.JSON(w, http.StatusAccepted, map[string]any{"result": status})
		return nil
	}
	switch event {
	case "ping":
		return reply("pong")
	case "push", "push hook":
	case "pull_request", "merge request":
		return m.handlePullRequest(w, r, repo, prov, body)
	default:
		return reply("ignored: event " + event)
	}
	var ev pushEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return api.BadRequest("not a push event")
	}
	if !strings.HasPrefix(ev.Ref, "refs/heads/") {
		return reply("ignored: not a branch")
	}
	if strings.Trim(ev.After, "0") == "" && ev.After != "" {
		return reply("ignored: branch deleted")
	}
	branch := strings.TrimPrefix(ev.Ref, "refs/heads/")
	want := repo.Branch
	if want == "" {
		want = ev.Repository.DefaultBranch
		if want == "" {
			want = ev.Project.DefaultBranch
		}
	}
	if want != "" && branch != want {
		return reply("ignored: branch " + branch)
	}
	if !repo.AutoDeploy {
		return reply("ignored: push to deploy is off")
	}
	// A deploy that has not started yet takes the newest commit anyway.
	if all, err := m.deploys.FindBy("repo", repo.ID); err == nil {
		for _, d := range all {
			if d.State == StateQueued && d.Branch == branch {
				return reply("queued already: " + d.ID)
			}
		}
	}
	d, err := m.newDeploy(repo, branch, "push", "")
	if err != nil {
		return err
	}
	m.log.Info("deploy on push", "repo", repo.ID, "branch", branch, "deploy", d.ID)
	return reply("deploying: " + d.ID)
}

// ---- commit statuses ----

// statusToken is the API token used for commit statuses.
func (m *Module) statusToken(r Repo) string {
	if r.StatusSealed != "" {
		if b, err := m.c.Keys.Open(r.StatusSealed, []byte("repo-status:"+r.ID)); err == nil {
			return string(b)
		}
	}
	if r.Auth == AuthToken && r.Sealed != "" {
		if b, err := m.c.Keys.Open(r.Sealed, []byte("repo:"+r.ID)); err == nil {
			return string(b)
		}
	}
	return ""
}

// hostAndPath splits a repository address into its host and owner/name.
func hostAndPath(raw string) (scheme, host, slug string) {
	if strings.HasPrefix(raw, "git@") {
		rest := strings.TrimPrefix(raw, "git@")
		host, slug, _ = strings.Cut(rest, ":")
		return "https", host, strings.TrimSuffix(strings.Trim(slug, "/"), ".git")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", ""
	}
	scheme = u.Scheme
	if scheme == "ssh" {
		scheme = "https"
	}
	return scheme, u.Hostname(), strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
}

// guessProvider names the host when no webhook has said so yet.
func guessProvider(r Repo) string {
	if r.Provider != "" {
		return r.Provider
	}
	_, host, _ := hostAndPath(r.URL)
	switch {
	case host == "github.com":
		return "github"
	case host == "gitlab.com":
		return "gitlab"
	case host == "codeberg.org":
		return "forgejo"
	}
	return ""
}

// reportStatus tells the Git host how a deploy of a commit went (best
// effort; skipped without an API token or a known host).
func (m *Module) reportStatus(r Repo, d Deploy, state, description string) {
	token, prov := m.statusToken(r), guessProvider(r)
	if token == "" || prov == "" || len(d.Commit) < 7 {
		return
	}
	scheme, host, slug := hostAndPath(r.URL)
	if host == "" || slug == "" {
		return
	}
	target := ""
	if base := m.consoleBase(); base != "" {
		target = base + "/repos/" + r.ID
	}
	var req *http.Request
	switch prov {
	case "gitlab":
		gl := map[string]string{"pending": "running", "success": "success", "failure": "failed"}[state]
		q := url.Values{"state": {gl}, "name": {"cloudify"}, "description": {description}}
		if target != "" {
			q.Set("target_url", target)
		}
		u := fmt.Sprintf("%s://%s/api/v4/projects/%s/statuses/%s?%s", scheme, host, url.PathEscape(slug), d.Commit, q.Encode())
		req, _ = http.NewRequest(http.MethodPost, u, nil)
		req.Header.Set("PRIVATE-TOKEN", token)
	default:
		base := fmt.Sprintf("%s://%s/api/v1", scheme, host) // Gitea, Forgejo
		if prov == "github" {
			base = "https://api.github.com"
			if host != "github.com" {
				base = fmt.Sprintf("%s://%s/api/v3", scheme, host) // GitHub Enterprise
			}
		}
		body, _ := json.Marshal(map[string]string{"state": state, "target_url": target, "description": description, "context": "cloudify"})
		req, _ = http.NewRequest(http.MethodPost, fmt.Sprintf("%s/repos/%s/statuses/%s", base, slug, d.Commit), bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "token "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		m.logf(d.ID, "! commit status not reported: %v\n", err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		m.logf(d.ID, "! commit status not reported: %s answered HTTP %d (the token needs permission to set commit statuses)\n", host, resp.StatusCode)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
