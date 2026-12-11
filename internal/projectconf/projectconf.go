// Package projectconf exports a project as a file (YAML or JSON) and applies
// such files: config as code, GitOps and the Terraform provider build on it.
package projectconf

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gopkg.in/yaml.v3"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/pods"
)

// File is a project's configuration.
type File struct {
	// Project is the project id (a DNS label).
	Project      string                       `json:"project" yaml:"project"`
	Description  string                       `json:"description,omitempty" yaml:"description,omitempty"`
	Environments []string                     `json:"environments,omitempty" yaml:"environments,omitempty"`
	Variables    map[string]map[string]string `json:"variables,omitempty" yaml:"variables,omitempty"`
	Pods         []pods.Spec                  `json:"pods,omitempty" yaml:"pods,omitempty"`
	Endpoints    []Endpoint                   `json:"endpoints,omitempty" yaml:"endpoints,omitempty"`
	// Secrets lists names the pods need. Values never go in the file; apply
	// warns about missing ones.
	Secrets []string `json:"secrets,omitempty" yaml:"secrets,omitempty"`
}

// Endpoint is a published address of one of the project's pods.
type Endpoint struct {
	Host         string            `json:"host" yaml:"host"`
	Path         string            `json:"path,omitempty" yaml:"path,omitempty"`
	Pod          string            `json:"pod,omitempty" yaml:"pod,omitempty"`
	Port         int               `json:"port,omitempty" yaml:"port,omitempty"`
	Kind         string            `json:"kind,omitempty" yaml:"kind,omitempty"`
	PublicPort   int               `json:"publicPort,omitempty" yaml:"publicPort,omitempty"`
	SRV          string            `json:"srv,omitempty" yaml:"srv,omitempty"`
	Mode         string            `json:"mode,omitempty" yaml:"mode,omitempty"`
	StripPath    bool              `json:"stripPath,omitempty" yaml:"stripPath,omitempty"`
	Redirect     string            `json:"redirect,omitempty" yaml:"redirect,omitempty"`
	HTTPSOnly    bool              `json:"httpsOnly,omitempty" yaml:"httpsOnly,omitempty"`
	Headers      map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
	AllowIPs     []string          `json:"allowIps,omitempty" yaml:"allowIps,omitempty"`
	AccessEmails []string          `json:"accessEmails,omitempty" yaml:"accessEmails,omitempty"`
}

func (e Endpoint) key() string { return strings.ToLower(e.Host) + e.Path }

// Change is one step of a plan.
type Change struct {
	Action string `json:"action"` // create | update | delete
	Kind   string `json:"kind"`   // project | environment | variables | pod | endpoint
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
}

// Result is what apply did (or would do, for a dry run).
type Result struct {
	Changes  []Change `json:"changes"`
	Warnings []string `json:"warnings"`
	DryRun   bool     `json:"dryRun"`
}

// Module implements core.Module.
type Module struct {
	c    *core.Core
	pods *pods.Module
	edge *edge.Module
	// Secrets reports whether a secret name resolves for a project
	// environment (set by the daemon; nil skips the check).
	Secrets func(project, env, name string) bool
}

func New() *Module { return &Module{} }

func (m *Module) Name() string { return "projectconf" }

func (m *Module) Init(c *core.Core) error {
	m.c = c
	m.pods, _ = c.Module("pods").(*pods.Module)
	m.edge, _ = c.Module("edge").(*edge.Module)
	if m.pods == nil || m.edge == nil {
		return fmt.Errorf("projectconf needs the pods and edge modules")
	}
	return nil
}

func (m *Module) Start(context.Context) error { return nil }
func (m *Module) Stop(context.Context) error  { return nil }

// ---- export ----

