package compose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/store"
)

// Stack is a compose file applied to a project environment (replicated).
type Stack struct {
	ID          string              `json:"id"` // <project>.<environment>
	Project     string              `json:"project"`
	Environment string              `json:"environment"`
	Source      string              `json:"source,omitempty"` // sealed JSON of Source
	App         string              `json:"app,omitempty"`    // catalog app (source/id) it came from
	Services    map[string]string   `json:"services"`         // service -> pod
	Order       []string            `json:"order"`            // pods in start order
	DependsOn   map[string][]Depend `json:"dependsOn,omitempty"`
	State       string              `json:"state"` // starting | running | failed
	Message     string              `json:"message,omitempty"`
	Warnings    []string            `json:"warnings,omitempty"`
	Endpoints   []Endpoint          `json:"endpoints,omitempty"`
	AppliedAt   time.Time           `json:"appliedAt"`
	AppliedBy   string              `json:"appliedBy,omitempty"`
}

const (
	StateStarting = "starting"
	StateRunning  = "running"
	StateFailed   = "failed"
)

// Module applies compose files.
type Module struct {
	c      *core.Core
	log    *slog.Logger
	pods   *pods.Module
	stacks store.Collection[Stack]
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// StartTimeout is how long a pod waits for its dependencies.
	StartTimeout time.Duration
}

// New returns the module.
func New() *Module { return &Module{StartTimeout: 15 * time.Minute} }

func (m *Module) Name() string { return "compose" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "compose")
	m.pods, _ = c.Module("pods").(*pods.Module)
	if m.pods == nil {
		return errors.New("compose: pods module required")
	}
	m.stacks = store.NewCollection[Stack](c.Store, "stacks")
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	m.ctx, m.cancel = context.WithCancel(ctx)
	// Finish starting stacks this server was starting when it stopped.
	l, _ := m.stacks.List()
	for _, s := range l {
		if s.State == StateStarting {
			m.startInOrder(s)
		}
	}
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	m.wg.Wait()
	return nil
}

func stackID(project, env string) string { return project + "." + env }

func (m *Module) sealSource(id string, src Source) (string, error) {
	b, _ := json.Marshal(src)
	return m.c.Keys.Seal(b, []byte("stack:"+id))
}

func (m *Module) openSource(s Stack) (Source, error) {
	var src Source
	if s.Source == "" {
		return src, nil
	}
	b, err := m.c.Keys.Open(s.Source, []byte("stack:"+s.ID))
	if err != nil {
		return src, err
	}
	return src, json.Unmarshal(b, &src)
}

// ---- API ----

// stackRes is the project environment a stack id (<project>.<env>) names.
func stackRes(r *http.Request) string {
	project, env, _ := strings.Cut(chi.URLParam(r, "id"), ".")
	return authz.ProjectResource(project, env)
}

func (m *Module) Routes(r chi.Router) {
	r.Route("/stacks", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleList))
		// Preview and apply check the project environment in the handler.
		r.Post("/preview", api.Handler(m.handlePreview))
		r.Post("/", api.Handler(m.handleApply))
		r.Get("/{id}", api.Handler(m.handleGet))
		r.With(authz.Require(pods.ActDelete, stackRes)).Delete("/{id}", api.Handler(m.handleDelete))
	})
}

// ApplyInput is the body of preview and apply.
type ApplyInput struct {
	Project     string `json:"project"`
	Environment string `json:"environment,omitempty"`
	Source
	// RemoveMissing deletes pods of services no longer in the file.
	RemoveMissing bool `json:"removeMissing,omitempty"`
	// Node places new pods on a server (default: automatic).
	Node string `json:"node,omitempty"`
	// App is the catalog app (source/id) the file came from, for display.
	App string `json:"app,omitempty"`
}

