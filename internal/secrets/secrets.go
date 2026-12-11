// Package secrets stores encrypted secrets at three scopes: global
// (replicated to every node), machine (one node) and pod (the pod's node).
// Values are sealed with the cluster key and injected into pods as env vars
// or files.
package secrets

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
)

// Scopes.
const (
	ScopeGlobal  = "global"
	ScopeMachine = "machine"
	ScopePod     = "pod"
	// ScopeProject is a project ("shop") or one environment ("shop/prod"),
	// replicated like global secrets; only the project's people see it.
	ScopeProject = "project"
)

// Grant actions.
const (
	ActView   = "secrets.view"
	ActWrite  = "secrets.write"
	ActReveal = "secrets.reveal"
)

// Secret is a stored secret. Sealed holds the encrypted value.
type Secret struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Scope       string    `json:"scope"`
	Target      string    `json:"target,omitempty"` // node id or pod name
	Sealed      string    `json:"sealed"`
	Description string    `json:"description,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	UpdatedBy   string    `json:"updatedBy,omitempty"`
	Version     int       `json:"version"`
}

// View omits the sealed value.
type View struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Scope       string    `json:"scope"`
	Target      string    `json:"target,omitempty"`
	Description string    `json:"description,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	UpdatedBy   string    `json:"updatedBy,omitempty"`
	Version     int       `json:"version"`
}

func (s Secret) view() View {
	return View{ID: s.ID, Name: s.Name, Scope: s.Scope, Target: s.Target, Description: s.Description,
		CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt, UpdatedBy: s.UpdatedBy, Version: s.Version}
}

var nameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)

// ID builds the canonical id.
func ID(scope, target, name string) string { return scope + ":" + target + ":" + name }

// Module implements core.Module and pods.SecretResolver.
type Module struct {
	c      *core.Core
	global store.Collection[Secret]
	local  store.Collection[Secret]
	pods   *pods.Module
}

// New returns the module.
func New() *Module { return &Module{} }

func (m *Module) Name() string { return "secrets" }

func (m *Module) Init(c *core.Core) error {
	m.c = c
	m.global = store.NewCollection[Secret](c.Store, "secrets")
	m.local = store.NewCollection[Secret](c.Store, "local.secrets")
	if pm, ok := c.Module("pods").(*pods.Module); ok {
		m.pods = pm
		pm.Secrets = m
	}
	return nil
}

func (m *Module) Start(context.Context) error { return nil }
func (m *Module) Stop(context.Context) error  { return nil }

func (m *Module) Grants() []authz.Def {
	return []authz.Def{
		{Action: ActView, Group: "Secrets", Label: "View secrets", Description: "List secret names (never values)", Kind: "pod"},
		{Action: ActWrite, Group: "Secrets", Label: "Write secrets", Description: "Create, change and delete secrets", Kind: "pod"},
		{Action: ActReveal, Group: "Secrets", Label: "Reveal secrets", Description: "Read secret values in plain text", Kind: "pod"},
	}
}

// resource maps a secret scope to the authz resource it is checked against.
func resource(scope, target string) string {
	switch scope {
	case ScopePod:
		return "pod:" + target
	case ScopeProject:
		return "project:" + target
	}
	return "*"
}

func (m *Module) col(scope string) store.Collection[Secret] {
	if scope == ScopeGlobal || scope == ScopeProject {
		return m.global
	}
	return m.local
}

func (m *Module) seal(id, value string) (string, error) {
	return m.c.Keys.Seal([]byte(value), []byte("secret:"+id))
}

func (m *Module) open(s Secret) (string, error) {
	b, err := m.c.Keys.Open(s.Sealed, []byte("secret:"+s.ID))
	return string(b), err
}