// Export describes a project as a file.
func (m *Module) Export(project string) (File, error) {
	p, ok := m.pods.GetProject(project)
	if !ok {
		return File{}, api.ErrNotFound
	}
	f := File{Project: p.ID, Description: p.Description, Environments: p.Environments, Variables: p.Variables}
	names := map[string]bool{}
	secrets := map[string]bool{}
	for _, pod := range m.pods.List() {
		if pod.Project != p.ID || pod.ReplicaOf != "" {
			continue
		}
		s := pods.SpecOf(pod)
		s.Node, s.Project, s.Start = "", "", nil
		if s.Environment == pods.DefaultEnvironment {
			s.Environment = ""
		}
		f.Pods = append(f.Pods, s)
		names[pod.Name] = true
		for _, ref := range pod.Secrets {
			secrets[ref.Name] = true
		}
	}
	sort.Slice(f.Pods, func(i, j int) bool { return f.Pods[i].Name < f.Pods[j].Name })
	for _, e := range m.edge.List() {
		if names[e.Pod] {
			f.Endpoints = append(f.Endpoints, endpointOf(e))
		}
	}
	sort.Slice(f.Endpoints, func(i, j int) bool { return f.Endpoints[i].key() < f.Endpoints[j].key() })
	for n := range secrets {
		f.Secrets = append(f.Secrets, n)
	}
	sort.Strings(f.Secrets)
	return f, nil
}

func endpointOf(e edge.Endpoint) Endpoint {
	out := Endpoint{Host: e.Host, Path: e.Path, Pod: e.Pod, Port: e.Port, PublicPort: e.PublicPort, SRV: e.SRV,
		StripPath: e.StripPath, Redirect: e.Redirect, HTTPSOnly: e.HTTPSOnly, Headers: e.Headers, AllowIPs: e.AllowIPs, AccessEmails: e.AccessEmails}
	if e.Kind != edge.KindHTTP {
		out.Kind = e.Kind
	}
	if e.Mode == edge.ModeDirect {
		out.Mode = e.Mode
	}
	return out
}

// ---- apply ----

// Parse reads a file in YAML or JSON.
func Parse(b []byte) (File, error) {
	var f File
	// YAML is a superset of JSON, but the JSON tags are the field names:
	// decode YAML into generic data, then through JSON.
	var generic any
	if err := yaml.Unmarshal(b, &generic); err != nil {
		return f, api.BadRequest("not valid YAML or JSON: %v", err)
	}
	j, err := json.Marshal(yamlToJSON(generic))
	if err != nil {
		return f, api.BadRequest("%v", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(j)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return f, api.BadRequest("project file: %v", err)
	}
	return f, nil
}

// yamlToJSON turns map[string]any trees from yaml.v3 into JSON-ready values.
func yamlToJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = yamlToJSON(e)
		}
		return x
	case map[any]any:
		out := map[string]any{}
		for k, e := range x {
			out[fmt.Sprint(k)] = yamlToJSON(e)
		}
		return out
	case []any:
		for i, e := range x {
			x[i] = yamlToJSON(e)
		}
		return x
	}
	return v
}

func (f *File) normalize() error {
	f.Project = strings.ToLower(strings.TrimSpace(f.Project))
	if !api.ValidName(f.Project) {
		return api.BadRequest("project must be a DNS label (lowercase letters, digits and '-')")
	}
	if len(f.Environments) == 0 {
		f.Environments = []string{pods.DefaultEnvironment}
	}
	for i, e := range f.Environments {
		f.Environments[i] = strings.ToLower(strings.TrimSpace(e))
		if !api.ValidName(f.Environments[i]) {
			return api.BadRequest("environment %q must be a DNS label", e)
		}
	}
	seen := map[string]bool{}
	for i := range f.Pods {
		s := &f.Pods[i]
		if s.Project != "" && s.Project != f.Project {
			return api.BadRequest("pod %s names project %q; leave it out", s.Name, s.Project)
		}
		s.Project, s.Node = f.Project, ""
		if s.Environment == "" {
			s.Environment = f.Environments[0]
		}
		if !slices.Contains(f.Environments, s.Environment) {
			return api.BadRequest("pod %s is in environment %q, which the file does not list", s.Name, s.Environment)
		}
		if err := s.Normalize(); err != nil {
			return api.BadRequest("pod %s: %v", s.Name, err)
		}
		if seen[s.Name] {
			return api.BadRequest("pod %s is listed twice", s.Name)
		}
		seen[s.Name] = true
	}
	keys := map[string]bool{}
	for i := range f.Endpoints {
		e := &f.Endpoints[i]
		e.Host = strings.ToLower(strings.TrimSpace(e.Host))
		if e.Pod != "" && !seen[e.Pod] {
			return api.BadRequest("endpoint %s points at pod %q, which the file does not list", e.Host, e.Pod)
		}
		if e.Pod == "" && e.Redirect == "" {
			return api.BadRequest("endpoint %s needs a pod or a redirect", e.Host)
		}
		if keys[e.key()] {
			return api.BadRequest("endpoint %s%s is listed twice", e.Host, e.Path)
		}
		keys[e.key()] = true
	}
	return nil
}

