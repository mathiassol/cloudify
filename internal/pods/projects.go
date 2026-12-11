package pods

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/pods/rt"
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

// parents lists the project resources a pod belongs to, so grants on a
// project or one of its environments cover the pod.
func (m *Module) parents(resource string) []string {
	name, ok := strings.CutPrefix(resource, "pod:")
	if !ok || name == "" || name == "*" {
		return nil
	}
	p, ok, _ := m.pods.Get(name)
	if !ok || p.Project == "" {
		return nil
	}
	return []string{authz.ProjectResource(p.Project, p.Environment), authz.ProjectResource(p.Project, "")}
}

func projectRes(r *http.Request) string { return authz.ProjectResource(chi.URLParam(r, "project"), "") }

func projectEnvRes(r *http.Request) string {
	return authz.ProjectResource(chi.URLParam(r, "project"), chi.URLParam(r, "env"))
}

// ---- API ----

func (m *Module) projectRoutes(r chi.Router) {
	r.Route("/projects", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleProjects))
		r.With(authz.Require(ActCreate, authz.Any)).Post("/", api.Handler(m.handleCreateProject))
		r.Get("/{project}", api.Handler(m.handleProject))
		r.With(authz.Require(ActManage, projectRes)).Patch("/{project}", api.Handler(m.handleUpdateProject))
		r.With(authz.Require(ActDelete, projectRes)).Delete("/{project}", api.Handler(m.handleDeleteProject))
		r.With(authz.Require(ActCreate, projectRes)).Post("/{project}/environments", api.Handler(m.handleAddEnvironment))
		r.With(authz.Require(ActDelete, projectEnvRes)).Delete("/{project}/environments/{env}", api.Handler(m.handleDeleteEnvironment))
		// Each pod is checked: someone with one environment can act on it.
		r.Post("/{project}/{action:start|stop|restart}", api.Handler(m.handleProjectAction))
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
		if len(pods) == 0 && !pr.Can(ActCreate, "*") && !m.projectGranted(pr, p) {
			continue
		}
		out = append(out, ProjectView{Project: visibleProject(pr, p, pods), Pods: pods})
	}
	api.OK(w, map[string]any{"projects": out})
	return nil
}

func (m *Module) handleProject(w http.ResponseWriter, r *http.Request) error {
	p, ok := m.GetProject(chi.URLParam(r, "project"))
	if !ok {
		return api.ErrNotFound
	}
	pr := authz.From(r.Context())
	pods := m.visiblePods(r, p.ID)
	if len(pods) == 0 && !pr.Can(ActCreate, "*") && !m.projectGranted(pr, p) {
		return api.ErrNotFound
	}
	api.OK(w, map[string]any{"project": ProjectView{Project: visibleProject(pr, p, pods), Pods: pods}})
	return nil
}

// visibleProject trims a project to the environments the caller may see,
// with only their variables: a grant on one environment must not show the
// variables (often secrets) of the others. Whoever has the whole project
// sees it all.
func visibleProject(pr *authz.Principal, p Project, pods []View) Project {
	whole := authz.ProjectResource(p.ID, "")
	if pr == nil {
		return Project{ID: p.ID, Name: p.Name}
	}
	if pr.Can(ActView, whole) || pr.Can(ActManage, whole) {
		return p
	}
	for _, g := range pr.Grants {
		if g.Resource != "*" && g.Resource != "" && authz.MatchResource(g.Resource, whole) {
			return p // some permission on the project itself
		}
	}
	podIn := map[string]bool{}
	for _, v := range pods {
		podIn[v.Environment] = true
	}
	sees := func(env string) bool {
		res := authz.ProjectResource(p.ID, env)
		if podIn[env] || pr.Can(ActView, res) || CanCreate(pr, p.ID, env) {
			return true
		}
		for _, g := range pr.Grants {
			if g.Resource != "*" && g.Resource != "" && authz.MatchResource(g.Resource, res) {
				return true
			}
		}
		return false
	}
	out := p
	out.Environments, out.Variables = []string{}, map[string]map[string]string{}
	for _, e := range p.Environments {
		if sees(e) {
			out.Environments = append(out.Environments, e)
			if v, ok := p.Variables[e]; ok {
				out.Variables[e] = v
			}
		}
	}
	// Shared variables reach every environment's pods.
	if v, ok := p.Variables["*"]; ok && len(out.Environments) > 0 {
		out.Variables["*"] = v
	}
	return out
}