// SetInput writes a secret.
type SetInput struct {
	Scope       string `json:"scope"`
	Target      string `json:"target,omitempty"`
	Name        string `json:"name"`
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

// Set validates and stores a secret, returning its view. by is the actor id.
func (m *Module) Set(in SetInput, by string) (View, error) {
	in.Name = strings.TrimSpace(in.Name)
	if !nameRe.MatchString(in.Name) {
		return View{}, api.BadRequest("secret names use letters, digits, '_', '.', '-' and start with a letter or '_'")
	}
	if len(in.Value) > 1<<20 {
		return View{}, api.BadRequest("secret value too large (max 1 MiB)")
	}
	switch in.Scope {
	case ScopeGlobal:
		in.Target = ""
	case ScopeMachine:
		if in.Target == "" {
			in.Target = m.c.NodeID
		}
		if in.Target != m.c.NodeID {
			return View{}, api.E(http.StatusMisdirectedRequest, "wrong_node", "machine secrets must be written on their node")
		}
	case ScopePod:
		if m.pods == nil {
			return View{}, api.BadRequest("pods module unavailable")
		}
		p, ok := m.pods.Get(in.Target)
		if !ok {
			return View{}, api.BadRequest("unknown pod %q", in.Target)
		}
		if p.Node != m.c.NodeID {
			return View{}, api.E(http.StatusMisdirectedRequest, "wrong_node", "pod secrets must be written on the pod's node")
		}
	case ScopeProject:
		if m.pods == nil {
			return View{}, api.BadRequest("pods module unavailable")
		}
		project, env, _ := strings.Cut(in.Target, "/")
		pr, ok := m.pods.GetProject(project)
		if !ok {
			return View{}, api.BadRequest("unknown project %q", project)
		}
		if env != "" && !slices.Contains(pr.Environments, env) {
			return View{}, api.BadRequest("project %s has no environment %q", project, env)
		}
	default:
		return View{}, api.BadRequest("scope must be global, machine, project or pod")
	}
	id := ID(in.Scope, in.Target, in.Name)
	col := m.col(in.Scope)
	now := time.Now().UTC()
	s, ok, _ := col.Get(id)
	if !ok {
		s = Secret{ID: id, Name: in.Name, Scope: in.Scope, Target: in.Target, CreatedAt: now}
	}
	sealed, err := m.seal(id, in.Value)
	if err != nil {
		return View{}, err
	}
	s.Sealed, s.UpdatedAt, s.UpdatedBy, s.Version = sealed, now, by, s.Version+1
	if in.Description != "" {
		s.Description = in.Description
	}
	if err := col.Put(id, s); err != nil {
		return View{}, err
	}
	return s.view(), nil
}

// Generate stores a random secret if it does not exist and returns its value.
func (m *Module) Generate(scope, target, name string, length int, by string) (string, error) {
	id := ID(scope, target, name)
	if s, ok, _ := m.col(scope).Get(id); ok {
		return m.open(s)
	}
	if length <= 0 {
		length = 24
	}
	v := ids.Random(length)[:length]
	_, err := m.Set(SetInput{Scope: scope, Target: target, Name: name, Value: v, Description: "generated"}, by)
	return v, err
}

// Resolve implements pods.SecretResolver: a name resolves pod > project
// environment > project > machine > global. A reference limited to the
// project (pods.SecretScopeProject) never reaches machine or global secrets:
// whoever added it may not read those.
func (m *Module) Resolve(ctx context.Context, pod string, refs []pods.SecretRef) (map[string]string, map[string][]byte, error) {
	env := map[string]string{}
	files := map[string][]byte{}
	var project, environment string
	if m.pods != nil {
		if p, ok := m.pods.Get(pod); ok {
			project, environment = p.Project, p.Environment
		}
	}
	for _, ref := range refs {
		var found *Secret
		if s, ok, _ := m.local.Get(ID(ScopePod, pod, ref.Name)); ok {
			found = &s
		}
		if found == nil && project != "" {
			for _, target := range []string{project + "/" + environment, project} {
				if s, ok, _ := m.global.Get(ID(ScopeProject, target, ref.Name)); ok {
					found = &s
					break
				}
			}
		}
		shared := ref.Scope != pods.SecretScopeProject
		if found == nil && shared {
			if s, ok, _ := m.local.Get(ID(ScopeMachine, m.c.NodeID, ref.Name)); ok {
				found = &s
			}
		}
		if found == nil && shared {
			if s, ok, _ := m.global.Get(ID(ScopeGlobal, "", ref.Name)); ok {
				found = &s
			}
		}
		if found == nil && !shared {
			return nil, nil, fmt.Errorf("secret %q not found among the pod's and its project's secrets (using a machine or global secret needs the %s permission when the reference is added)", ref.Name, ActReveal)
		}
		if found == nil {
			return nil, nil, fmt.Errorf("secret %q not found (pod, project, machine or global scope)", ref.Name)
		}
		v, err := m.open(*found)
		if err != nil {
			return nil, nil, fmt.Errorf("secret %q: %w", ref.Name, err)
		}
		if ref.Env != "" {
			env[ref.Env] = v
		}
		if ref.File != "" {
			files[ref.File] = []byte(v)
		}
	}
	return env, files, nil
}

// ---- API ----

func (m *Module) Routes(r chi.Router) {
	r.Route("/secrets", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleList))
		r.Put("/", api.Handler(m.handleSet))
		r.Get("/{id}/reveal", api.Handler(m.handleReveal))
		r.Delete("/{id}", api.Handler(m.handleDelete))
	})
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	scope, target := r.URL.Query().Get("scope"), r.URL.Query().Get("target")
	var all []Secret
	g, _ := m.global.List()
	l, _ := m.local.List()
	all = append(g, l...)
	out := []View{}
	for _, s := range all {
		if (scope != "" && s.Scope != scope) || (target != "" && s.Target != target) {
			continue
		}
		if !p.Can(ActView, resource(s.Scope, s.Target)) {
			continue
		}
		out = append(out, s.view())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	api.OK(w, map[string]any{"secrets": out, "node": m.c.NodeID})
	return nil
}

