package pods

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/store"
)

// Project groups pods. Each environment (production, staging, ...) is its
// own private network: its pods reach each other by name and share the
// project's variables; nothing outside the environment can reach them except
// through endpoints.
type Project struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Description  string   `json:"description,omitempty"`
	Environments []string `json:"environments"`
	// Variables are shared environment variables: "*" applies to every
	// environment, other keys to one environment. A pod's own env wins.
	Variables map[string]map[string]string `json:"variables,omitempty"`
	CreatedAt time.Time                    `json:"createdAt"`
	CreatedBy string                       `json:"createdBy,omitempty"`
	UpdatedAt time.Time                    `json:"updatedAt"`
}

func (p *Project) hasEnv(env string) bool {
	for _, e := range p.Environments {
		if e == env {
			return true
		}
	}
	return false
}

// env returns the shared variables for one environment.
func (p *Project) env(env string) map[string]string {
	out := map[string]string{}
	for k, v := range p.Variables["*"] {
		out[k] = v
	}
	for k, v := range p.Variables[env] {
		out[k] = v
	}
	return out
}

func (m *Module) projects() store.Collection[Project] {
	return store.NewCollection[Project](m.c.Store, "projects")
}

// GetProject returns a project.
func (m *Module) GetProject(id string) (Project, bool) {
	p, ok, _ := m.projects().Get(id)
	return p, ok
}

// checkProject validates a spec's project membership.
func (m *Module) checkProject(s *Spec) error {
	if s.Project == "" {
		return nil
	}
	pr, ok := m.GetProject(s.Project)
	if !ok {
		return api.BadRequest("no project %q (create it first)", s.Project)
	}
	if !pr.hasEnv(s.Environment) {
		return api.BadRequest("project %s has no environment %q (it has %s)", s.Project, s.Environment, strings.Join(pr.Environments, ", "))
	}
	return nil
}

// projectEnv merges a pod's project variables under its own env.
func (m *Module) projectEnv(p *Pod) map[string]string {
	if p.Project == "" {
		return p.Env
	}
	pr, ok := m.GetProject(p.Project)
	if !ok {
		return p.Env
	}
	env := pr.env(p.Environment)
	if len(env) == 0 {
		return p.Env
	}
	for k, v := range p.Env {
		env[k] = v
	}
	return env
}

// ---- API ----

func (m *Module) projectRoutes(r chi.Router) {
	r.Route("/projects", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleProjects))
		r.With(authz.Require(ActCreate, authz.Any)).Post("/", api.Handler(m.handleCreateProject))
		r.Get("/{project}", api.Handler(m.handleProject))
		r.With(authz.Require(ActManage, authz.Any)).Patch("/{project}", api.Handler(m.handleUpdateProject))
		r.With(authz.Require(ActDelete, authz.Any)).Delete("/{project}", api.Handler(m.handleDeleteProject))
		r.With(authz.Require(ActCreate, authz.Any)).Post("/{project}/environments", api.Handler(m.handleAddEnvironment))
		r.With(authz.Require(ActDelete, authz.Any)).Delete("/{project}/environments/{env}", api.Handler(m.handleDeleteEnvironment))
		r.With(authz.Require(ActManage, authz.Any)).Post("/{project}/{action:start|stop|restart}", api.Handler(m.handleProjectAction))
	})
}

// ProjectView is a project with its pods, as the caller may see them.
type ProjectView struct {
	Project
	Pods []View `json:"pods"`
}

func (m *Module) visiblePods(r *http.Request, project string) []View {
	p := authz.From(r.Context())
	out := []View{}
	for _, pod := range m.List() {
		if pod.Project == project && p.Can(ActView, pod.Resource()) {
			out = append(out, m.view(pod))
		}
	}
	return out
}

func (m *Module) handleProjects(w http.ResponseWriter, r *http.Request) error {
	l, _ := m.projects().List()
	sort.Slice(l, func(i, j int) bool { return l[i].Name < l[j].Name })
	out := make([]ProjectView, 0, len(l))
	pr := authz.From(r.Context())
	for _, p := range l {
		pods := m.visiblePods(r, p.ID)
		if len(pods) == 0 && !pr.CanAny(ActCreate) {
			continue
		}
		out = append(out, ProjectView{Project: p, Pods: pods})
	}
	api.OK(w, map[string]any{"projects": out})
	return nil
}