// projectGranted reports whether the caller holds any permission on the
// project or one of its environments.
func (m *Module) projectGranted(pr *authz.Principal, p Project) bool {
	if pr == nil {
		return false
	}
	if pr.Owner {
		return true
	}
	res := []string{authz.ProjectResource(p.ID, "")}
	for _, e := range p.Environments {
		res = append(res, authz.ProjectResource(p.ID, e))
	}
	for _, g := range pr.Grants {
		for _, r := range res {
			if g.Resource != "*" && g.Resource != "" && authz.MatchResource(g.Resource, r) {
				return true
			}
		}
	}
	return false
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
		// Data copies the volumes too (each copy runs on its source's
		// server, and starts once its data is in).
		Data bool `json:"data,omitempty"`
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
	if in.Data && (in.From == "" || m.DataCopier == nil) {
		return api.BadRequest("copying data needs an environment to copy from")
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
	var copies []dataCopy
	if in.From != "" {
		by := authz.From(r.Context()).UserID
		var srcs []Pod
		names := map[string]string{} // source pod -> its copy
		for _, src := range m.List() {
			if src.Project == p.ID && src.Environment == in.From && src.ReplicaOf == "" {
				srcs = append(srcs, src)
				names[src.Name] = envPodName(src, env)
			}
		}
		for _, src := range srcs {
			if err := CheckAdvanced(authz.From(r.Context()), nil, src.Advanced); err != nil {
				return err
			}
			spec := specOf(src)
			spec.Name = names[src.Name]
			spec.Environment = env
			spec.Node = ""
			// Shared volumes point at the copy of their owner, not the original.
			spec.Volumes = append([]rt.Volume(nil), src.Volumes...)
			for i, v := range spec.Volumes {
				if n, ok := names[v.From]; ok {
					spec.Volumes[i].From = n
				}
			}
			if in.Data {
				spec.Node = src.Node
				start := false
				copies = append(copies, dataCopy{src: src.Name, dst: spec.Name, start: *spec.Start})
				spec.Start = &start
			}
			if _, err := m.Create(spec, by); err != nil {
				return api.E(http.StatusConflict, "copy_failed", "copying %s: %s", src.Name, err.Error())
			}
			created = append(created, spec.Name)
		}
	}
	if len(copies) > 0 {
		go m.copyEnvData(copies)
	}
	m.c.Audit(r, "project.environment.add", "project:"+p.ID, map[string]any{"environment": env, "from": in.From, "pods": len(created)})
	api.JSON(w, http.StatusCreated, map[string]any{"project": ProjectView{Project: p, Pods: m.visiblePods(r, p.ID)}, "created": created})
	return nil
}

type dataCopy struct {
	src, dst string
	start    bool
}

// copyEnvData fills the copies of an environment's pods with their sources'
// data, then starts those that should run.
func (m *Module) copyEnvData(copies []dataCopy) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	defer cancel()
	failed := map[string]bool{}
	for _, c := range copies {
		p, ok := m.Get(c.src)
		if !ok || !ownsData(p) {
			continue
		}
		// A copy created on another server reaches this one a moment later.
		for i := 0; i < 60; i++ {
			if _, ok := m.Get(c.dst); ok {
				break
			}
			time.Sleep(time.Second)
		}
		if err := m.DataCopier.CopyData(ctx, c.src, c.dst); err != nil {
			m.log.Warn("copy environment data", "from", c.src, "to", c.dst, "err", err)
			failed[c.dst] = true
			if p, ok := m.Get(c.dst); ok {
				m.setStatus(&p, Status{Phase: PhaseStopped, Message: "could not copy data from " + c.src + ": " + err.Error()})
			}
		}
	}
	// Start only once every copy is in: a pod borrowing a volume must not
	// mount it before its data arrives.
	for _, c := range copies {
		if !c.start || failed[c.dst] {
			continue
		}
		borrowsFailed := false
		if p, ok := m.Get(c.dst); ok {
			for _, v := range p.Volumes {
				borrowsFailed = borrowsFailed || failed[v.From]
			}
		}
		if !borrowsFailed {
			_ = m.SetDesired(c.dst, DesiredRunning)
		}
	}
}

// ownsData reports whether a pod has data of its own to copy.
func ownsData(p Pod) bool {
	if p.Isolation == rt.IsolationVM {
		return true
	}
	for _, v := range p.Volumes {
		if v.From == "" {
			return true
		}
	}
	return false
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
		Snapshots: p.Snapshots, HealthCheck: p.HealthCheck, Template: p.Template, TemplateParams: p.TemplateParams, Replicas: p.Replicas, Placement: p.Placement, ClusterService: p.ClusterService, Console: p.Console, Query: p.Query, Install: p.Install, ConfigFiles: p.ConfigFiles, StopCommand: p.StopCommand, Start: &start}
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

// SpecOf turns a pod back into an editable spec (for modules that change
// one setting and send the rest back).
func SpecOf(p Pod) Spec { return specOf(p) }

// WouldChange reports whether Update(spec) would change the pod, so config
// files applied again and again do not rewrite unchanged pods.
func (m *Module) WouldChange(spec Spec) (bool, error) {
	cur, ok := m.Get(spec.Name)
	if !ok {
		return true, nil
	}
	if spec.Isolation == "" {
		spec.Isolation = cur.Isolation
	}
	if err := spec.Normalize(); err != nil {
		return false, err
	}
	np := cur
	spec.apply(&np)
	a, _ := json.Marshal(cur)
	b, _ := json.Marshal(np)
	return string(a) != string(b), nil
}

// PutProject creates or replaces a project (config files).
func (m *Module) PutProject(p Project) error { return m.projects().Put(p.ID, p) }