func (m *Module) handleSet(w http.ResponseWriter, r *http.Request) error {
	var in SetInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	p := authz.From(r.Context())
	if !p.Can(ActWrite, resource(in.Scope, in.Target)) {
		return api.ErrForbidden
	}
	if fwd := m.forwardTarget(in.Scope, in.Target); fwd != "" && m.pods != nil && m.pods.Forwarder != nil {
		m.pods.Forwarder.Forward(w, r, fwd)
		return nil
	}
	v, err := m.Set(in, p.UserID)
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"secret": v})
	return nil
}

// forwardTarget returns the node that must handle a local-scope write.
func (m *Module) forwardTarget(scope, target string) string {
	switch scope {
	case ScopeMachine:
		if target != "" && target != m.c.NodeID {
			return target
		}
	case ScopePod:
		if m.pods != nil {
			if p, ok := m.pods.Get(target); ok && p.Node != m.c.NodeID {
				return p.Node
			}
		}
	}
	return ""
}

func (m *Module) find(id string) (Secret, store.Collection[Secret], error) {
	if s, ok, _ := m.global.Get(id); ok {
		return s, m.global, nil
	}
	if s, ok, _ := m.local.Get(id); ok {
		return s, m.local, nil
	}
	return Secret{}, m.local, api.ErrNotFound
}

func (m *Module) handleReveal(w http.ResponseWriter, r *http.Request) error {
	s, _, err := m.find(secretID(r))
	if err != nil {
		return err
	}
	if !authz.From(r.Context()).Can(ActReveal, resource(s.Scope, s.Target)) {
		return api.ErrForbidden
	}
	v, err := m.open(s)
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"id": s.ID, "value": v})
	return nil
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) error {
	s, col, err := m.find(secretID(r))
	if err != nil {
		return err
	}
	if !authz.From(r.Context()).Can(ActWrite, resource(s.Scope, s.Target)) {
		return api.ErrForbidden
	}
	if err := col.Delete(s.ID); err != nil {
		return err
	}
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// secretID decodes the {id} path parameter (ids contain ':').
func secretID(r *http.Request) string {
	id := chi.URLParam(r, "id")
	if u, err := url.PathUnescape(id); err == nil {
		return u
	}
	return id
}

// DeletePodSecrets removes local pod-scoped secrets (pod deleted).
func (m *Module) DeletePodSecrets(pod string) {
	l, _ := m.local.FindBy("target", pod)
	for _, s := range l {
		if s.Scope == ScopePod {
			_ = m.local.Delete(s.ID)
		}
	}
}

// ProjectHas reports whether name resolves as a project or global secret for
// a pod in project/env (config files warn about missing ones).
func (m *Module) ProjectHas(project, env, name string) bool {
	for _, id := range []string{ID(ScopeProject, project+"/"+env, name), ID(ScopeProject, project, name), ID(ScopeGlobal, "", name)} {
		if _, ok, _ := m.global.Get(id); ok {
			return true
		}
	}
	return false
}
