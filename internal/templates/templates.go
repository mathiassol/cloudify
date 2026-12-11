// Package templates provides the app catalog: declarative YAML templates
// with typed parameters that render into pod specs, generated secrets and
// suggested endpoints.
package templates

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/go-chi/chi/v5"
	"gopkg.in/yaml.v3"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/secrets"
	"github.com/mathiassol/cloudify/internal/store"
)

//go:embed builtin/*.yaml
var builtinFS embed.FS

// ActManage allows adding custom templates.
const ActManage = "templates.manage"

// Param is a typed template input.
type Param struct {
	Key      string   `yaml:"key" json:"key"`
	Label    string   `yaml:"label" json:"label"`
	Type     string   `yaml:"type" json:"type"` // string|int|bool|enum|list
	Options  []string `yaml:"options,omitempty" json:"options,omitempty"`
	Default  any      `yaml:"default,omitempty" json:"default,omitempty"`
	Required bool     `yaml:"required,omitempty" json:"required,omitempty"`
	Help     string   `yaml:"help,omitempty" json:"help,omitempty"`
}

// SecretGen declares a generated pod secret.
type SecretGen struct {
	Name     string `yaml:"name" json:"name"`
	Generate int    `yaml:"generate" json:"generate"`
	Env      string `yaml:"env,omitempty" json:"env,omitempty"`
	File     string `yaml:"file,omitempty" json:"file,omitempty"`
}

// EndpointHint suggests a public endpoint for a port.
type EndpointHint struct {
	Port     string `yaml:"port" json:"-"`
	PortNum  int    `yaml:"-" json:"port"`
	Protocol string `yaml:"protocol" json:"protocol"` // http|tcp|udp
	SRV      string `yaml:"srv,omitempty" json:"srv,omitempty"`
	Label    string `yaml:"label,omitempty" json:"label,omitempty"`
	When     string `yaml:"when,omitempty" json:"-"`
	Optional bool   `yaml:"optional,omitempty" json:"optional,omitempty"`
}