func (in *ApplyInput) normalize() error {
	in.Project = strings.ToLower(strings.TrimSpace(in.Project))
	if !api.ValidName(in.Project) {
		return api.BadRequest("project must be a DNS label (lowercase letters, digits and '-')")
	}
	in.Environment = strings.ToLower(strings.TrimSpace(in.Environment))
	if in.Environment == "" {
		in.Environment = pods.DefaultEnvironment
	}
	if !api.ValidName(in.Environment) {
		return api.BadRequest("environment must be a DNS label")
	}
	if strings.TrimSpace(in.Compose) == "" {
		return api.BadRequest("paste a compose file")
	}
	if len(in.Compose) > 1<<20 {
		return api.BadRequest("the compose file is larger than 1 MB")
	}
	return nil
}

func (m *Module) plan(ctx context.Context, in ApplyInput) (*Plan, error) {
	p, err := MakePlan(ctx, in.Project, in.Environment, in.Source)
	var nv *NeedsVariables
	if errors.As(err, &nv) {
		return p, api.E(http.StatusUnprocessableEntity, "needs_variables", "set these variables: %s", strings.Join(nv.Missing, ", ")).WithDetails(p)
	}
	if err != nil {
		return nil, api.BadRequest("%s", err.Error())
	}
	for i := range p.Pods {
		if in.Node != "" && !borrows(p.Pods[i].Spec) {
			// A pod that borrows a volume always runs with its owner.
			p.Pods[i].Spec.Node = in.Node
		}
		if err := p.Pods[i].Spec.Normalize(); err != nil {
			return nil, api.BadRequest("service %s: %s", p.Pods[i].Service, err.Error())
		}
	}
	return p, nil
}

// Change says what applying a plan does to one pod.
type Change struct {
	Pod     string `json:"pod"`
	Service string `json:"service"`
	Action  string `json:"action"` // create | update | unchanged | remove | keep
}

func (m *Module) changes(p *Plan, existing *Stack, removeMissing bool) []Change {
	var out []Change
	inPlan := map[string]bool{}
	for _, pp := range p.Pods {
		inPlan[pp.Spec.Name] = true
		action := "create"
		if cur, ok := m.pods.Get(pp.Spec.Name); ok {
			action = "update"
			if cur.Project != p.Project {
				action = "conflict"
			}
		}
		out = append(out, Change{Pod: pp.Spec.Name, Service: pp.Service, Action: action})
	}
	if existing != nil {
		svcs := make([]string, 0, len(existing.Services))
		for s := range existing.Services {
			svcs = append(svcs, s)
		}
		sort.Strings(svcs)
		for _, svc := range svcs {
			pod := existing.Services[svc]
			if inPlan[pod] {
				continue
			}
			if _, ok := m.pods.Get(pod); !ok {
				continue
			}
			action := "keep"
			if removeMissing {
				action = "remove"
			}
			out = append(out, Change{Pod: pod, Service: svc, Action: action})
		}
	}
	return out
}

func (m *Module) handlePreview(w http.ResponseWriter, r *http.Request) error {
	var in ApplyInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if err := in.normalize(); err != nil {
		return err
	}
	if !pods.CanCreate(authz.From(r.Context()), in.Project, in.Environment) {
		return api.ErrForbidden
	}
	p, err := m.plan(r.Context(), in)
	if err != nil {
		return err
	}
	var existing *Stack
	if s, ok, _ := m.stacks.Get(stackID(in.Project, in.Environment)); ok {
		existing = &s
	}
	_, projectExists := m.pods.GetProject(in.Project)
	api.OK(w, map[string]any{"plan": p, "changes": m.changes(p, existing, in.RemoveMissing), "projectExists": projectExists})
	return nil
}

func (m *Module) handleApply(w http.ResponseWriter, r *http.Request) error {
	var in ApplyInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	res, err := m.Apply(r.Context(), authz.From(r.Context()), in)
	if err != nil {
		return err
	}
	m.c.Audit(r, "stack.apply", "project:"+in.Project, map[string]any{"environment": res.Stack.Environment, "created": len(res.Created), "updated": len(res.Updated), "removed": len(res.Removed)})
	api.OK(w, res)
	return nil
}