func (m *Module) handleProject(w http.ResponseWriter, r *http.Request) error {
	p, ok := m.GetProject(chi.URLParam(r, "project"))
	if !ok {
		return api.ErrNotFound
	}
	api.OK(w, map[string]any{"project": ProjectView{Project: p, Pods: m.visiblePods(r, p.ID)}})
	return nil
}

// ProjectInput creates or changes a project.
type ProjectInput struct {
	ID           string                       `json:"id"`
	Name         *string                      `json:"name"`
	Description  *string                      `json:"description"`
	Environments []string                     `json:"environments"`
	Variables    map[string]map[string]string `json:"variables"`
}

func validVariables(vars map[string]map[string]string, envs []string) error {
	for env, kv := range vars {
		if env != "*" {
			found := false
			for _, e := range envs {
				found = found || e == env
			}
			if !found {
				return api.BadRequest("variables for unknown environment %q", env)
			}
		}
		for k := range kv {
			if k == "" || strings.ContainsAny(k, "= \t\n") {
				return api.BadRequest("invalid variable name %q", k)
			}
		}
	}
	return nil
}

func (m *Module) handleCreateProject(w http.ResponseWriter, r *http.Request) error {
	var in ProjectInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	id := strings.ToLower(strings.TrimSpace(in.ID))
	if !api.ValidName(id) {
		return api.BadRequest("project id must be a DNS label (lowercase letters, digits and '-')")
	}
	if _, exists := m.GetProject(id); exists {
		return api.Conflict("project %s already exists", id)
	}
	envs := in.Environments
	if len(envs) == 0 {
		envs = []string{DefaultEnvironment}
	}
	for i, e := range envs {
		envs[i] = strings.ToLower(strings.TrimSpace(e))
		if !api.ValidName(envs[i]) {
			return api.BadRequest("environment %q must be a DNS label", e)
		}
	}
	if err := validVariables(in.Variables, envs); err != nil {
		return err
	}
	now := time.Now().UTC()
	p := Project{ID: id, Name: id, Environments: envs, Variables: in.Variables, CreatedAt: now, UpdatedAt: now, CreatedBy: authz.From(r.Context()).UserID}
	if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
		p.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		p.Description = strings.TrimSpace(*in.Description)
	}
	if err := m.projects().Put(p.ID, p); err != nil {
		return err
	}
	m.c.Audit(r, "project.create", "project:"+p.ID, nil)
	api.JSON(w, http.StatusCreated, map[string]any{"project": ProjectView{Project: p, Pods: []View{}}})
	return nil
}

func (m *Module) handleUpdateProject(w http.ResponseWriter, r *http.Request) error {
	p, ok := m.GetProject(chi.URLParam(r, "project"))
	if !ok {
		return api.ErrNotFound
	}
	var in ProjectInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if in.Name != nil {
		if n := strings.TrimSpace(*in.Name); n != "" {
			p.Name = n
		}
	}
	if in.Description != nil {
		p.Description = strings.TrimSpace(*in.Description)
	}
	var changedEnvs []string
	if in.Variables != nil {
		if err := validVariables(in.Variables, p.Environments); err != nil {
			return err
		}
		for _, env := range p.Environments {
			old, nw := p.env(env), (&Project{Variables: in.Variables}).env(env)
			if !sameMap(old, nw) {
				changedEnvs = append(changedEnvs, env)
			}
		}
		p.Variables = in.Variables
	}
	p.UpdatedAt = time.Now().UTC()
	if err := m.projects().Put(p.ID, p); err != nil {
		return err
	}
	// Pods pick up changed variables when they restart: restart them now.
	restarted := 0
	for _, env := range changedEnvs {
		for _, pod := range m.List() {
			if pod.Project == p.ID && pod.Environment == env && pod.Desired == DesiredRunning {
				if ok, _ := m.pods.PatchLive(pod.Name, map[string]any{"generation": int64(m.c.Store.Clock().Now()), "updatedAt": time.Now().UTC()}); ok {
					restarted++
				}
			}
		}
	}
	if restarted > 0 {
		m.Kick()
	}
	m.c.Audit(r, "project.update", "project:"+p.ID, map[string]any{"restarted": restarted})
	api.OK(w, map[string]any{"project": ProjectView{Project: p, Pods: m.visiblePods(r, p.ID)}, "restarted": restarted})
	return nil
}

func sameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func (m *Module) handleDeleteProject(w http.ResponseWriter, r *http.Request) error {
	p, ok := m.GetProject(chi.URLParam(r, "project"))
	if !ok {
		return api.ErrNotFound
	}
	var members []Pod
	for _, pod := range m.List() {
		if pod.Project == p.ID {
			members = append(members, pod)
		}
	}
	if len(members) > 0 && r.URL.Query().Get("pods") != "delete" {
		return api.E(http.StatusConflict, "not_empty", "project %s has %d pods; delete them too with ?pods=delete", p.ID, len(members))
	}
	pr := authz.From(r.Context())
	for _, pod := range members {
		if !pr.Can(ActDelete, pod.Resource()) {
			return api.ErrForbidden
		}
	}
	for _, pod := range members {
		if err := m.pods.Delete(pod.Name); err != nil {
			return err
		}
	}
	if err := m.projects().Delete(p.ID); err != nil {
		return err
	}
	m.Kick()
	m.c.Audit(r, "project.delete", "project:"+p.ID, map[string]any{"pods": len(members)})
	api.OK(w, map[string]any{"ok": true, "deletedPods": len(members)})
	return nil
}

// handleAddEnvironment adds an environment, optionally with copies of
// another environment's pods (settings only; their data starts empty).
func (m *Module) handleAddEnvironment(w http.ResponseWriter, r *http.Request) error {
	p, ok := m.GetProject(chi.URLParam(r, "project"))
	if !ok {
		return api.ErrNotFound
	}
	var in struct {
		Name string `json:"name"`
		From string `json:"from,omitempty"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	env := strings.ToLower(strings.TrimSpace(in.Name))
	if !api.ValidName(env) {
		return api.BadRequest("environment must be a DNS label")
	}
	if p.hasEnv(env) {
		return api.Conflict("project %s already has environment %s", p.ID, env)
	}
	if in.From != "" && !p.hasEnv(in.From) {
		return api.BadRequest("no environment %q to copy from", in.From)
	}
	p.Environments = append(p.Environments, env)
	if vars, ok := p.Variables[in.From]; ok && in.From != "" {
		if p.Variables == nil {
			p.Variables = map[string]map[string]string{}
		}
		cp := map[string]string{}
		for k, v := range vars {
			cp[k] = v
		}
		p.Variables[env] = cp
	}
	p.UpdatedAt = time.Now().UTC()
	if err := m.projects().Put(p.ID, p); err != nil {
		return err
	}
	var created []string
	if in.From != "" {
		by := authz.From(r.Context()).UserID
		for _, src := range m.List() {
			if src.Project != p.ID || src.Environment != in.From {
				continue
			}
			if err := CheckAdvanced(authz.From(r.Context()), nil, src.Advanced); err != nil {
				return err
			}
			spec := specOf(src)
			spec.Name = envPodName(src, env)
			spec.Environment = env
			spec.Node = ""
			if _, err := m.Create(spec, by); err != nil {
				return api.E(http.StatusConflict, "copy_failed", "copying %s: %s", src.Name, err.Error())
			}
			created = append(created, spec.Name)
		}
	}
	m.c.Audit(r, "project.environment.add", "project:"+p.ID, map[string]any{"environment": env, "from": in.From, "pods": len(created)})
	api.JSON(w, http.StatusCreated, map[string]any{"project": ProjectView{Project: p, Pods: m.visiblePods(r, p.ID)}, "created": created})
	return nil
}

// envPodName names the copy of a pod in another environment.
func envPodName(src Pod, env string) string {
	base := src.Name
	if strings.HasSuffix(base, "-"+src.Environment) {
		base = strings.TrimSuffix(base, "-"+src.Environment)
	}
	name := base + "-" + env
	if len(name) > 63 {
		name = name[:63]
	}
	return strings.TrimRight(name, "-")
}

// specOf turns a pod back into an editable spec.
func specOf(p Pod) Spec {
	start := p.Desired == DesiredRunning
	return Spec{Name: p.Name, Description: p.Description, Isolation: p.Isolation, Image: p.Image, Command: p.Command, WorkingDir: p.WorkingDir,
		Entrypoint: p.Entrypoint, Args: p.Args, User: p.User, Files: p.Files, ShmMB: p.ShmMB, Advanced: p.Advanced,
		Env: p.Env, CPU: p.CPU, MemoryMB: p.MemoryMB, DiskGB: p.DiskGB, Volumes: p.Volumes, Ports: p.Ports, Secrets: p.Secrets,
		Restart: p.Restart, Labels: p.Labels, Project: p.Project, Environment: p.Environment, Aliases: append([]string(nil), p.Aliases...),
		Snapshots: p.Snapshots, HealthCheck: p.HealthCheck, Template: p.Template, TemplateParams: p.TemplateParams, Start: &start}
}

func (m *Module) handleDeleteEnvironment(w http.ResponseWriter, r *http.Request) error {
	p, ok := m.GetProject(chi.URLParam(r, "project"))
	if !ok {
		return api.ErrNotFound
	}
	env := chi.URLParam(r, "env")
	if !p.hasEnv(env) {
		return api.ErrNotFound
	}
	if len(p.Environments) == 1 {
		return api.BadRequest("a project needs at least one environment; delete the project instead")
	}
	var members []Pod
	for _, pod := range m.List() {
		if pod.Project == p.ID && pod.Environment == env {
			members = append(members, pod)
		}
	}
	if len(members) > 0 && r.URL.Query().Get("pods") != "delete" {
		return api.E(http.StatusConflict, "not_empty", "environment %s has %d pods; delete them too with ?pods=delete", env, len(members))
	}
	pr := authz.From(r.Context())
	for _, pod := range members {
		if !pr.Can(ActDelete, pod.Resource()) {
			return api.ErrForbidden
		}
	}
	for _, pod := range members {
		_ = m.pods.Delete(pod.Name)
	}
	envs := p.Environments[:0]
	for _, e := range p.Environments {
		if e != env {
			envs = append(envs, e)
		}
	}
	p.Environments = envs
	delete(p.Variables, env)
	p.UpdatedAt = time.Now().UTC()
	if err := m.projects().Put(p.ID, p); err != nil {
		return err
	}
	m.Kick()
	api.OK(w, map[string]any{"ok": true, "deletedPods": len(members)})
	return nil
}

// handleProjectAction starts, stops or restarts every pod of a project
// (or one environment of it) that the caller may manage.
func (m *Module) handleProjectAction(w http.ResponseWriter, r *http.Request) error {
	p, ok := m.GetProject(chi.URLParam(r, "project"))
	if !ok {
		return api.ErrNotFound
	}
	action := chi.URLParam(r, "action")
	env := r.URL.Query().Get("environment")
	pr := authz.From(r.Context())
	n := 0
	for _, pod := range m.List() {
		if pod.Project != p.ID || (env != "" && pod.Environment != env) || !pr.Can(ActManage, pod.Resource()) {
			continue
		}
		f := map[string]any{"updatedAt": time.Now().UTC()}
		switch action {
		case "start":
			f["desired"] = DesiredRunning
		case "stop":
			f["desired"] = DesiredStopped
		case "restart":
			f["desired"] = DesiredRunning
			f["generation"] = int64(m.c.Store.Clock().Now())
		}
		if ok, _ := m.pods.PatchLive(pod.Name, f); ok {
			n++
		}
	}
	m.Kick()
	api.OK(w, map[string]any{"ok": true, "pods": n})
	return nil
}

// networkGroups returns the pod addresses of each private network, cluster-wide.
func (m *Module) networkGroups() map[string][]string {
	out := map[string][]string{}
	for _, p := range m.List() {
		if k := p.NetworkKey(); k != "" && p.Status.IP != "" {
			out[k] = append(out[k], p.Status.IP)
		}
	}
	return out
}

// RemoveEnvironment deletes an environment and its pods (preview
// environments). The caller checks permissions.
func (m *Module) RemoveEnvironment(project, env string) (int, error) {
	p, ok := m.GetProject(project)
	if !ok || !p.hasEnv(env) {
		return 0, api.ErrNotFound
	}
	n := 0
	for _, pod := range m.List() {
		if pod.Project == p.ID && pod.Environment == env {
			if err := m.pods.Delete(pod.Name); err == nil {
				n++
			}
		}
	}
	if len(p.Environments) > 1 {
		envs := p.Environments[:0]
		for _, e := range p.Environments {
			if e != env {
				envs = append(envs, e)
			}
		}
		p.Environments = envs
		delete(p.Variables, env)
		p.UpdatedAt = time.Now().UTC()
		if err := m.projects().Put(p.ID, p); err != nil {
			return n, err
		}
	}
	m.Kick()
	return n, nil
}
