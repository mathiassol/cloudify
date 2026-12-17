package builds

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/compose"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/store"
)

// previewEnv names a pull request's environment.
func previewEnv(n int) string { return "pr-" + strconv.Itoa(n) }

// prEvent is the part of pull/merge request payloads Cloudify reads.
type prEvent struct {
	Action      string `json:"action"`
	Number      int    `json:"number"`
	PullRequest struct {
		Number int `json:"number"`
		Head   struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
		Base struct {
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"base"`
	} `json:"pull_request"`
	// GitLab merge requests.
	ObjectAttributes struct {
		IID             int    `json:"iid"`
		Action          string `json:"action"`
		SourceBranch    string `json:"source_branch"`
		SourceProjectID int    `json:"source_project_id"`
		TargetProjectID int    `json:"target_project_id"`
		// OldRev is set on an update only when commits were pushed (not
		// for title, label or approval changes).
		OldRev     string `json:"oldrev"`
		LastCommit struct {
			ID string `json:"id"`
		} `json:"last_commit"`
		Source struct {
			PathWithNamespace string `json:"path_with_namespace"`
		} `json:"source"`
	} `json:"object_attributes"`
}

var shaRe = regexp.MustCompile(`^[0-9a-fA-F]{40}([0-9a-fA-F]{24})?$`)

// prRef is where a host keeps a pull request's head in the base repository.
func prRef(prov string, n int) string {
	if prov == ProviderGitLab {
		return "refs/merge-requests/" + strconv.Itoa(n) + "/head"
	}
	return "refs/pull/" + strconv.Itoa(n) + "/head"
}

// onPullRequest opens, updates and removes preview environments. A pull
// request from a fork waits for someone to approve its exact commit.
func (m *Module) onPullRequest(repo Repo, prov string, body []byte) (string, error) {
	if !repo.Previews {
		return "ignored: previews are off", nil
	}
	var ev prEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return "", api.BadRequest("not a pull request event")
	}
	var n int
	var branch, action, sha, forkName string
	fork := false
	if prov == "gitlab" {
		a := ev.ObjectAttributes
		n, branch, action, sha = a.IID, a.SourceBranch, a.Action, a.LastCommit.ID
		fork = a.SourceProjectID != 0 && a.SourceProjectID != a.TargetProjectID
		forkName = a.Source.PathWithNamespace
		switch action {
		case "update":
			if a.OldRev == "" {
				return "ignored: merge request changed without new commits", nil
			}
			action = "deploy"
		case "open", "reopen":
			action = "deploy"
		case "close", "merge":
			action = "close"
		}
	} else {
		pr := ev.PullRequest
		n = pr.Number
		if n == 0 {
			n = ev.Number
		}
		branch, sha = pr.Head.Ref, pr.Head.SHA
		fork = pr.Head.Repo.FullName != "" && !strings.EqualFold(pr.Head.Repo.FullName, pr.Base.Repo.FullName)
		forkName = pr.Head.Repo.FullName
		switch ev.Action {
		case "opened", "reopened", "synchronize", "synchronized":
			action = "deploy"
		case "closed":
			action = "close"
		default:
			action = ev.Action
		}
	}
	if n <= 0 {
		return "ignored: no pull request number", nil
	}
	env := previewEnv(n)
	switch action {
	case "close":
		go m.closePreview(repo, n)
		return "removing " + env, nil
	case "deploy":
	default:
		return "ignored: action " + action, nil
	}
	if fork {
		// A fork's code would run with this repository's settings and
		// secrets: it builds only after someone approves this commit. While
		// a server runs an older version (which would build the wrong ref),
		// fork pull requests are ignored as before.
		if m.forkBlocker(repo) != "" {
			return "ignored: pull request from a fork (approvals need every server updated)", nil
		}
		return m.awaitApproval(repo, prov, n, branch, sha, forkName)
	}
	if branch == "" || !refRe.MatchString(branch) {
		return "ignored: no branch", nil
	}
	if all, err := m.deploys.FindBy("repo", repo.ID); err == nil {
		for _, d := range all {
			if d.State == StateQueued && d.Environment == env && d.Ref == "" {
				return "queued already: " + d.ID, nil
			}
		}
	}
	d := Deploy{ID: ids.New(), Repo: repo.ID, Node: repo.Node, Branch: branch, Trigger: "preview", State: StateQueued,
		Environment: env, PR: n, CreatedAt: time.Now().UTC()}
	if err := m.deploys.Put(d.ID, d); err != nil {
		return "", err
	}
	if repo.Node == m.c.NodeID {
		m.Kick()
	}
	m.log.Info("preview deploy", "repo", repo.ID, "pr", n, "branch", branch)
	return "deploying " + env + ": " + d.ID, nil
}

// awaitApproval records a fork's pull request commit as a deploy that waits
// for approval. Earlier commits of the same pull request that have not
// started stop waiting: each push needs its own approval.
func (m *Module) awaitApproval(repo Repo, prov string, n int, branch, sha, fork string) (string, error) {
	if !shaRe.MatchString(sha) {
		return "ignored: pull request from a fork without a commit id", nil
	}
	if !refRe.MatchString(branch) {
		branch = ""
	}
	env := previewEnv(n)
	m.approveMu.Lock()
	defer m.approveMu.Unlock()
	if all, err := m.deploys.FindBy("repo", repo.ID); err == nil {
		for _, d := range all {
			if d.Environment != env {
				continue
			}
			if d.Ref != "" && strings.EqualFold(d.Commit, sha) && (d.State == StateAwaiting || d.State == StateQueued) {
				return "awaiting approval already (pull request from a fork): " + d.ID, nil
			}
			if d.State == StateAwaiting || d.State == StateQueued {
				m.finish(d, StateCancelled, "a newer commit was pushed to the pull request")
			}
		}
	}
	// Branch stays empty: the fork's branch name (often "main") means nothing
	// in this repository, and no push or older server may match it.
	msg := "Pull request #" + strconv.Itoa(n) + " from " + fork
	if branch != "" {
		msg += " (" + branch + ")"
	}
	d := Deploy{ID: ids.New(), Repo: repo.ID, Node: repo.Node, Commit: strings.ToLower(sha), Ref: prRef(prov, n),
		Fork: fork, Trigger: "preview", State: StateAwaiting, Environment: env, PR: n, CreatedAt: time.Now().UTC(), Message: msg}
	if err := m.deploys.Put(d.ID, d); err != nil {
		return "", err
	}
	_, _ = m.repos.PatchLive(repo.ID, map[string]any{"last": Summary{ID: d.ID, State: d.State, Commit: d.Commit, At: d.CreatedAt}})
	go m.reportStatus(repo, d, "pending", "Waiting for approval in Cloudify (pull request from a fork)")
	m.log.Info("fork pull request awaits approval", "repo", repo.ID, "pr", n, "fork", fork, "commit", short(sha))
	return "awaiting approval (pull request from a fork): " + d.ID, nil
}

// previewHost is a pull request's address ("" without a template).
func previewHost(r Repo, n int) string {
	if r.PreviewHost == "" || n <= 0 {
		return ""
	}
	return strings.ReplaceAll(r.PreviewHost, "{n}", strconv.Itoa(n))
}

// preview publishes a live preview at its address (best effort).
func (m *Module) preview(ctx context.Context, d *Deploy, r Repo, res *compose.ApplyResult) {
	host := previewHost(r, d.PR)
	if d.PR == 0 || host == "" || m.edge == nil {
		return
	}
	pod, port := "", 0
	if r.Port > 0 && len(res.Stack.Services) == 1 {
		for _, p := range res.Stack.Services {
			pod, port = p, r.Port
		}
	} else {
		for _, e := range res.Plan.Endpoints {
			if e.Kind == "http" {
				pod, port = e.Pod, e.Port
				break
			}
		}
	}
	if pod == "" {
		m.logf(d.ID, "! no HTTP port to publish the preview on (set the repository's port)\n")
		return
	}
	for _, e := range m.edge.EndpointsOf(pod) {
		if e.Host == host {
			d.URL = "https://" + host
			_, _ = m.deploys.PatchLive(d.ID, map[string]any{"url": d.URL})
			return
		}
	}
	if _, err := m.edge.Create(ctx, edge.CreateInput{Host: host, Kind: edge.KindHTTP, Pod: pod, Port: port}, r.CreatedBy); err != nil {
		m.logf(d.ID, "! the preview address %s could not be set up: %v\n", host, err)
		return
	}
	d.URL = "https://" + host
	_, _ = m.deploys.PatchLive(d.ID, map[string]any{"url": d.URL})
	m.logf(d.ID, "Preview: %s\n", d.URL)
}

// stopPreviewDeploys cancels a closed pull request's unfinished deploys,
// serialized with approvals on this server.
func (m *Module) stopPreviewDeploys(repo, env string) {
	m.approveMu.Lock()
	defer m.approveMu.Unlock()
	if all, err := m.deploys.FindBy("repo", repo); err == nil {
		for _, d := range all {
			if d.Environment == env && !d.Done() {
				_, _ = m.deploys.PatchLive(d.ID, map[string]any{"state": StateCancelled, "error": "the pull request was closed"})
				m.cancelLocal(d.ID)
			}
		}
	}
}

// closePreview removes a pull request's environment: its deploys stop, its
// endpoints, pods and images go.
func (m *Module) closePreview(repo Repo, n int) {
	env := previewEnv(n)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	m.stopPreviewDeploys(repo.ID, env)
	if m.edge != nil {
		for _, p := range m.pm.List() {
			if p.Project == repo.ID && p.Environment == env {
				for _, e := range m.edge.EndpointsOf(p.Name) {
					_ = m.edge.Delete(ctx, e.ID)
				}
			}
		}
	}
	removed, err := m.pm.RemoveEnvironment(repo.ID, env)
	if err != nil && err != api.ErrNotFound {
		m.log.Warn("preview cleanup", "repo", repo.ID, "env", env, "err", err)
	}
	_ = store.NewCollection[map[string]any](m.c.Store, "stacks").Delete(repo.ID + "." + env)
	if all, err := m.deploys.FindBy("repo", repo.ID); err == nil {
		for _, d := range all {
			if d.Environment == env && d.State == StateLive {
				_, _ = m.deploys.PatchLive(d.ID, map[string]any{"state": StateSuperseded})
			}
		}
	}
	m.gc(ctx, repo.ID)
	m.log.Info("preview removed", "repo", repo.ID, "env", env, "pods", removed)
}
