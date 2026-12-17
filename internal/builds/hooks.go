package builds

import (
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
	"strconv"
	"strings"
	"sync"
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
	Secret string `json:"secret,omitempty"`
	Note   string `json:"note,omitempty"`
	// Managed: Cloudify set the webhook up through the account (nothing to
	// add by hand).
	Managed bool `json:"managed,omitempty"`
}

func (m *Module) hookInfo(r Repo) HookInfo {
	path := "/api/v1/hooks/repos/" + r.ID
	if r.Account != "" {
		a, _, _ := m.accounts.Get(r.Account)
		base := m.hookBase(a)
		switch {
		case a.Provider == ProviderGitHub:
			h := HookInfo{URL: base + "/api/v1/hooks/github/" + a.ID, Managed: base != ""}
			if base == "" {
				h.URL, h.Note = "", m.accountView(a).HookNote
			}
			return h
		case r.RemoteHook != 0:
			return HookInfo{URL: base + path, Managed: true}
		}
	}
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
		if repo.RemoteHook != 0 {
			// The host's webhook carries the old secret: a new webhook with
			// the new secret replaces it, and only then is the secret saved.
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()
			if _, err := m.ensureHook(ctx, &repo); err != nil {
				return err
			}
		} else if _, err := m.repos.PatchLive(repo.ID, map[string]any{"hookSealed": repo.HookSealed}); err != nil {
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
	body, err := io.ReadAll(io.LimitReader(r.Body, maxHookBody))
	if err != nil {
		return api.BadRequest("could not read the body")
	}
	if !ok || !verify(r, body, m.hookSecret(repo)) {
		// The same answer for unknown repositories and wrong secrets.
		return api.E(http.StatusUnauthorized, "bad_signature", "unknown repository or wrong webhook secret")
	}
	if m.replayed(r) {
		api.JSON(w, http.StatusAccepted, map[string]any{"result": "ignored: delivered already"})
		return nil
	}
	prov, event := provider(r)
	res, err := m.dispatch(repo, prov, event, body)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusAccepted, map[string]any{"result": res})
	return nil
}

// maxHookBody bounds a webhook body read before its signature is checked.
const maxHookBody = 10 << 20

// deliveryTTL is how long a webhook delivery id is remembered.
const deliveryTTL = time.Hour

// replayed reports a signed webhook delivery this server has acted on in the
// last hour (the same delivery id sent again). Call it after the signature
// check, so unsigned requests cannot fill the list.
func (m *Module) replayed(r *http.Request) bool {
	id := ""
	for _, h := range []string{"X-GitHub-Delivery", "X-Forgejo-Delivery", "X-Gitea-Delivery", "X-Gitlab-Event-UUID"} {
		if id = r.Header.Get(h); id != "" {
			id = h + ":" + id
			break
		}
	}
	if id == "" || len(id) > 200 {
		return false
	}
	now := time.Now()
	m.deliveryMu.Lock()
	defer m.deliveryMu.Unlock()
	if at, ok := m.deliveries[id]; ok && now.Sub(at) < deliveryTTL {
		return true
	}
	if len(m.deliveries) > 5000 {
		for k, at := range m.deliveries {
			if now.Sub(at) >= deliveryTTL {
				delete(m.deliveries, k)
			}
		}
	}
	m.deliveries[id] = now
	return false
}

// dispatch acts on one webhook event for a repo and says what it did.
func (m *Module) dispatch(repo Repo, prov, event string, body []byte) (string, error) {
	if prov != "" && repo.Provider != prov {
		_, _ = m.repos.PatchLive(repo.ID, map[string]any{"provider": prov})
		repo.Provider = prov
	}
	switch event {
	case "ping":
		return "pong", nil
	case "push", "push hook":
		return m.onPush(repo, body)
	case "pull_request", "merge request":
		return m.onPullRequest(repo, prov, body)
	}
	return "ignored: event " + event, nil
}