// ApplyResult is what applying a compose file did.
type ApplyResult struct {
	Stack     StackView `json:"stack"`
	Created   []string  `json:"created"`
	Updated   []string  `json:"updated"`
	Restarted []string  `json:"restarted"`
	Removed   []string  `json:"removed"`
	Plan      *Plan     `json:"plan"`
}

// Apply creates or updates a project environment from a compose file on
// behalf of principal (the API, or a Git deploy).
func (m *Module) Apply(ctx context.Context, principal *authz.Principal, in ApplyInput) (*ApplyResult, error) {
	if principal == nil {
		return nil, api.ErrForbidden
	}
	if err := in.normalize(); err != nil {
		return nil, err
	}
	// Pods may be created everywhere, or in this project environment; a new
	// project needs the cluster-wide permission.
	if _, exists := m.pods.GetProject(in.Project); !pods.CanCreate(principal, in.Project, in.Environment) || (!exists && !principal.Can(pods.ActCreate, "*")) {
		return nil, api.ErrForbidden
	}
	p, err := m.plan(ctx, in)
	if err != nil {
		return nil, err
	}
	id := stackID(in.Project, in.Environment)
	var existing *Stack
	if s, ok, _ := m.stacks.Get(id); ok {
		existing = &s
	}
	changes := m.changes(p, existing, in.RemoveMissing)
	for _, c := range changes {
		switch c.Action {
		case "conflict":
			return nil, api.Conflict("pod %s already exists outside project %s; rename the project or delete that pod", c.Pod, in.Project)
		case "update":
			if !principal.Can(pods.ActManage, "pod:"+c.Pod) {
				return nil, api.ErrForbidden
			}
		case "remove":
			if !principal.Can(pods.ActDelete, "pod:"+c.Pod) {
				return nil, api.ErrForbidden
			}
		}
	}
	// The project and environment.
	if err := m.ensureProject(in.Project, in.Environment, principal.UserID); err != nil {
		return nil, err
	}
	stack := Stack{ID: id, Project: in.Project, Environment: in.Environment, Services: map[string]string{}, DependsOn: map[string][]Depend{},
		State: StateStarting, Warnings: p.Warnings, Endpoints: p.Endpoints, AppliedAt: time.Now().UTC(), AppliedBy: principal.UserID, App: in.App}
	if in.App == "" && existing != nil {
		stack.App = existing.App // re-applying an edited file keeps where it came from
	}
	sealed, err := m.sealSource(id, in.Source)
	if err != nil {
		return nil, err
	}
	stack.Source = sealed
	// Advanced container options need their own permission; check every pod
	// before changing any.
	for _, pp := range p.Pods {
		var old *rt.Advanced
		if cur, ok := m.pods.Get(pp.Spec.Name); ok {
			old = cur.Advanced
		}
		if err := pods.CheckAdvanced(principal, old, pp.Spec.Advanced); err != nil {
			return nil, fmt.Errorf("%s: %w", pp.Service, err)
		}
	}
	var created, updated, restarted []string
	for _, pp := range p.Pods {
		stack.Services[pp.Service] = pp.Spec.Name
		stack.Order = append(stack.Order, pp.Spec.Name)
		if len(pp.DependsOn) > 0 {
			stack.DependsOn[pp.Spec.Name] = pp.DependsOn
		}
		spec := pp.Spec
		if _, ok := m.pods.Get(spec.Name); ok {
			spec.Node = "" // never move an existing pod
			// Services without volumes update without downtime (a temporary
			// copy serves while they restart); the others restart in place.
			_, restart, err := m.pods.UpdateRolling(spec, principal)
			if err != nil {
				return nil, api.E(http.StatusBadRequest, "apply_failed", "updating %s: %s", spec.Name, err.Error())
			}
			updated = append(updated, spec.Name)
			if restart {
				restarted = append(restarted, spec.Name)
			}
			continue
		}
		start := len(pp.DependsOn) == 0
		spec.Start = &start
		if _, err := m.pods.Create(spec, principal); err != nil {
			return nil, api.E(http.StatusBadRequest, "apply_failed", "creating %s: %s (pods created so far stay; apply again after fixing)", spec.Name, err.Error())
		}
		created = append(created, spec.Name)
	}
	var removed []string
	for _, c := range changes {
		if c.Action == "remove" {
			if err := m.pods.Delete(c.Pod); err == nil {
				removed = append(removed, c.Pod)
			}
		}
	}
	if err := m.stacks.Put(id, stack); err != nil {
		return nil, err
	}
	m.startInOrder(stack)
	return &ApplyResult{Stack: m.view(stack), Created: nonNil(created), Updated: nonNil(updated), Restarted: nonNil(restarted), Removed: nonNil(removed), Plan: p}, nil
}