// Options for Apply.
type Options struct {
	DryRun bool
	// Prune deletes the project's pods and endpoints the file leaves out.
	Prune bool
	By    string
}

// Apply makes the project match the file, as far as principal may.
func (m *Module) Apply(ctx context.Context, principal *authz.Principal, f File, o Options) (*Result, error) {
	if principal == nil {
		return nil, api.ErrUnauthorized
	}
	// Endpoint changes check who may share a hostname against this principal.
	ctx = authz.With(ctx, principal)
	if err := f.normalize(); err != nil {
		return nil, err
	}
	res := &Result{Changes: []Change{}, Warnings: []string{}, DryRun: o.DryRun}
	projRes := authz.ProjectResource(f.Project, "")
	cur, exists := m.pods.GetProject(f.Project)
	need := func(ok bool, what string) error {
		if !ok {
			return api.E(http.StatusForbidden, "forbidden", "you may not %s", what)
		}
		return nil
	}

	// Project, environments and shared variables.
	next := cur
	if !exists {
		if err := need(principal.Can(pods.ActCreate, "*"), "create projects"); err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		next = pods.Project{ID: f.Project, Name: f.Project, CreatedAt: now, CreatedBy: o.By}
		res.Changes = append(res.Changes, Change{Action: "create", Kind: "project", Name: f.Project})
	}
	next.Description = f.Description
	for _, e := range f.Environments {
		if !slices.Contains(next.Environments, e) {
			next.Environments = append(next.Environments, e)
			if exists {
				res.Changes = append(res.Changes, Change{Action: "create", Kind: "environment", Name: f.Project + "/" + e})
			}
		}
	}
	if f.Variables != nil {
		next.Variables = f.Variables
	}
	projChanged := !exists || next.Description != cur.Description || len(next.Environments) != len(cur.Environments) || !sameVars(next.Variables, cur.Variables)
	if exists && projChanged {
		if err := need(principal.Can(pods.ActManage, projRes), "change project "+f.Project); err != nil {
			return nil, err
		}
		if !sameVars(next.Variables, cur.Variables) {
			res.Changes = append(res.Changes, Change{Action: "update", Kind: "variables", Name: f.Project, Detail: "pods restart to pick them up"})
		} else if next.Description != cur.Description {
			res.Changes = append(res.Changes, Change{Action: "update", Kind: "project", Name: f.Project})
		}
	}

	// Pods.
	type podStep struct {
		spec   pods.Spec
		create bool
	}
	var podSteps []podStep
	inFile := map[string]bool{}
	for _, s := range f.Pods {
		inFile[s.Name] = true
		existing, ok := m.pods.Get(s.Name)
		switch {
		case !ok:
			if err := need(pods.CanCreate(principal, f.Project, s.Environment), "create pods in "+f.Project+"/"+s.Environment); err != nil {
				return nil, err
			}
			if s.Advanced != nil {
				if err := pods.CheckAdvanced(principal, nil, s.Advanced); err != nil {
					return nil, err
				}
			}
			podSteps = append(podSteps, podStep{s, true})
			res.Changes = append(res.Changes, Change{Action: "create", Kind: "pod", Name: s.Name, Detail: s.Image})
		case existing.Project != f.Project:
			return nil, api.Conflict("pod %s already exists outside project %s", s.Name, f.Project)
		case existing.ReplicaOf != "":
			return nil, api.Conflict("%s is a copy of %s; list %s instead", s.Name, existing.ReplicaOf, existing.ReplicaOf)
		default:
			changed, err := m.pods.WouldChange(s)
			if err != nil {
				return nil, api.BadRequest("pod %s: %v", s.Name, err)
			}
			if !changed {
				continue
			}
			if err := need(principal.Can(pods.ActManage, "pod:"+s.Name), "change pod "+s.Name); err != nil {
				return nil, err
			}
			if err := pods.CheckAdvanced(principal, existing.Advanced, s.Advanced); err != nil {
				return nil, err
			}
			podSteps = append(podSteps, podStep{s, false})
			res.Changes = append(res.Changes, Change{Action: "update", Kind: "pod", Name: s.Name})
		}
	}
	var podDeletes []string
	if o.Prune {
		for _, p := range m.pods.List() {
			if p.Project == f.Project && p.ReplicaOf == "" && !inFile[p.Name] {
				if err := need(principal.Can(pods.ActDelete, p.Resource()), "delete pod "+p.Name); err != nil {
					return nil, err
				}
				podDeletes = append(podDeletes, p.Name)
				res.Changes = append(res.Changes, Change{Action: "delete", Kind: "pod", Name: p.Name, Detail: "its volumes are deleted too"})
			}
		}
	}

	// Endpoints: keyed by host and path.
	existingEP := map[string]edge.Endpoint{}
	for _, e := range m.edge.List() {
		existingEP[strings.ToLower(e.Host)+e.Path] = e
	}
	mayEP := func(pod string) bool {
		if pod == "" {
			return principal.Can(edge.ActManage, "*")
		}
		// A pod the file creates is checked through its project environment.
		if _, ok := m.pods.Get(pod); !ok {
			for _, s := range f.Pods {
				if s.Name == pod {
					return principal.Can(edge.ActManage, authz.ProjectResource(f.Project, s.Environment))
				}
			}
		}
		return principal.Can(edge.ActManage, "pod:"+pod)
	}
	type epStep struct {
		want    Endpoint
		replace string // id of an endpoint to delete first
		update  string // id to update in place
	}
	var epSteps []epStep
	wantKeys := map[string]bool{}
	for _, e := range f.Endpoints {
		wantKeys[e.key()] = true
		have, ok := existingEP[e.key()]
		if ok && have.Pod != "" && !inProject(m.pods, have.Pod, f.Project) {
			return nil, api.Conflict("%s%s is published for pod %s, outside project %s", e.Host, e.Path, have.Pod, f.Project)
		}
		changes := !ok || coreDiffers(have, e) || optionsDiffer(have, e)
		if changes && (!mayEP(e.Pod) || (ok && !mayEP(have.Pod))) {
			return nil, api.E(http.StatusForbidden, "forbidden", "you may not publish %s%s", e.Host, e.Path)
		}
		switch {
		case !ok:
			epSteps = append(epSteps, epStep{want: e})
			res.Changes = append(res.Changes, Change{Action: "create", Kind: "endpoint", Name: e.Host + e.Path, Detail: target(e)})
		case coreDiffers(have, e):
			epSteps = append(epSteps, epStep{want: e, replace: have.ID})
			res.Changes = append(res.Changes, Change{Action: "update", Kind: "endpoint", Name: e.Host + e.Path, Detail: "now " + target(e)})
		case optionsDiffer(have, e):
			epSteps = append(epSteps, epStep{want: e, update: have.ID})
			res.Changes = append(res.Changes, Change{Action: "update", Kind: "endpoint", Name: e.Host + e.Path, Detail: "options"})
		}
	}
	var epDeletes []string
	if o.Prune {
		for k, e := range existingEP {
			if !wantKeys[k] && e.Pod != "" && inProject(m.pods, e.Pod, f.Project) {
				if !mayEP(e.Pod) {
					return nil, api.E(http.StatusForbidden, "forbidden", "you may not remove %s%s", e.Host, e.Path)
				}
				epDeletes = append(epDeletes, e.ID)
				res.Changes = append(res.Changes, Change{Action: "delete", Kind: "endpoint", Name: e.Host + e.Path})
			}
		}
	}
	sort.SliceStable(res.Changes, func(i, j int) bool { return kindOrder[res.Changes[i].Kind] < kindOrder[res.Changes[j].Kind] })

	if m.Secrets != nil {
		for _, s := range f.Pods {
			for _, ref := range s.Secrets {
				if !m.Secrets(f.Project, s.Environment, ref.Name) {
					res.Warnings = append(res.Warnings, fmt.Sprintf("pod %s needs secret %s, which is not set for %s/%s (cloudify secrets set %s --scope project --target %s/%s)",
						s.Name, ref.Name, f.Project, s.Environment, ref.Name, f.Project, s.Environment))
				}
			}
		}
	}
	if o.DryRun {
		return res, nil
	}

	// Do it: project first, then pods, then endpoints, deletions last.
	if projChanged {
		next.UpdatedAt = time.Now().UTC()
		if err := m.pods.PutProject(next); err != nil {
			return res, err
		}
		if exists && !sameVars(next.Variables, cur.Variables) {
			m.restartForVariables(next, cur)
		}
	}
	for _, st := range podSteps {
		var err error
		if st.create {
			_, err = m.pods.Create(st.spec, principal)
		} else {
			_, _, err = m.pods.Update(st.spec, principal)
		}
		if err != nil {
			return res, fmt.Errorf("pod %s: %w", st.spec.Name, err)
		}
	}
	for _, st := range epSteps {
		if st.update != "" {
			if _, err := m.edge.Update(ctx, st.update, optionsOf(st.want)); err != nil {
				return res, fmt.Errorf("endpoint %s: %w", st.want.Host, err)
			}
			continue
		}
		if st.replace != "" {
			if err := m.edge.Delete(ctx, st.replace); err != nil {
				return res, fmt.Errorf("endpoint %s: %w", st.want.Host, err)
			}
		}
		in := edge.CreateInput{Host: st.want.Host, Kind: st.want.Kind, Pod: st.want.Pod, Port: st.want.Port, PublicPort: st.want.PublicPort,
			SRV: st.want.SRV, Mode: st.want.Mode, Options: optionsOf(st.want)}
		if _, err := m.edge.Create(ctx, in, o.By); err != nil {
			return res, fmt.Errorf("endpoint %s%s: %w", st.want.Host, st.want.Path, err)
		}
	}
	for _, id := range epDeletes {
		if err := m.edge.Delete(ctx, id); err != nil {
			return res, err
		}
	}
	for _, name := range podDeletes {
		if err := m.pods.Delete(name); err != nil {
			return res, err
		}
	}
	return res, nil
}

