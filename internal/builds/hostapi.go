package builds

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Git host providers.
const (
	ProviderGitHub  = "github"
	ProviderGitLab  = "gitlab"
	ProviderGitea   = "gitea"
	ProviderForgejo = "forgejo"
)

// hostAPI calls a Git host's REST API with one credential. The token is never
// part of an error or a log line.
type hostAPI struct {
	prov  string // github | gitlab | gitea | forgejo
	base  string // https://api.github.com, https://host/api/v4, https://host/api/v1
	token string
	hc    *http.Client
}

// hostError is a refused API call.
type hostError struct {
	Status int
	Msg    string
}

func (e *hostError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("the Git host answered HTTP %d: %s", e.Status, e.Msg)
	}
	return fmt.Sprintf("the Git host answered HTTP %d", e.Status)
}

// isStatus reports whether err is a hostError with that status.
func isStatus(err error, status int) bool {
	he, ok := err.(*hostError)
	return ok && he.Status == status
}

// call sends a JSON request (in may be nil) and decodes the answer into out
// (may be nil).
func (h *hostAPI) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(h.base, "/")+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "cloudify")
	switch h.prov {
	case ProviderGitHub:
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		if h.token != "" {
			req.Header.Set("Authorization", "Bearer "+h.token)
		}
	case ProviderGitLab:
		if h.token != "" {
			req.Header.Set("PRIVATE-TOKEN", h.token)
		}
	default:
		if h.token != "" {
			req.Header.Set("Authorization", "token "+h.token)
		}
	}
	hc := h.hc
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		// url.Error carries the address, never the token (it is in a header).
		return fmt.Errorf("could not reach the Git host: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := e.Message
		if msg == "" {
			msg = e.Error
		}
		return &hostError{Status: resp.StatusCode, Msg: truncate(strings.TrimSpace(msg), 200)}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("the Git host sent an answer Cloudify does not understand: %w", err)
		}
	}
	return nil
}

// RemoteRepo is a repository an account can reach.
type RemoteRepo struct {
	ID            int64  `json:"id"`
	FullName      string `json:"fullName"` // owner/name (GitLab: group/project)
	CloneURL      string `json:"cloneUrl"`
	WebURL        string `json:"webUrl,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	Private       bool   `json:"private"`
	Installation  int64  `json:"installation,omitempty"` // GitHub App installation
}

// ghRepo is a GitHub, Gitea or Forgejo repository.
type ghRepo struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	CloneURL      string `json:"clone_url"`
	HTMLURL       string `json:"html_url"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
}

func (r ghRepo) remote(inst int64) RemoteRepo {
	return RemoteRepo{ID: r.ID, FullName: r.FullName, CloneURL: r.CloneURL, WebURL: r.HTMLURL, DefaultBranch: r.DefaultBranch, Private: r.Private, Installation: inst}
}

// glProject is a GitLab project.
type glProject struct {
	ID                int64  `json:"id"`
	PathWithNamespace string `json:"path_with_namespace"`
	HTTPURLToRepo     string `json:"http_url_to_repo"`
	WebURL            string `json:"web_url"`
	DefaultBranch     string `json:"default_branch"`
	Visibility        string `json:"visibility"`
}

func (p glProject) remote() RemoteRepo {
	return RemoteRepo{ID: p.ID, FullName: p.PathWithNamespace, CloneURL: p.HTTPURLToRepo, WebURL: p.WebURL, DefaultBranch: p.DefaultBranch, Private: p.Visibility != "public"}
}

// user returns the token's login (GitLab, Gitea, Forgejo).
func (h *hostAPI) user(ctx context.Context) (string, error) {
	var u struct {
		Login    string `json:"login"`    // Gitea, Forgejo
		Username string `json:"username"` // GitLab
	}
	if err := h.call(ctx, http.MethodGet, "/user", nil, &u); err != nil {
		return "", err
	}
	if u.Login != "" {
		return u.Login, nil
	}
	return u.Username, nil
}

// maxPages bounds every listing.
const maxPages = 20

// listRepos lists the repositories a token reaches (GitLab, Gitea, Forgejo).
func (h *hostAPI) listRepos(ctx context.Context) ([]RemoteRepo, error) {
	var out []RemoteRepo
	seen := map[int64]bool{}
	add := func(r RemoteRepo) {
		if !seen[r.ID] {
			seen[r.ID] = true
			out = append(out, r)
		}
	}
	if h.prov == ProviderGitLab {
		for page := 1; page <= maxPages; page++ {
			var ps []glProject
			if err := h.call(ctx, http.MethodGet, "/projects?membership=true&simple=true&order_by=last_activity_at&per_page=100&page="+strconv.Itoa(page), nil, &ps); err != nil {
				return nil, err
			}
			for _, p := range ps {
				add(p.remote())
			}
			if len(ps) < 100 {
				break
			}
		}
		return out, nil
	}
	// Gitea and Forgejo: the user's own repositories, then their organizations'.
	list := func(path string) error {
		for page := 1; page <= maxPages; page++ {
			var rs []ghRepo
			if err := h.call(ctx, http.MethodGet, path+"?limit=50&page="+strconv.Itoa(page), nil, &rs); err != nil {
				return err
			}
			for _, r := range rs {
				add(r.remote(0))
			}
			if len(rs) < 50 {
				return nil
			}
		}
		return nil
	}
	if err := list("/user/repos"); err != nil {
		return nil, err
	}
	var orgs []struct {
		Username string `json:"username"`
		Name     string `json:"name"`
	}
	if err := h.call(ctx, http.MethodGet, "/user/orgs?limit=50", nil, &orgs); err == nil {
		for _, o := range orgs {
			name := o.Username
			if name == "" {
				name = o.Name
			}
			if name != "" {
				// A token without read:organization lists the user's own repositories only.
				_ = list("/orgs/" + url.PathEscape(name) + "/repos")
			}
		}
	}
	return out, nil
}