func (m *Module) ensureProject(project, env, by string) error {
	pr, ok := m.pods.GetProject(project)
	col := store.NewCollection[pods.Project](m.c.Store, "projects")
	now := time.Now().UTC()
	if !ok {
		return col.Put(project, pods.Project{ID: project, Name: project, Environments: []string{env}, CreatedAt: now, UpdatedAt: now, CreatedBy: by})
	}
	for _, e := range pr.Environments {
		if e == env {
			return nil
		}
	}
	pr.Environments = append(pr.Environments, env)
	pr.UpdatedAt = now
	return col.Put(project, pr)
}

// StackView is a stack without its sealed source, with pod states.
type StackView struct {
	Stack
	Pods []StackPod `json:"pods"`
}

// StackPod is one service's pod and how it is doing.
type StackPod struct {
	Service string `json:"service"`
	Pod     string `json:"pod"`
	Phase   string `json:"phase"`
	Health  string `json:"health,omitempty"`
	Waiting string `json:"waiting,omitempty"` // what it waits for before starting
}

func (m *Module) view(s Stack) StackView {
	v := StackView{Stack: s}
	v.Source = ""
	svc := map[string]string{}
	for k, pod := range s.Services {
		svc[pod] = k
	}
	for _, pod := range s.Order {
		sp := StackPod{Service: svc[pod], Pod: pod, Phase: "missing"}
		if p, ok := m.pods.Get(pod); ok {
			sp.Phase = p.Status.Phase
			if p.Desired == pods.DesiredStopped && s.State == StateStarting {
				sp.Phase = "waiting"
				for _, d := range s.DependsOn[pod] {
					if !m.satisfied(d) {
						sp.Waiting = d.Pod + " (" + d.Condition + ")"
						break
					}
				}
			}
			if p.Health != nil {
				sp.Health = p.Health.Status
			}
		}
		v.Pods = append(v.Pods, sp)
	}
	return v
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) error {
	l, _ := m.stacks.List()
	sort.Slice(l, func(i, j int) bool { return l[i].ID < l[j].ID })
	p := authz.From(r.Context())
	out := []StackView{}
	for _, s := range l {
		visible := pods.CanCreate(p, s.Project, s.Environment)
		for _, pod := range s.Order {
			visible = visible || p.Can(pods.ActView, "pod:"+pod)
		}
		if visible {
			out = append(out, m.view(s))
		}
	}
	api.OK(w, map[string]any{"stacks": out})
	return nil
}