// Template is a catalog entry.
type Template struct {
	ID          string         `yaml:"id" json:"id"`
	Name        string         `yaml:"name" json:"name"`
	Description string         `yaml:"description" json:"description"`
	Category    string         `yaml:"category" json:"category"`
	Icon        string         `yaml:"icon" json:"icon"`
	Params      []Param        `yaml:"params" json:"params"`
	Secrets     []SecretGen    `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	Endpoints   []EndpointHint `yaml:"endpoints,omitempty" json:"endpoints,omitempty"`
	Pod         string         `yaml:"pod" json:"-"`
	Notes       string         `yaml:"notes,omitempty" json:"notes,omitempty"`
	Builtin     bool           `yaml:"-" json:"builtin"`
	Source      string         `yaml:"-" json:"source,omitempty"`
}

// Parse decodes and validates template YAML.
func Parse(src []byte) (*Template, error) {
	var t Template
	if err := yaml.Unmarshal(src, &t); err != nil {
		return nil, fmt.Errorf("template yaml: %w", err)
	}
	if !api.ValidName(t.ID) {
		return nil, fmt.Errorf("template id %q must be a DNS label", t.ID)
	}
	if t.Name == "" || t.Pod == "" {
		return nil, fmt.Errorf("template %s: name and pod are required", t.ID)
	}
	if _, err := template.New(t.ID).Funcs(funcs).Option("missingkey=zero").Parse(t.Pod); err != nil {
		return nil, fmt.Errorf("template %s: %w", t.ID, err)
	}
	t.Source = string(src)
	return &t, nil
}

var funcs = template.FuncMap{
	// y renders any value as a YAML-safe scalar (JSON is valid YAML).
	"y": func(v any) string {
		switch x := v.(type) {
		case nil:
			return `""`
		case string:
			b, _ := json.Marshal(x)
			return string(b)
		default:
			b, _ := json.Marshal(fmt.Sprint(x))
			return string(b)
		}
	},
	// yin escapes a value for use inside a double-quoted YAML string, e.g.
	// command: ["/bin/sh", "-c", "exec {{ yin .startCommand }}"].
	"yin": func(v any) string { return yamlInner(scalar(v)) },
	// shq quotes a value (or each item of a list, separated by spaces) as a
	// shell word, escaped for use inside a double-quoted YAML string.
	"shq": func(v any) string {
		var words []string
		switch x := v.(type) {
		case []string:
			for _, e := range x {
				words = append(words, shellQuote(e))
			}
		case []any:
			for _, e := range x {
				words = append(words, shellQuote(scalar(e)))
			}
		default:
			words = []string{shellQuote(scalar(v))}
		}
		return yamlInner(strings.Join(words, " "))
	},
	"join": func(v any, sep string) string {
		switch x := v.(type) {
		case []string:
			return strings.Join(x, sep)
		case []any:
			s := make([]string, len(x))
			for i, e := range x {
				s[i] = fmt.Sprint(e)
			}
			return strings.Join(s, sep)
		case string:
			return x
		}
		return ""
	},
	"add": func(a, b any) int { return toInt(a) + toInt(b) },
	// memMB converts "4G"/"512M" into megabytes.
	"memMB": func(v any) int {
		s := strings.ToUpper(strings.TrimSpace(fmt.Sprint(v)))
		mult := 1
		switch {
		case strings.HasSuffix(s, "G"):
			mult, s = 1024, strings.TrimSuffix(s, "G")
		case strings.HasSuffix(s, "M"):
			s = strings.TrimSuffix(s, "M")
		}
		f, _ := strconv.ParseFloat(s, 64)
		return int(f * float64(mult))
	},
}

func scalar(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// yamlInner is s as JSON string content without the quotes: YAML's
// double-quoted strings take the same escapes.
func yamlInner(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

// shellQuote makes s one POSIX shell word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// oneLine refuses control characters (newlines above all) in a parameter:
// templates put values on one line of YAML or of a shell command.
func oneLine(label, s string) error {
	for _, c := range s {
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return api.BadRequest("%s must be a single line of text", label)
		}
	}
	return nil
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	}
	return 0
}

// coerce validates params against the schema and applies defaults.
func (t *Template) coerce(in map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for _, p := range t.Params {
		v, ok := in[p.Key]
		if !ok || v == nil || v == "" {
			v = p.Default
		}
		switch p.Type {
		case "int":
			if v == nil {
				v = 0
			} else {
				switch x := v.(type) {
				case string:
					n, err := strconv.Atoi(strings.TrimSpace(x))
					if err != nil {
						return nil, api.BadRequest("%s must be a number", p.Label)
					}
					v = n
				default:
					v = toInt(x)
				}
			}
		case "bool":
			switch x := v.(type) {
			case bool:
			case string:
				v = x == "true" || x == "1" || x == "yes" || x == "on"
			case nil:
				v = false
			default:
				v = toInt(x) != 0
			}
		case "list":
			switch x := v.(type) {
			case nil:
				v = []string{}
			case string:
				var l []string
				for _, s := range strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == '\n' }) {
					if s = strings.TrimSpace(s); s != "" {
						l = append(l, s)
					}
				}
				v = l
			case []any:
				l := make([]string, 0, len(x))
				for _, e := range x {
					if s := strings.TrimSpace(fmt.Sprint(e)); s != "" {
						l = append(l, s)
					}
				}
				v = l
			}
			if l, ok := v.([]string); ok {
				for _, s := range l {
					if err := oneLine(p.Label, s); err != nil {
						return nil, err
					}
				}
			}
		case "enum":
			s := fmt.Sprint(v)
			if v == nil {
				s = ""
			}
			valid := false
			for _, o := range p.Options {
				if strings.EqualFold(o, s) {
					s, valid = o, true
				}
			}
			if !valid {
				return nil, api.BadRequest("%s must be one of %s", p.Label, strings.Join(p.Options, ", "))
			}
			v = s
		default:
			if v == nil {
				v = ""
			} else {
				v = fmt.Sprint(v)
			}
			if err := oneLine(p.Label, v.(string)); err != nil {
				return nil, err
			}
		}
		if p.Required && (v == "" || v == nil) {
			return nil, api.BadRequest("%s is required", p.Label)
		}
		out[p.Key] = v
	}
	for k := range in {
		if _, ok := out[k]; !ok {
			return nil, api.BadRequest("unknown parameter %q for template %s", k, t.ID)
		}
	}
	return out, nil
}

// Rendered is the output of a template render.
type Rendered struct {
	Spec      pods.Spec      `json:"spec"`
	Endpoints []EndpointHint `json:"endpoints"`
	Params    map[string]any `json:"params"`
}

func renderString(name, src string, data map[string]any) (string, error) {
	tpl, err := template.New(name).Funcs(funcs).Option("missingkey=zero").Parse(src)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// Render produces a pod spec for name with the given params.
func (t *Template) Render(name string, params map[string]any) (*Rendered, error) {
	vals, err := t.coerce(params)
	if err != nil {
		return nil, err
	}
	out, err := renderString(t.ID, t.Pod, vals)
	if err != nil {
		return nil, fmt.Errorf("render %s: %w", t.ID, err)
	}
	var spec pods.Spec
	if err := yamlToJSON([]byte(out), &spec); err != nil {
		return nil, fmt.Errorf("render %s: invalid pod yaml: %w\n%s", t.ID, err, out)
	}
	for k, v := range spec.Env { // unset optional params leave empty env vars
		if v == "" {
			delete(spec.Env, k)
		}
	}
	spec.Name, spec.Template, spec.TemplateParams = name, t.ID, vals
	for _, s := range t.Secrets {
		spec.Secrets = append(spec.Secrets, pods.SecretRef{Name: s.Name, Env: s.Env, File: s.File})
	}
	r := &Rendered{Spec: spec, Params: vals, Endpoints: []EndpointHint{}}
	for _, e := range t.Endpoints {
		if e.When != "" {
			if !truthy(vals[e.When]) {
				continue
			}
		}
		ps, err := renderString(t.ID+"-ep", e.Port, vals)
		if err != nil {
			return nil, err
		}
		e.PortNum = toInt(ps)
		if e.PortNum == 0 {
			continue
		}
		r.Endpoints = append(r.Endpoints, e)
	}
	return r, nil
}

// ---- module ----

type custom struct {
	ID        string    `json:"id"`
	YAML      string    `json:"yaml"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
}

