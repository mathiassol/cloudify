package builds

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
)

// RepoView is a repo without its secret.
type RepoView struct {
	Repo
	Sealed       string `json:"sealed,omitempty"`
	HookSealed   string `json:"hookSealed,omitempty"`
	StatusSealed string `json:"statusSealed,omitempty"`
	HasSecret    bool   `json:"hasSecret"`
	HasStatus    bool   `json:"hasStatusToken"`
}

func view(r Repo) RepoView {
	return RepoView{Repo: r, HasSecret: r.Sealed != "", HasStatus: r.StatusSealed != "" || r.Auth == AuthToken}
}

func sortNewest(d []Deploy) {
	sort.Slice(d, func(i, j int) bool { return d[i].CreatedAt.After(d[j].CreatedAt) })
}

func (m *Module) Routes(r chi.Router) {
	// Webhooks from Git hosts: no login, the secret proves the sender.
	r.Post("/hooks/repos/{id}", api.Handler(m.handleHook))
	m.accountRoutes(r)
	r.Route("/repos", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.With(authz.Require(pods.ActView, authz.Any)).Get("/", api.Handler(m.handleList))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Post("/", api.Handler(m.handleCreate))
		r.With(authz.Require(pods.ActView, authz.Any)).Get("/{id}", api.Handler(m.handleGet))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Patch("/{id}", api.Handler(m.handleUpdate))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Delete("/{id}", api.Handler(m.handleDelete))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Post("/{id}/deploy", api.Handler(m.handleDeploy))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Get("/{id}/hook", api.Handler(m.handleHookInfo))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Post("/{id}/hook", api.Handler(m.handleHookInfo))
		r.With(authz.Require(pods.ActView, authz.Any)).Get("/{id}/deploys", api.Handler(m.handleDeploys))
		r.With(authz.Require(pods.ActView, authz.Any)).Get("/{id}/deploys/{did}", api.Handler(m.handleDeployGet))
		r.With(authz.Require(pods.ActLogs, authz.Any)).Get("/{id}/deploys/{did}/log", api.Handler(m.handleLog))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Post("/{id}/deploys/{did}/cancel", api.Handler(m.handleCancel))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Post("/{id}/deploys/{did}/rollback", api.Handler(m.handleRollback))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Post("/{id}/deploys/{did}/approve", api.Handler(m.handleApprove))
	})
}