func (m *Module) handleGet(w http.ResponseWriter, r *http.Request) error {
	s, ok, _ := m.stacks.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	out := map[string]any{"stack": m.view(s)}
	// The file itself (with its .env values) only for people who may change it.
	p := authz.From(r.Context())
	canEdit := true
	for _, pod := range s.Order {
		canEdit = canEdit && p.Can(pods.ActManage, "pod:"+pod)
	}
	if canEdit {
		if src, err := m.openSource(s); err == nil {
			out["source"] = src
		}
	}
	api.OK(w, out)
	return nil
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) error {
	s, ok, _ := m.stacks.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	removed := 0
	if r.URL.Query().Get("pods") == "delete" {
		p := authz.From(r.Context())
		for _, pod := range s.Order {
			if !p.Can(pods.ActDelete, "pod:"+pod) {
				return api.ErrForbidden
			}
		}
		// Borrowers before owners (shared volumes).
		for i := len(s.Order) - 1; i >= 0; i-- {
			if err := m.pods.Delete(s.Order[i]); err == nil {
				removed++
			}
		}
	}
	if err := m.stacks.Delete(s.ID); err != nil {
		return err
	}
	m.c.Audit(r, "stack.delete", "project:"+s.Project, map[string]any{"environment": s.Environment, "pods": removed})
	api.OK(w, map[string]any{"ok": true, "deletedPods": removed})
	return nil
}

// ---- start order ----

// satisfied reports whether a dependency condition holds.
func (m *Module) satisfied(d Depend) bool {
	p, ok := m.pods.Get(d.Pod)
	if !ok {
		return true // gone: do not block forever
	}
	switch d.Condition {
	case "completed":
		return p.Status.Phase == pods.PhaseExited && p.Status.ExitCode == 0
	case "healthy":
		if p.HealthCheck == nil {
			return p.Status.Phase == pods.PhaseRunning
		}
		return p.Status.Phase == pods.PhaseRunning && p.Health != nil && p.Health.Status == pods.HealthHealthy
	default:
		return p.Status.Phase == pods.PhaseRunning || (p.Status.Phase == pods.PhaseExited && p.Status.ExitCode == 0)
	}
}

// startInOrder starts the stack's waiting pods as their dependencies come
// up, then marks the stack running (or failed with the reason).
func (m *Module) startInOrder(s Stack) {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		deadline := time.Now().Add(m.StartTimeout)
		started := map[string]bool{}
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			pending := 0
			for _, pod := range s.Order {
				if started[pod] {
					continue
				}
				p, ok := m.pods.Get(pod)
				if !ok || p.Desired == pods.DesiredRunning {
					started[pod] = true
					continue
				}
				ready := true
				for _, d := range s.DependsOn[pod] {
					ready = ready && m.satisfied(d)
				}
				if ready || time.Now().After(deadline) {
					if !ready {
						m.log.Warn("starting without its dependencies", "pod", pod)
					}
					_ = m.pods.SetDesired(pod, pods.DesiredRunning)
					started[pod] = true
					continue
				}
				pending++
			}
			if pending == 0 {
				m.finish(s.ID)
				return
			}
			select {
			case <-m.ctx.Done():
				return
			case <-t.C:
			}
			if cur, ok, _ := m.stacks.Get(s.ID); !ok || !cur.AppliedAt.Equal(s.AppliedAt) {
				return // deleted or applied again
			}
		}
	}()
}

func (m *Module) finish(id string) {
	failed := []string{}
	if s, ok, _ := m.stacks.Get(id); ok {
		for _, pod := range s.Order {
			if p, ok := m.pods.Get(pod); ok && p.Status.Phase == pods.PhaseFailed {
				failed = append(failed, pod)
			}
		}
	}
	patch := map[string]any{"state": StateRunning, "message": ""}
	if len(failed) > 0 {
		patch = map[string]any{"state": StateFailed, "message": fmt.Sprintf("could not start: %s", strings.Join(failed, ", "))}
	}
	_, _ = m.stacks.PatchLive(id, patch)
}

// borrows reports whether a pod mounts a volume of another pod.
func borrows(s pods.Spec) bool {
	for _, v := range s.Volumes {
		if v.From != "" {
			return true
		}
	}
	return false
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