var kindOrder = map[string]int{"project": 0, "environment": 1, "variables": 2, "pod": 3, "endpoint": 4}

func inProject(pm *pods.Module, pod, project string) bool {
	p, ok := pm.Get(pod)
	return ok && p.Project == project
}

func target(e Endpoint) string {
	if e.Redirect != "" {
		return "redirect to " + e.Redirect
	}
	return fmt.Sprintf("%s:%d", e.Pod, e.Port)
}

func coreDiffers(have edge.Endpoint, want Endpoint) bool {
	kind := want.Kind
	if kind == "" {
		kind = edge.KindHTTP
	}
	return have.Pod != want.Pod || have.Port != want.Port || have.Kind != kind || have.PublicPort != want.PublicPort || have.SRV != want.SRV ||
		(want.Mode != "" && have.Mode != want.Mode)
}

func optionsDiffer(have edge.Endpoint, want Endpoint) bool {
	a, _ := json.Marshal(endpointOf(have))
	w := want
	w.Mode, w.Kind = endpointOf(have).Mode, endpointOf(have).Kind
	b, _ := json.Marshal(w)
	return string(a) != string(b)
}

func optionsOf(e Endpoint) edge.Options {
	headers, allow, access := e.Headers, e.AllowIPs, e.AccessEmails
	if headers == nil {
		headers = map[string]string{}
	}
	if allow == nil {
		allow = []string{}
	}
	if access == nil {
		access = []string{}
	}
	o := edge.Options{AllowIPs: &allow}
	if e.Kind == "" || e.Kind == edge.KindHTTP {
		o.Path, o.StripPath, o.Redirect, o.HTTPSOnly = &e.Path, &e.StripPath, &e.Redirect, &e.HTTPSOnly
		o.Headers, o.AccessEmails = &headers, &access
	}
	return o
}