func (m *Module) handleList(w http.ResponseWriter, _ *http.Request) error {
	all, err := m.repos.List()
	if err != nil {
		return err
	}
	out := make([]RepoView, 0, len(all))
	for _, r := range all {
		out = append(out, view(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	api.JSON(w, http.StatusOK, map[string]any{"repos": out})
	return nil
}

func (m *Module) get(r *http.Request) (Repo, error) {
	repo, ok, err := m.repos.Get(chi.URLParam(r, "id"))
	if err != nil {
		return Repo{}, err
	}
	if !ok {
		return Repo{}, api.ErrNotFound
	}
	return repo, nil
}

func (m *Module) handleGet(w http.ResponseWriter, r *http.Request) error {
	repo, err := m.get(r)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusOK, map[string]any{"repo": view(repo)})
	return nil
}

// Input creates or changes a repo. Secret is a token (auth token); for auth
// ssh a deploy key is generated unless one is given.
type Input struct {
	Repo
	Secret       string  `json:"secret,omitempty"`
	NewKey       bool    `json:"newKey,omitempty"`       // generate a new deploy key
	ResetHostKey bool    `json:"resetHostKey,omitempty"` // trust the SSH host key seen next
	StatusToken  *string `json:"statusToken,omitempty"`  // API token for commit statuses ("" removes it)
	Deploy       *bool   `json:"deploy,omitempty"`       // deploy right after creating (default true)
	// Shown by GET; ignored when sent back.
	HasSecret bool `json:"hasSecret,omitempty"`
	HasStatus bool `json:"hasStatusToken,omitempty"`
}

func (m *Module) seal(r *Repo, secret string) error {
	s, err := m.c.Keys.Seal([]byte(secret), []byte("repo:"+r.ID))
	if err != nil {
		return err
	}
	r.Sealed = s
	return nil
}

// resolveNode accepts a server name or id ("" picks this server).
func (m *Module) resolveNode(ref string) (string, error) {
	if ref == "" {
		return m.c.NodeID, nil
	}
	if m.nodes != nil {
		for _, n := range m.nodes.List() {
			if n.ID == ref || strings.EqualFold(n.Name, ref) {
				return n.ID, nil
			}
		}
	}
	return "", api.BadRequest("unknown server %q", ref)
}

func (m *Module) handleCreate(w http.ResponseWriter, r *http.Request) error {
	var in Input
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	out, err := m.Connect(in, authz.From(r.Context()).UserID)
	if err != nil {
		return err
	}
	m.c.Audit(r, "repo.create", out.Repo.ID, map[string]any{"url": out.Repo.URL, "kind": out.Repo.Kind, "account": out.Repo.Account})
	api.JSON(w, http.StatusCreated, map[string]any{"repo": out.Repo, "deploy": out.Deploy, "hookNote": out.HookNote})
	return nil
}

// Connected is a newly connected repository and its first deploy (if any).
type Connected struct {
	Repo   RepoView `json:"repo"`
	Deploy *Deploy  `json:"deploy"`
	// HookNote says why an account's repository got no webhook.
	HookNote string `json:"hookNote,omitempty"`
}

// Connect connects a repository on behalf of user by (and deploys it unless
// in.Deploy is false). Imports from other platforms use it too.
func (m *Module) Connect(in Input, by string) (*Connected, error) {
	repo := in.Repo
	repo.ID = strings.ToLower(strings.TrimSpace(repo.ID))
	repo.RemoteHook, repo.Provider = 0, ""
	if repo.Account != "" || repo.Auth == AuthAccount {
		// From a connected account: it names the repository (owner/name)
		// and supplies the address and credentials.
		if !api.ValidName(repo.ID) {
			return nil, api.BadRequest("name must be lowercase letters, digits and '-' (it becomes the project name)")
		}
		if _, err := m.fromAccount(context.Background(), &repo, repo.Account, repo.Remote); err != nil {
			return nil, err
		}
	}
	if err := repo.normalize(); err != nil {
		return nil, err
	}
	if _, ok, _ := m.repos.Get(repo.ID); ok {
		return nil, api.Conflict("a repository named %q is already connected", repo.ID)
	}
	// A project file names its own project, which may well exist already.
	if _, ok := m.pm.GetProject(repo.ID); ok && repo.Kind != KindConfig {
		return nil, api.Conflict("a project named %q exists already; choose another name", repo.ID)
	}
	node, err := m.resolveNode(repo.Node)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	repo.Node, repo.CreatedAt, repo.UpdatedAt, repo.CreatedBy = node, now, now, by
	repo.Sealed, repo.PublicKey, repo.HostKey, repo.Last = "", "", "", nil
	switch repo.Auth {
	case AuthToken:
		if in.Secret == "" {
			return nil, api.BadRequest("an access token is required for token auth")
		}
		if err := m.seal(&repo, in.Secret); err != nil {
			return nil, err
		}
	case AuthSSH:
		priv, pub := in.Secret, ""
		if priv == "" {
			if priv, pub, err = newDeployKey("cloudify-" + repo.ID); err != nil {
				return nil, err
			}
		}
		repo.PublicKey = pub
		if err := m.seal(&repo, priv); err != nil {
			return nil, err
		}
	}
	repo.HookSealed, repo.StatusSealed = "", ""
	if repo.AutoDeploy || repo.Account != "" {
		if err := m.newHookSecret(&repo); err != nil {
			return nil, err
		}
	}
	if err := m.repos.Put(repo.ID, repo); err != nil {
		return nil, err
	}
	out := &Connected{Repo: view(repo)}
	if repo.Account != "" {
		// Pushes and pull requests reach Cloudify without copying a webhook.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		note, err := m.ensureHook(ctx, &repo)
		cancel()
		if err != nil {
			note = err.Error()
		}
		out.Repo, out.HookNote = view(repo), note
	}
	// With a new deploy key, the first deploy waits until the key is added.
	if (in.Deploy == nil || *in.Deploy) && !(repo.Auth == AuthSSH && repo.PublicKey != "") {
		d, err := m.newDeploy(repo, "", "manual", by)
		if err != nil {
			return nil, err
		}
		out.Deploy = &d
	}
	return out, nil
}

func (m *Module) handleUpdate(w http.ResponseWriter, r *http.Request) error {
	cur, err := m.get(r)
	if err != nil {
		return err
	}
	var in Input
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	next := in.Repo
	next.ID, next.CreatedAt, next.CreatedBy, next.Last = cur.ID, cur.CreatedAt, cur.CreatedBy, cur.Last
	next.Sealed, next.PublicKey, next.HostKey = cur.Sealed, cur.PublicKey, cur.HostKey
	next.HookSealed, next.Provider, next.StatusSealed = cur.HookSealed, cur.Provider, cur.StatusSealed
	next.Account, next.Remote, next.RemoteID, next.Installation, next.RemoteHook = cur.Account, cur.Remote, cur.RemoteID, cur.Installation, cur.RemoteHook
	if next.Auth == "" {
		next.Auth = cur.Auth
	}
	if cur.Auth == AuthAccount {
		// The account supplies the address and credentials.
		if next.Auth != AuthAccount || (next.URL != "" && next.URL != cur.URL) {
			return api.BadRequest("a repository added from an account keeps its address and login; connect it again to change them")
		}
		next.URL = cur.URL
	} else if next.Auth == AuthAccount {
		return api.BadRequest("add the repository from the account instead (it becomes a new connection)")
	}
	if next.Environment == "" {
		next.Environment = cur.Environment
	}
	if next.Environment != cur.Environment {
		return api.BadRequest("the environment cannot change; connect the repository again under a new name")
	}
	if err := next.normalize(); err != nil {
		return err
	}
	if next.Node, err = m.resolveNode(next.Node); err != nil {
		return err
	}
	if next.Node == "" {
		next.Node = cur.Node
	}
	if next.Auth != cur.Auth {
		next.Sealed, next.PublicKey, next.HostKey = "", "", ""
	}
	switch next.Auth {
	case AuthAccount:
		next.Sealed = ""
	case AuthToken:
		if in.Secret != "" {
			if err := m.seal(&next, in.Secret); err != nil {
				return err
			}
		} else if next.Sealed == "" {
			return api.BadRequest("an access token is required for token auth")
		}
	case AuthSSH:
		if in.NewKey || next.Sealed == "" {
			priv, pub, err := newDeployKey("cloudify-" + next.ID)
			if err != nil {
				return err
			}
			next.PublicKey = pub
			if err := m.seal(&next, priv); err != nil {
				return err
			}
		}
	default:
		next.Sealed = ""
	}
	if in.ResetHostKey {
		next.HostKey = ""
	}
	if in.StatusToken != nil {
		next.StatusSealed = ""
		if *in.StatusToken != "" {
			s, err := m.c.Keys.Seal([]byte(*in.StatusToken), []byte("repo-status:"+next.ID))
			if err != nil {
				return err
			}
			next.StatusSealed = s
		}
	}
	if next.AutoDeploy && next.HookSealed == "" {
		if err := m.newHookSecret(&next); err != nil {
			return err
		}
	}
	// Whoever changes a repository becomes the one its deploys run as.
	next.CreatedBy = authz.From(r.Context()).UserID
	next.UpdatedAt = time.Now().UTC()
	if err := m.repos.Put(next.ID, next); err != nil {
		return err
	}
	m.c.Audit(r, "repo.update", next.ID, nil)
	api.JSON(w, http.StatusOK, map[string]any{"repo": view(next)})
	return nil
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) error {
	repo, err := m.get(r)
	if err != nil {
		return err
	}
	pr := authz.From(r.Context())
	deletePods := r.URL.Query().Get("pods") == "delete"
	if deletePods {
		for _, p := range m.pm.List() {
			if p.Project == repo.ID && p.Environment == repo.Environment {
				if !pr.Can(pods.ActDelete, p.Resource()) {
					return api.ErrForbidden
				}
			}
		}
		for _, p := range m.pm.List() {
			if p.Project == repo.ID && p.Environment == repo.Environment {
				_ = m.pm.Delete(p.Name)
			}
		}
		_ = store.NewCollection[map[string]any](m.c.Store, "stacks").Delete(repo.ID + "." + repo.Environment)
		// The project goes too once nothing else is in it.
		left := false
		for _, p := range m.pm.List() {
			left = left || p.Project == repo.ID
		}
		if !left {
			_ = store.NewCollection[map[string]any](m.c.Store, "projects").Delete(repo.ID)
		}
	}
	all, _ := m.deploys.FindBy("repo", repo.ID)
	for _, d := range all {
		if !d.Done() {
			_, _ = m.deploys.PatchLive(d.ID, map[string]any{"state": StateCancelled})
			m.cancelLocal(d.ID)
		}
	}
	if err := m.repos.Delete(repo.ID); err != nil {
		return err
	}
	if repo.RemoteHook != 0 {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		m.dropHook(ctx, repo)
		cancel()
	}
	if deletePods {
		// Images go when no pod uses them any more.
		go func() {
			time.Sleep(time.Minute)
			for _, d := range all {
				_ = m.deploys.Delete(d.ID)
			}
			if jobs, ok := m.pm.JobRuntime(); ok {
				for _, d := range all {
					for _, ref := range d.Images {
						_ = jobs.RemoveImage(m.cctx(), ref)
					}
				}
			}
		}()
	}
	m.c.Audit(r, "repo.delete", repo.ID, map[string]any{"pods": deletePods})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (m *Module) handleDeploy(w http.ResponseWriter, r *http.Request) error {
	repo, err := m.get(r)
	if err != nil {
		return err
	}
	var in struct {
		Branch string `json:"branch"`
	}
	if r.ContentLength > 0 {
		if err := api.Decode(r, &in); err != nil {
			return err
		}
	}
	if in.Branch != "" && !refRe.MatchString(in.Branch) {
		return api.BadRequest("branch %q is not valid", in.Branch)
	}
	d, err := m.newDeploy(repo, in.Branch, "manual", authz.From(r.Context()).UserID)
	if err != nil {
		return err
	}
	m.c.Audit(r, "repo.deploy", repo.ID, map[string]any{"deploy": d.ID})
	api.JSON(w, http.StatusAccepted, map[string]any{"deploy": d})
	return nil
}

func (m *Module) handleDeploys(w http.ResponseWriter, r *http.Request) error {
	repo, err := m.get(r)
	if err != nil {
		return err
	}
	all, err := m.deploys.FindBy("repo", repo.ID)
	if err != nil {
		return err
	}
	sortNewest(all)
	if len(all) > 50 {
		all = all[:50]
	}
	api.JSON(w, http.StatusOK, map[string]any{"deploys": all})
	return nil
}

func (m *Module) deploy(r *http.Request) (Deploy, error) {
	d, ok, err := m.deploys.Get(chi.URLParam(r, "did"))
	if err != nil {
		return Deploy{}, err
	}
	if !ok || d.Repo != chi.URLParam(r, "id") {
		return Deploy{}, api.ErrNotFound
	}
	return d, nil
}

func (m *Module) handleDeployGet(w http.ResponseWriter, r *http.Request) error {
	d, err := m.deploy(r)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusOK, map[string]any{"deploy": d})
	return nil
}

// forward hands a request to the server that builds a deploy; true if done.
func (m *Module) forward(w http.ResponseWriter, r *http.Request, node string) (bool, error) {
	if node == m.c.NodeID {
		return false, nil
	}
	if m.pm == nil || m.pm.Forwarder == nil {
		return false, api.E(http.StatusServiceUnavailable, "node_unreachable", "the build runs on a server that is not reachable")
	}
	m.pm.Forwarder.Forward(w, r, node)
	return true, nil
}

// handleLog returns the log from a byte offset. Headers: X-Log-Offset (the
// next offset) and X-Done (the deploy has finished).
func (m *Module) handleLog(w http.ResponseWriter, r *http.Request) error {
	d, err := m.deploy(r)
	if err != nil {
		return err
	}
	if done, err := m.forward(w, r, d.Node); done || err != nil {
		return err
	}
	offset, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	var buf []byte
	for _, p := range []string{m.logPath(d.ID), m.logPath(d.ID) + ".build"} {
		if b, err := os.ReadFile(p); err == nil {
			buf = append(buf, b...)
		}
	}
	if offset < 0 || offset > int64(len(buf)) {
		offset = 0
	}
	chunk := buf[offset:]
	if len(chunk) > 1<<20 {
		chunk = chunk[:1<<20]
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Log-Offset", strconv.FormatInt(offset+int64(len(chunk)), 10))
	cur, _, _ := m.deploys.Get(d.ID)
	w.Header().Set("X-Done", strconv.FormatBool(cur.Done()))
	w.Header().Set("X-State", cur.State)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(chunk)
	return nil
}

func (m *Module) cancelLocal(id string) {
	m.mu.Lock()
	c := m.cancels[id]
	m.mu.Unlock()
	if c != nil {
		c()
	}
}

func (m *Module) handleCancel(w http.ResponseWriter, r *http.Request) error {
	d, err := m.deploy(r)
	if err != nil {
		return err
	}
	if d.Done() {
		return api.Conflict("the deploy has already finished (%s)", d.State)
	}
	if d.State == StateQueued || d.State == StateAwaiting {
		m.finish(d, StateCancelled, "cancelled")
		api.JSON(w, http.StatusOK, map[string]any{"ok": true})
		return nil
	}
	if done, err := m.forward(w, r, d.Node); done || err != nil {
		return err
	}
	_, _ = m.deploys.PatchLive(d.ID, map[string]any{"state": StateCancelled})
	m.cancelLocal(d.ID)
	api.JSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// handleRollback deploys an earlier deploy's images again.
func (m *Module) handleRollback(w http.ResponseWriter, r *http.Request) error {
	repo, err := m.get(r)
	if err != nil {
		return err
	}
	src, err := m.deploy(r)
	if err != nil {
		return err
	}
	if len(src.Images) == 0 || (src.State != StateLive && src.State != StateSuperseded) {
		return api.BadRequest("only a deploy that went live can be rolled back to")
	}
	if !m.kept(repo.ID)[firstImage(src.Images)] {
		return api.BadRequest("the images of that deploy are gone (only the last %d good deploys keep theirs); deploy that commit again", KeepImages)
	}
	source := src.Source
	d := Deploy{ID: ids.New(), Repo: repo.ID, Node: repo.Node, Branch: src.Branch, Commit: src.Commit, Message: "Rollback: " + src.Message,
		Author: src.Author, Kind: src.Kind, Trigger: "rollback", By: authz.From(r.Context()).UserID, State: StateQueued,
		Images: src.Images, RollbackOf: src.ID, Environment: src.Environment, PR: src.PR, CreatedAt: time.Now().UTC()}
	if source != "" {
		// The sealed source is bound to the original deploy id; reseal it for this one.
		if b, err := m.c.Keys.Open(source, []byte("deploy-src:"+src.ID)); err == nil {
			if s, err := m.c.Keys.Seal(b, []byte("deploy-src:"+src.ID)); err == nil {
				d.Source = s
			}
		}
	}
	if err := m.deploys.Put(d.ID, d); err != nil {
		return err
	}
	if repo.Node == m.c.NodeID {
		m.Kick()
	}
	m.c.Audit(r, "repo.rollback", repo.ID, map[string]any{"to": src.ID})
	api.JSON(w, http.StatusAccepted, map[string]any{"deploy": d})
	return nil
}

// handleApprove builds a fork's pull request: exactly the commit that waits.
func (m *Module) handleApprove(w http.ResponseWriter, r *http.Request) error {
	repo, err := m.get(r)
	if err != nil {
		return err
	}
	d, err := m.deploy(r)
	if err != nil {
		return err
	}
	if d.State != StateAwaiting {
		return api.Conflict("the deploy is not waiting for approval (%s)", d.State)
	}
	if !repo.Previews {
		return api.Conflict("previews are off for %s; turn them on first", repo.ID)
	}
	if b := m.forkBlocker(repo); b != "" {
		return api.Conflict("%s", b)
	}
	if d.Ref == "" || !shaRe.MatchString(d.Commit) {
		return api.Conflict("the deploy names no commit to build")
	}
	who := authz.From(r.Context()).UserID
	now := time.Now().UTC()
	// Compare and set: only while it still waits here. The write is dated
	// just after the waiting state, so a cancel (the pull request closed, a
	// newer push) written anywhere at about the same time wins.
	m.approveMu.Lock()
	old, _ := json.Marshal(StateAwaiting)
	n, err := m.c.Store.SwapFields([]store.Swap{{Col: "repo_deploys", ID: d.ID, Field: "state", Old: old, New: StateQueued}})
	m.approveMu.Unlock()
	if err != nil {
		return err
	}
	if n == 0 {
		return api.Conflict("the deploy is no longer waiting for approval (the pull request was closed or got a newer commit)")
	}
	_, _ = m.deploys.PatchLive(d.ID, map[string]any{"by": who, "approvedBy": who, "approvedAt": now})
	d.State, d.By, d.ApprovedBy, d.ApprovedAt = StateQueued, who, who, now
	_, _ = m.repos.PatchLive(repo.ID, map[string]any{"last": Summary{ID: d.ID, State: StateQueued, Commit: d.Commit, At: now}})
	if d.Node == m.c.NodeID {
		m.Kick()
	}
	m.c.Audit(r, "repo.approve", repo.ID, map[string]any{"deploy": d.ID, "pr": d.PR, "commit": d.Commit, "fork": d.Fork})
	api.JSON(w, http.StatusOK, map[string]any{"deploy": d})
	return nil
}

func firstImage(m map[string]string) string {
	for _, k := range sortedKeys(m) {
		return m[k]
	}
	return ""
}