// Module implements core.Module.
type Module struct {
	c       *core.Core
	builtin map[string]*Template
	custom  store.Collection[custom]
	pods    *pods.Module
	secrets *secrets.Module
	// OnDeployed lets the endpoints module attach endpoints after a deploy.
	OnDeployed func(ctx context.Context, r *http.Request, pod *pods.Pod, req DeployRequest) ([]any, error)
}

// New returns the module.
func New() *Module { return &Module{builtin: map[string]*Template{}} }

func (m *Module) Name() string { return "templates" }

func (m *Module) Init(c *core.Core) error {
	m.c = c
	m.custom = store.NewCollection[custom](c.Store, "templates")
	m.pods, _ = c.Module("pods").(*pods.Module)
	m.secrets, _ = c.Module("secrets").(*secrets.Module)
	entries, err := builtinFS.ReadDir("builtin")
	if err != nil {
		return err
	}
	for _, e := range entries {
		b, _ := builtinFS.ReadFile("builtin/" + e.Name())
		t, err := Parse(b)
		if err != nil {
			return err
		}
		t.Builtin = true
		m.builtin[t.ID] = t
	}
	return nil
}

func (m *Module) Start(context.Context) error { return nil }
func (m *Module) Stop(context.Context) error  { return nil }

func (m *Module) Grants() []authz.Def {
	return []authz.Def{{Action: ActManage, Group: "Pods", Label: "Manage templates", Description: "Add and remove custom app templates"}}
}

// Get returns a template by id (custom templates override nothing; ids are unique).
func (m *Module) Get(id string) (*Template, bool) {
	if t, ok := m.builtin[id]; ok {
		return t, true
	}
	if c, ok, _ := m.custom.Get(id); ok {
		if t, err := Parse([]byte(c.YAML)); err == nil {
			return t, true
		}
	}
	return nil, false
}