// onPush deploys a push to the repo's branch.
func (m *Module) onPush(repo Repo, body []byte) (string, error) {
	var ev pushEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return "", api.BadRequest("not a push event")
	}
	if !strings.HasPrefix(ev.Ref, "refs/heads/") {
		return "ignored: not a branch", nil
	}
	if strings.Trim(ev.After, "0") == "" && ev.After != "" {
		return "ignored: branch deleted", nil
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
		return "ignored: branch " + branch, nil
	}
	if !repo.AutoDeploy {
		return "ignored: push to deploy is off", nil
	}
	// A deploy that has not started yet takes the newest commit anyway.
	if all, err := m.deploys.FindBy("repo", repo.ID); err == nil {
		for _, d := range all {
			if d.State == StateQueued && d.Branch == branch && d.PR == 0 {
				return "queued already: " + d.ID, nil
			}
		}
	}
	d, err := m.newDeploy(repo, branch, "push", "")
	if err != nil {
		return "", err
	}
	m.log.Info("deploy on push", "repo", repo.ID, "branch", branch, "deploy", d.ID)
	return "deploying: " + d.ID, nil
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
	if len(d.Commit) < 7 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h, slug, id, err := m.hostFor(ctx, r)
	if err != nil {
		m.logf(d.ID, "! commit status not reported: %v\n", err)
		return
	}
	if h == nil {
		return
	}
	target := ""
	if base := m.consoleBase(); base != "" {
		target = base + "/repos/" + r.ID
	}
	if err := h.setStatus(ctx, slug, id, d.Commit, state, target, description); err != nil {
		m.logf(d.ID, "! commit status not reported: %v (the token needs permission to set commit statuses)\n", err)
	}
}

// hostFor is the Git host API for a repo: through its account, or with its
// status token at the host its address names. nil when there is none.
func (m *Module) hostFor(ctx context.Context, r Repo) (*hostAPI, string, int64, error) {
	if r.Account != "" {
		h, _, err := m.repoAPI(ctx, r)
		if err != nil {
			return nil, "", 0, err
		}
		return h, r.Remote, r.RemoteID, nil
	}
	token, prov := m.statusToken(r), guessProvider(r)
	if token == "" || prov == "" {
		return nil, "", 0, nil
	}
	scheme, host, slug := hostAndPath(r.URL)
	if host == "" || slug == "" {
		return nil, "", 0, nil
	}
	base := fmt.Sprintf("%s://%s/api/v1", scheme, host) // Gitea, Forgejo
	switch prov {
	case ProviderGitLab:
		base = fmt.Sprintf("%s://%s/api/v4", scheme, host)
	case ProviderGitHub:
		base = "https://api.github.com"
		if host != "github.com" {
			base = fmt.Sprintf("%s://%s/api/v3", scheme, host) // GitHub Enterprise
		}
	}
	return &hostAPI{prov: prov, base: base, token: token, hc: m.httpc}, slug, 0, nil
}

// previewMarker finds Cloudify's comment about a repo's preview again.
func previewMarker(repo string) string { return "<!-- cloudify-preview:" + repo + " -->" }

// commentPreview posts the preview's address on the pull request, or updates
// the comment posted for an earlier push (best effort).
func (m *Module) commentPreview(r Repo, d Deploy) {
	if d.PR <= 0 || d.URL == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	h, slug, id, err := m.hostFor(ctx, r)
	if err != nil {
		m.logf(d.ID, "! preview address not posted on the pull request: %v\n", err)
		return
	}
	if h == nil {
		return
	}
	// Only Cloudify's own earlier comment is updated: the account's user
	// (a GitHub App comments as <slug>[bot]), or the token's.
	author := ""
	if r.Account != "" {
		if a, ok, _ := m.accounts.Get(r.Account); ok {
			author = a.Login
			if a.Provider == ProviderGitHub {
				author = a.AppSlug + "[bot]"
			}
		}
	} else if author, err = h.user(ctx); err != nil {
		m.logf(d.ID, "! preview address not posted on the pull request: could not tell whose token it is: %v\n", err)
		return
	}
	if author == "" || author == "[bot]" {
		return
	}
	// Two deploys of one pull request going live together must not both
	// post a comment.
	key := r.ID + "#" + strconv.Itoa(d.PR)
	m.commentMu.Lock()
	mu := m.commentFor[key]
	if mu == nil {
		mu = &sync.Mutex{}
		m.commentFor[key] = mu
	}
	m.commentMu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	body := previewMarker(r.ID) + "\n**Preview of " + r.ID + "** is live: " + d.URL + "\n\nCommit " + short(d.Commit) + ", deployed by Cloudify. It updates on every push and goes away when the pull request closes."
	if _, err := h.upsertComment(ctx, slug, id, d.PR, previewMarker(r.ID), author, body); err != nil {
		m.logf(d.ID, "! preview address not posted on the pull request: %v\n", err)
		return
	}
	m.logf(d.ID, "Posted the preview's address on pull request #%d.\n", d.PR)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
