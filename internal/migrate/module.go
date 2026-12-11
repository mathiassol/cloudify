// Package migrate brings existing setups into Cloudify: Pterodactyl and
// Pelican eggs and servers, running Docker containers, and projects from
// other platforms (Coolify, Dokploy, CapRover, Portainer).
package migrate

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/builds"
	"github.com/mathiassol/cloudify/internal/compose"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
	"github.com/mathiassol/cloudify/internal/templates"
)

// Job is an import running on one server (it writes into pod volumes there).
type Job struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"` // pterodactyl | docker
	Node       string     `json:"node"`
	State      string     `json:"state"` // running | done | failed
	Steps      []Step     `json:"steps"`
	Pods       []string   `json:"pods,omitempty"`
	Error      string     `json:"error,omitempty"`
	CreatedBy  string     `json:"createdBy,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// Step is one item of a job (one server or container).
type Step struct {
	Name    string `json:"name"`
	State   string `json:"state"` // waiting | running | done | failed
	Message string `json:"message,omitempty"`
}

// Module implements core.Module.
type Module struct {
	c       *core.Core
	log     *slog.Logger
	pods    *pods.Module
	nodes   *nodes.Module
	tmpl    *templates.Module
	compose *compose.Module
	jobs    store.Collection[Job]
	mu      sync.Mutex
	// HTTP is used for other platforms' APIs (tests replace it).
	HTTP *http.Client
	// DockerAPI replaces the Docker socket (tests): http://host/v1.41.
	DockerAPI string
	// Endpoints publishes a port Docker published (set by the daemon).
	Endpoints func(ctx context.Context, host, pod string, p Publish, by string) error
	// HTTPEndpoint publishes a domain for an imported app (set by the daemon).
	HTTPEndpoint func(ctx context.Context, host, pod string, port int, by string) error
	// Builds connects Git repositories (imports of Git-deployed apps).
	Builds *builds.Module
}

func New() *Module { return &Module{HTTP: newHTTPClient(60 * time.Second)} }

func (m *Module) Name() string { return "migrate" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "migrate")
	m.pods, _ = c.Module("pods").(*pods.Module)
	m.nodes, _ = c.Module("nodes").(*nodes.Module)
	m.tmpl, _ = c.Module("templates").(*templates.Module)
	m.compose, _ = c.Module("compose").(*compose.Module)
	m.Builds, _ = c.Module("builds").(*builds.Module)
	m.jobs = store.NewCollection[Job](c.Store, "migrate_jobs")
	if m.pods == nil || m.nodes == nil {
		return fmt.Errorf("migrate needs the pods module")
	}
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	// Jobs cut off by a restart of this server failed.
	if l, err := m.jobs.List(); err == nil {
		for _, j := range l {
			if j.Node == m.c.NodeID && j.State == "running" {
				now := time.Now().UTC()
				_, _ = m.jobs.PatchLive(j.ID, map[string]any{"state": "failed", "error": "the server restarted during the import; run it again", "finishedAt": now})
			}
		}
	}
	return nil
}

func (m *Module) Stop(context.Context) error { return nil }

func (m *Module) Routes(r chi.Router) {
	r.Route("/migrate", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.With(authz.Require(templates.ActManage, authz.Any)).Post("/eggs", api.Handler(m.handleEgg))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Get("/jobs", api.Handler(m.handleJobs))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Get("/jobs/{id}", api.Handler(m.handleJob))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Post("/pterodactyl/scan", api.Handler(m.handlePteroScan))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Post("/pterodactyl/import", api.Handler(m.handlePteroImport))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Get("/docker", api.Handler(m.handleDockerScan))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Post("/docker/adopt", api.Handler(m.handleDockerAdopt))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Post("/platform/scan", api.Handler(m.handlePlatformScan))
		r.With(authz.Require(pods.ActCreate, authz.Any)).Post("/platform/import", api.Handler(m.handlePlatformImport))
	})
}

// ---- jobs ----

func (m *Module) newJob(kind string, by string, steps []string) Job {
	j := Job{ID: ids.Sortable(), Kind: kind, Node: m.c.NodeID, State: "running", CreatedBy: by, CreatedAt: time.Now().UTC()}
	for _, s := range steps {
		j.Steps = append(j.Steps, Step{Name: s, State: "waiting"})
	}
	_ = m.jobs.Put(j.ID, j)
	return j
}

func (m *Module) step(j *Job, i int, state, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j.Steps[i].State, j.Steps[i].Message = state, msg
	_, _ = m.jobs.PatchLive(j.ID, map[string]any{"steps": j.Steps})
}

func (m *Module) finish(j *Job, err error) {
	now := time.Now().UTC()
	f := map[string]any{"state": "done", "finishedAt": now, "pods": j.Pods}
	failed := false
	for _, s := range j.Steps {
		failed = failed || s.State == "failed"
	}
	if err != nil {
		f["state"], f["error"] = "failed", err.Error()
	} else if failed {
		f["state"], f["error"] = "failed", "some items could not be imported (see each one)"
	}
	_, _ = m.jobs.PatchLive(j.ID, f)
}

func (m *Module) handleJobs(w http.ResponseWriter, r *http.Request) error {
	l, _ := m.jobs.List()
	sort.Slice(l, func(i, j int) bool { return l[i].CreatedAt.After(l[j].CreatedAt) })
	if len(l) > 50 {
		l = l[:50]
	}
	if l == nil {
		l = []Job{}
	}
	api.OK(w, map[string]any{"jobs": l})
	return nil
}

func (m *Module) handleJob(w http.ResponseWriter, r *http.Request) error {
	j, ok, _ := m.jobs.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	api.OK(w, map[string]any{"job": j})
	return nil
}

// forward sends the request to node when that is not this server (imports
// write into pod volumes, which live on the pod's server).
func (m *Module) forward(w http.ResponseWriter, r *http.Request, node string) bool {
	if node == "" || node == m.c.NodeID {
		return false
	}
	if m.pods.Forwarder == nil {
		api.Fail(w, api.E(http.StatusServiceUnavailable, "node_unreachable", "that server is not reachable"))
		return true
	}
	m.pods.Forwarder.Forward(w, r, node)
	return true
}

// ---- eggs ----

func (m *Module) handleEgg(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		URL string `json:"url"`
		Egg string `json:"egg"` // the egg's JSON
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	raw := []byte(in.Egg)
	if in.URL != "" {
		b, err := m.fetch(r.Context(), in.URL)
		if err != nil {
			return api.BadRequest("could not download the egg: %v", err)
		}
		raw = b
	}
	egg, err := ParseEgg(raw)
	if err != nil {
		return api.BadRequest("%v", err)
	}
	src, err := EggTemplate(egg)
	if err != nil {
		return err
	}
	if m.tmpl == nil {
		return api.E(http.StatusServiceUnavailable, "unavailable", "templates are not available")
	}
	t, err := m.tmpl.SaveCustom(src, authz.From(r.Context()).UserID)
	if err != nil {
		return err
	}
	m.c.Audit(r, "template.egg_import", t.ID, map[string]any{"egg": egg.Name})
	api.JSON(w, http.StatusCreated, map[string]any{"template": t})
	return nil
}

// fetch downloads a small document (an egg) over HTTPS.
func (m *Module) fetch(ctx context.Context, url string) ([]byte, error) {
	if !strings.HasPrefix(url, "https://") {
		return nil, fmt.Errorf("use an https:// address")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("the address answered %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}