func sameVars(a, b map[string]map[string]string) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y) || (len(a) == 0 && len(b) == 0)
}

// restartForVariables restarts running pods whose environment's shared
// variables changed (as the project API does).
func (m *Module) restartForVariables(next, cur pods.Project) {
	for _, e := range next.Environments {
		if sameEnv(next, cur, e) {
			continue
		}
		for _, p := range m.pods.List() {
			if p.Project == next.ID && p.Environment == e && p.Desired == pods.DesiredRunning {
				_ = m.pods.Act(p.Name, "restart")
			}
		}
	}
}

func sameEnv(a, b pods.Project, env string) bool {
	merge := func(p pods.Project) map[string]string {
		out := map[string]string{}
		for k, v := range p.Variables["*"] {
			out[k] = v
		}
		for k, v := range p.Variables[env] {
			out[k] = v
		}
		return out
	}
	x, _ := json.Marshal(merge(a))
	y, _ := json.Marshal(merge(b))
	return string(x) == string(y)
}

// ---- API ----

func (m *Module) Routes(r chi.Router) {
	r.Route("/config", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/projects/{project}", api.Handler(m.handleExport))
		r.Post("/apply", api.Handler(m.handleApply))
	})
}

func (m *Module) handleExport(w http.ResponseWriter, r *http.Request) error {
	project := chi.URLParam(r, "project")
	p := authz.From(r.Context())
	if !p.Can(pods.ActView, authz.ProjectResource(project, "")) {
		return api.ErrForbidden
	}
	f, err := m.Export(project)
	if err != nil {
		return err
	}
	if r.URL.Query().Get("format") == "json" {
		api.OK(w, f)
		return nil
	}
	b, err := Marshal(f)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+project+`.cloudify.yaml"`)
	_, err = w.Write(b)
	return err
}

