package builds

import (
	"context"
	"encoding/json"
	"net/http"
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
	} `json:"object_attributes"`
}

// handlePullRequest opens, updates and removes preview environments.
func (m *Module) handlePullRequest(w http.ResponseWriter, _ *http.Request, repo Repo, prov string, body []byte) error {
	reply := func(s string) error {
		api.JSON(w, http.StatusAccepted, map[string]any{"result": s})
		return nil
	}
	if !repo.Previews {
		return reply("ignored: previews are off")
	}
	var ev prEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return api.BadRequest("not a pull request event")
	}
	var n int
	var branch, action string
	fork := false
	if prov == "gitlab" {
		a := ev.ObjectAttributes
		n, branch, action = a.IID, a.SourceBranch, a.Action
		fork = a.SourceProjectID != 0 && a.SourceProjectID != a.TargetProjectID
		switch action {
		case "open", "reopen", "update":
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
		branch = pr.Head.Ref
		fork = pr.Head.Repo.FullName != "" && pr.Head.Repo.FullName != pr.Base.Repo.FullName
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
		return reply("ignored: no pull request number")
	}
	env := previewEnv(n)
	switch action {
	case "close":
		go m.closePreview(repo, n)
		return reply("removing " + env)
	case "deploy":
	default:
		return reply("ignored: action " + action)
	}
	if fork {
		// A fork's code would run with this repository's settings and
		// secrets: never deploy it automatically.
		return reply("ignored: pull request from a fork")
	}
	if branch == "" || !refRe.MatchString(branch) {
		return reply("ignored: no branch")
	}
	if all, err := m.deploys.FindBy("repo", repo.ID); err == nil {
		for _, d := range all {
			if d.State == StateQueued && d.Environment == env {
				return reply("queued already: " + d.ID)
			}
		}
	}
	d := Deploy{ID: ids.New(), Repo: repo.ID, Node: repo.Node, Branch: branch, Trigger: "preview", State: StateQueued,
		Environment: env, PR: n, CreatedAt: time.Now().UTC()}
	if err := m.deploys.Put(d.ID, d); err != nil {
		return err
	}
	if repo.Node == m.c.NodeID {
		m.Kick()
	}
	m.log.Info("preview deploy", "repo", repo.ID, "pr", n, "branch", branch)
	return reply("deploying " + env + ": " + d.ID)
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

// closePreview removes a pull request's environment: its deploys stop, its
// endpoints, pods and images go.
func (m *Module) closePreview(repo Repo, n int) {
	env := previewEnv(n)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if all, err := m.deploys.FindBy("repo", repo.ID); err == nil {
		for _, d := range all {
			if d.Environment == env && !d.Done() {
				_, _ = m.deploys.PatchLive(d.ID, map[string]any{"state": StateCancelled, "error": "the pull request was closed"})
				m.cancelLocal(d.ID)
			}
		}
	}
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