// repoPath is the API path of a repository: /repos/owner/name, or GitLab's
// /projects/<id or escaped path>.
func (h *hostAPI) repoPath(slug string, id int64) string {
	if h.prov == ProviderGitLab {
		if id > 0 {
			return "/projects/" + strconv.FormatInt(id, 10)
		}
		return "/projects/" + url.PathEscape(slug)
	}
	return "/repos/" + slug
}

// getRepo looks up one repository by owner/name.
func (h *hostAPI) getRepo(ctx context.Context, slug string, inst int64) (RemoteRepo, error) {
	if h.prov == ProviderGitLab {
		var p glProject
		if err := h.call(ctx, http.MethodGet, h.repoPath(slug, 0), nil, &p); err != nil {
			return RemoteRepo{}, err
		}
		return p.remote(), nil
	}
	var r ghRepo
	if err := h.call(ctx, http.MethodGet, h.repoPath(slug, 0), nil, &r); err != nil {
		return RemoteRepo{}, err
	}
	return r.remote(inst), nil
}

// createHook adds a push and pull request webhook (GitLab, Gitea, Forgejo)
// and returns its id.
func (h *hostAPI) createHook(ctx context.Context, slug string, id int64, hookURL, secret string) (int64, error) {
	var out struct {
		ID int64 `json:"id"`
	}
	var in any
	if h.prov == ProviderGitLab {
		in = map[string]any{"url": hookURL, "token": secret, "push_events": true, "merge_requests_events": true,
			"enable_ssl_verification": strings.HasPrefix(hookURL, "https://")}
	} else {
		in = map[string]any{"type": h.prov, "active": true, "events": []string{"push", "pull_request"},
			"config": map[string]string{"url": hookURL, "content_type": "json", "secret": secret}}
	}
	if err := h.call(ctx, http.MethodPost, h.repoPath(slug, id)+"/hooks", in, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// deleteHook removes a webhook; one that is gone already is fine.
func (h *hostAPI) deleteHook(ctx context.Context, slug string, id, hook int64) error {
	err := h.call(ctx, http.MethodDelete, h.repoPath(slug, id)+"/hooks/"+strconv.FormatInt(hook, 10), nil, nil)
	if isStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// setStatus marks a commit pending, success or failure.
func (h *hostAPI) setStatus(ctx context.Context, slug string, id int64, commit, state, target, description string) error {
	if h.prov == ProviderGitLab {
		gl := map[string]string{"pending": "running", "success": "success", "failure": "failed"}[state]
		q := url.Values{"state": {gl}, "name": {"cloudify"}, "description": {description}}
		if target != "" {
			q.Set("target_url", target)
		}
		return h.call(ctx, http.MethodPost, h.repoPath(slug, id)+"/statuses/"+commit+"?"+q.Encode(), nil, nil)
	}
	return h.call(ctx, http.MethodPost, h.repoPath(slug, id)+"/statuses/"+commit,
		map[string]string{"state": state, "target_url": target, "description": description, "context": "cloudify"}, nil)
}

// upsertComment posts body on pull request n, or updates the comment author
// posted with marker already (anyone can copy a marker into a comment). It
// returns the comment's id.
func (h *hostAPI) upsertComment(ctx context.Context, slug string, id int64, n int, marker, author, body string) (int64, error) {
	type comment struct {
		ID   int64  `json:"id"`
		Body string `json:"body"`
		User struct {
			Login string `json:"login"` // GitHub, Gitea, Forgejo
		} `json:"user"`
		Author struct {
			Username string `json:"username"` // GitLab
		} `json:"author"`
	}
	list, create, update := "", "", ""
	rp := h.repoPath(slug, id)
	if h.prov == ProviderGitLab {
		list = rp + "/merge_requests/" + strconv.Itoa(n) + "/notes"
		create = list
		update = list + "/"
	} else {
		list = rp + "/issues/" + strconv.Itoa(n) + "/comments"
		create = list
		update = rp + "/issues/comments/"
	}
	size, sizeParam := 100, "per_page"
	if h.prov == ProviderGitea || h.prov == ProviderForgejo {
		size, sizeParam = 50, "limit"
	}
	found := int64(0)
	for page := 1; page <= maxPages && found == 0; page++ {
		var cs []comment
		if err := h.call(ctx, http.MethodGet, list+"?"+sizeParam+"="+strconv.Itoa(size)+"&page="+strconv.Itoa(page), nil, &cs); err != nil {
			return 0, err
		}
		for _, c := range cs {
			by := c.User.Login
			if h.prov == ProviderGitLab {
				by = c.Author.Username
			}
			if strings.Contains(c.Body, marker) && author != "" && strings.EqualFold(by, author) {
				found = c.ID
				break
			}
		}
		if len(cs) < size {
			break
		}
	}
	in := map[string]string{"body": body}
	if found != 0 {
		method := http.MethodPatch
		if h.prov == ProviderGitLab {
			method = http.MethodPut
		}
		return found, h.call(ctx, method, update+strconv.FormatInt(found, 10), in, nil)
	}
	var out comment
	if err := h.call(ctx, http.MethodPost, create, in, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}