// Marshal writes a file as YAML with the API's field names.
func Marshal(f File) ([]byte, error) {
	j, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	var generic yaml.Node
	if err := yaml.Unmarshal(j, &generic); err != nil {
		return nil, err
	}
	clearStyle(&generic)
	out, err := yaml.Marshal(&generic)
	if err != nil {
		return nil, err
	}
	return append([]byte("# Cloudify project file: cloudify apply -f "+f.Project+".cloudify.yaml\n"), out...), nil
}

// clearStyle turns JSON's flow style into block YAML.
func clearStyle(n *yaml.Node) {
	n.Style &^= yaml.FlowStyle | yaml.DoubleQuotedStyle
	if n.Kind == yaml.ScalarNode && n.Tag == "!!str" && needsQuotes(n.Value) {
		n.Style = yaml.DoubleQuotedStyle
	}
	for _, c := range n.Content {
		clearStyle(c)
	}
}

func needsQuotes(s string) bool {
	switch strings.ToLower(s) {
	case "", "true", "false", "yes", "no", "on", "off", "null", "~", "y", "n":
		return true
	}
	return strings.ContainsAny(s[:1], "0123456789-+.*&!|>'\"%@`#,[]{}?:") || strings.Contains(s, ": ") || strings.Contains(s, " #")
}

func (m *Module) handleApply(w http.ResponseWriter, r *http.Request) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return err
	}
	f, err := Parse(b)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	p := authz.From(r.Context())
	res, err := m.Apply(r.Context(), p, f, Options{DryRun: q.Get("dryRun") == "1", Prune: q.Get("prune") == "1", By: p.UserID})
	if err != nil && res == nil {
		return err
	}
	if !res.DryRun {
		m.c.Audit(r, "project.apply", authz.ProjectResource(f.Project, ""), map[string]any{"changes": len(res.Changes), "prune": q.Get("prune") == "1"})
	}
	if err != nil {
		return api.E(http.StatusConflict, "apply_partial", "stopped after part of the changes: %v", err).WithDetails(res)
	}
	api.OK(w, res)
	return nil
}