// List returns all templates sorted by category then name.
func (m *Module) List() []*Template {
	var out []*Template
	for _, t := range m.builtin {
		out = append(out, t)
	}
	if l, err := m.custom.List(); err == nil {
		for _, c := range l {
			if t, err := Parse([]byte(c.YAML)); err == nil {
				out = append(out, t)
			}
		}
	}
	order := map[string]int{"games": 0, "web": 1, "data": 2, "dev": 3}
	sort.Slice(out, func(i, j int) bool {
		oi, oj := order[out[i].Category], order[out[j].Category]
		if oi != oj {
			return oi < oj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (m *Module) Routes(r chi.Router) {
	r.Route("/templates", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleList))
		r.Get("/{id}", api.Handler(m.handleGet))
		r.With(authz.Require(ActManage, authz.Any)).Post("/", api.Handler(m.handleAdd))
		r.With(authz.Require(ActManage, authz.Any)).Delete("/{id}", api.Handler(m.handleDelete))
	})
	r.With(authz.Authenticated, authz.Require(pods.ActCreate, authz.Any)).Post("/deploy", api.Handler(m.handleDeploy))
	r.With(authz.Authenticated).Post("/deploy/preview", api.Handler(m.handlePreview))
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) error {
	l := m.List()
	out := make([]Template, 0, len(l))
	for _, t := range l {
		c := *t
		c.Source = ""
		out = append(out, c)
	}
	api.OK(w, map[string]any{"templates": out})
	return nil
}

func (m *Module) handleGet(w http.ResponseWriter, r *http.Request) error {
	t, ok := m.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	api.OK(w, map[string]any{"template": t})
	return nil
}

func (m *Module) handleAdd(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		YAML string `json:"yaml"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	t, err := m.SaveCustom(in.YAML, authz.From(r.Context()).UserID)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusCreated, map[string]any{"template": t})
	return nil
}

// SaveCustom stores (or replaces) a custom template from its YAML.
func (m *Module) SaveCustom(src, by string) (*Template, error) {
	t, err := Parse([]byte(src))
	if err != nil {
		return nil, api.BadRequest("%v", err)
	}
	if _, ok := m.builtin[t.ID]; ok {
		return nil, api.Conflict("%q is a built-in template id", t.ID)
	}
	if err := m.custom.Put(t.ID, custom{ID: t.ID, YAML: src, CreatedBy: by, CreatedAt: time.Now().UTC()}); err != nil {
		return nil, err
	}
	return t, nil
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) error {
	id := chi.URLParam(r, "id")
	if _, ok := m.builtin[id]; ok {
		return api.BadRequest("built-in templates cannot be deleted")
	}
	if err := m.custom.Delete(id); err != nil {
		return err
	}
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// DeployRequest deploys a template as a new pod.
type DeployRequest struct {
	Template string         `json:"template"`
	Name     string         `json:"name"`
	Params   map[string]any `json:"params,omitempty"`
	Node     string         `json:"node,omitempty"`
	// Endpoints to create after the pod exists (handled by the endpoints module).
	Endpoints []json.RawMessage `json:"endpoints,omitempty"`
}

func (m *Module) render(req DeployRequest) (*Template, *Rendered, error) {
	t, ok := m.Get(req.Template)
	if !ok {
		return nil, nil, api.BadRequest("unknown template %q", req.Template)
	}
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	rd, err := t.Render(req.Name, req.Params)
	if err != nil {
		return nil, nil, err
	}
	rd.Spec.Node = req.Node
	return t, rd, nil
}

func (m *Module) handlePreview(w http.ResponseWriter, r *http.Request) error {
	var req DeployRequest
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	if req.Name == "" {
		req.Name = req.Template
	}
	if p := authz.From(r.Context()); !p.Can(pods.ActCreate, "*") && !p.Can(pods.ActManage, "pod:"+req.Name) {
		return api.ErrForbidden
	}
	t, rd, err := m.render(req)
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"spec": rd.Spec, "endpoints": rd.Endpoints, "notes": t.Notes})
	return nil
}

func (m *Module) handleDeploy(w http.ResponseWriter, r *http.Request) error {
	var req DeployRequest
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	t, rd, err := m.render(req)
	if err != nil {
		return err
	}
	// The same checks as creating the pod directly: a template (a custom
	// one, or its parameters) can produce any spec.
	p := authz.From(r.Context())
	if !pods.CanCreate(p, rd.Spec.Project, rd.Spec.Environment) {
		return api.E(http.StatusForbidden, "forbidden", "missing permission %s", pods.ActCreate)
	}
	if err := pods.CheckAdvanced(p, nil, rd.Spec.Advanced); err != nil {
		return err
	}
	if m.pods == nil {
		return api.E(http.StatusServiceUnavailable, "unavailable", "pods module unavailable")
	}
	start := len(t.Secrets) == 0
	rd.Spec.Start = &start
	pod, err := m.pods.Create(rd.Spec, p.UserID)
	if err != nil {
		return err
	}
	// Generated secrets live on the pod's node; create them, then start.
	if len(t.Secrets) > 0 {
		if pod.Node != m.c.NodeID || m.secrets == nil {
			_ = m.pods.Delete(pod.Name)
			return api.E(http.StatusNotImplemented, "remote_deploy", "deploy templates with generated secrets from the target node (pod scheduled on another node)")
		}
		for _, s := range t.Secrets {
			if _, err := m.secrets.Generate(secrets.ScopePod, pod.Name, s.Name, s.Generate, p.UserID); err != nil {
				_ = m.pods.Delete(pod.Name)
				return err
			}
		}
		if err := m.pods.SetDesired(pod.Name, pods.DesiredRunning); err != nil {
			return err
		}
	}
	var endpoints []any
	if m.OnDeployed != nil && len(req.Endpoints) > 0 {
		endpoints, err = m.OnDeployed(r.Context(), r, pod, req)
		if err != nil {
			api.JSON(w, http.StatusCreated, map[string]any{"pod": m.pods.ViewOf(*pod), "endpointError": err.Error(), "suggestedEndpoints": rd.Endpoints, "notes": t.Notes})
			return nil
		}
	}
	np, _ := m.pods.Get(pod.Name)
	api.JSON(w, http.StatusCreated, map[string]any{"pod": m.pods.ViewOf(np), "endpoints": endpoints, "suggestedEndpoints": rd.Endpoints, "notes": t.Notes})
	return nil
}
