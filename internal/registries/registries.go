// Package registries stores logins for private container registries (GHCR,
// Docker Hub, GitLab, self-hosted). Passwords and tokens are sealed with the
// cluster key, replicated to every server, and used when a pod's image is
// pulled.
package registries

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/store"
)

// ActManage is the permission for registry logins (cluster settings).
const ActManage = "settings.manage"

// Registry is a stored login. Sealed holds the encrypted password or token.
type Registry struct {
	Host        string    `json:"host"`
	Username    string    `json:"username"`
	Sealed      string    `json:"sealed,omitempty"`
	Insecure    bool      `json:"insecure,omitempty"` // plain HTTP (a registry on a private network)
	Description string    `json:"description,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	UpdatedBy   string    `json:"updatedBy,omitempty"`
}

// View is a login without its secret.
type View struct {
	Host        string    `json:"host"`
	Username    string    `json:"username,omitempty"`
	Insecure    bool      `json:"insecure,omitempty"`
	Description string    `json:"description,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	UpdatedBy   string    `json:"updatedBy,omitempty"`
}

func (g Registry) view() View {
	return View{Host: g.Host, Username: g.Username, Insecure: g.Insecure, Description: g.Description, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt, UpdatedBy: g.UpdatedBy}
}

var hostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)

// Module implements core.Module and rt.RegistryAuth.
type Module struct {
	c    *core.Core
	regs store.Collection[Registry]
}

// New returns the module.
func New() *Module { return &Module{} }

func (m *Module) Name() string { return "registries" }

func (m *Module) Init(c *core.Core) error {
	m.c = c
	m.regs = store.NewCollection[Registry](c.Store, "registries")
	if pm, ok := c.Module("pods").(*pods.Module); ok {
		pm.Registries = m
	}
	return nil
}

func (m *Module) Start(context.Context) error { return nil }
func (m *Module) Stop(context.Context) error  { return nil }

func (m *Module) seal(host, secret string) (string, error) {
	return m.c.Keys.Seal([]byte(secret), []byte("registry:"+host))
}

func (m *Module) open(g Registry) (string, error) {
	b, err := m.c.Keys.Open(g.Sealed, []byte("registry:"+g.Host))
	return string(b), err
}

// Credentials returns the stored login for host (empty when there is none,
// so the pull is anonymous).
func (m *Module) Credentials(host string) (string, string, error) {
	g, ok, err := m.regs.Get(rt.RegistryHost(host))
	if err != nil || !ok || g.Username == "" {
		return "", "", err
	}
	secret, err := m.open(g)
	if err != nil {
		return "", "", err
	}
	return g.Username, secret, nil
}

// Insecure reports a registry that is reached over plain HTTP.
func (m *Module) Insecure(host string) bool {
	g, ok, _ := m.regs.Get(rt.RegistryHost(host))
	return ok && g.Insecure
}

// Input sets a login. An empty secret keeps the stored one. A registry on
// a private network may be marked Insecure (plain HTTP) and then needs no
// login.
type Input struct {
	Host        string `json:"host"`
	Username    string `json:"username"`
	Secret      string `json:"secret,omitempty"`
	Insecure    bool   `json:"insecure,omitempty"`
	Description string `json:"description,omitempty"`
}

// Set validates and stores a login.
func (m *Module) Set(in Input, by string) (View, error) {
	host := rt.RegistryHost(in.Host)
	if !hostRe.MatchString(host) {
		return View{}, api.BadRequest("registry must be a host name such as ghcr.io, docker.io or registry.example.com:5000")
	}
	in.Username = strings.TrimSpace(in.Username)
	if (in.Username == "" && !in.Insecure) || len(in.Username) > 256 {
		return View{}, api.BadRequest("a username is required")
	}
	if in.Insecure && (host == "docker.io" || host == "ghcr.io" || host == "quay.io" || host == "registry.gitlab.com") {
		return View{}, api.BadRequest("%s only speaks HTTPS", host)
	}
	if len(in.Secret) > 8192 {
		return View{}, api.BadRequest("password or token is too long")
	}
	now := time.Now().UTC()
	g, ok, _ := m.regs.Get(host)
	if !ok {
		g = Registry{Host: host, CreatedAt: now}
	}
	switch {
	case in.Username == "":
		g.Sealed = "" // no login: anonymous pulls over plain HTTP
	case in.Secret == "" && (g.Sealed == "" || g.Username == ""):
		return View{}, api.BadRequest("a password or access token is required")
	case in.Secret != "":
		sealed, err := m.seal(host, in.Secret)
		if err != nil {
			return View{}, err
		}
		g.Sealed = sealed
	}
	g.Username, g.Insecure, g.Description, g.UpdatedAt, g.UpdatedBy = in.Username, in.Insecure, strings.TrimSpace(in.Description), now, by
	if err := m.regs.Put(host, g); err != nil {
		return View{}, err
	}
	return g.view(), nil
}

func (m *Module) Routes(r chi.Router) {
	r.Route("/registries", func(r chi.Router) {
		r.Use(authz.Authenticated, authz.Require(ActManage, authz.Any))
		r.Get("/", api.Handler(m.handleList))
		r.Put("/", api.Handler(m.handleSet))
		r.Post("/test", api.Handler(m.handleTest))
		r.Delete("/{host}", api.Handler(m.handleDelete))
	})
}

func (m *Module) handleList(w http.ResponseWriter, _ *http.Request) error {
	all, err := m.regs.List()
	if err != nil {
		return err
	}
	out := make([]View, 0, len(all))
	for _, g := range all {
		out = append(out, g.view())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	api.JSON(w, http.StatusOK, map[string]any{"registries": out})
	return nil
}

func (m *Module) handleSet(w http.ResponseWriter, r *http.Request) error {
	var in Input
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	v, err := m.Set(in, authz.From(r.Context()).UserID)
	if err != nil {
		return err
	}
	m.c.Audit(r, "registry.set", v.Host, map[string]any{"username": v.Username})
	api.JSON(w, http.StatusOK, map[string]any{"registry": v})
	return nil
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) error {
	host := rt.RegistryHost(chi.URLParam(r, "host"))
	if _, ok, _ := m.regs.Get(host); !ok {
		return api.ErrNotFound
	}
	if err := m.regs.Delete(host); err != nil {
		return err
	}
	m.c.Audit(r, "registry.delete", host, nil)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// TestInput checks that an image can be resolved. Without Username the
// stored login for the image's registry is used; with it, the given login
// (an unsaved form) is tried.
type TestInput struct {
	Image    string `json:"image"`
	Username string `json:"username,omitempty"`
	Secret   string `json:"secret,omitempty"`
	Host     string `json:"host,omitempty"`     // whose stored secret to reuse with a new username
	Insecure *bool  `json:"insecure,omitempty"` // try plain HTTP (an unsaved form); nil: as saved
}

// TestResult reports what the registry answered.
type TestResult struct {
	OK      bool   `json:"ok"`
	Image   string `json:"image"`
	Host    string `json:"host"`
	Digest  string `json:"digest,omitempty"`
	Login   string `json:"login"` // "stored", "given" or "anonymous"
	Message string `json:"message,omitempty"`
}

func (m *Module) handleTest(w http.ResponseWriter, r *http.Request) error {
	var in TestInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	res, err := m.Test(r.Context(), in)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusOK, res)
	return nil
}

// Test resolves an image's manifest with a login, without pulling it.
func (m *Module) Test(ctx context.Context, in TestInput) (TestResult, error) {
	named, err := reference.ParseDockerRef(strings.TrimSpace(in.Image))
	if err != nil {
		return TestResult{}, api.BadRequest("not an image reference: %v", err)
	}
	ref := named.String()
	host := rt.RegistryHost(reference.Domain(named))
	res := TestResult{Image: ref, Host: host, Login: "anonymous"}
	auth := &testAuth{m: m, host: host}
	if u, _, _ := m.Credentials(host); u != "" {
		res.Login = "stored"
	}
	if in.Insecure != nil {
		auth.insecure = in.Insecure
	}
	if in.Username != "" {
		secret := in.Secret
		if secret == "" {
			// Editing a saved login without retyping the secret.
			_, stored, err := m.Credentials(firstNonEmpty(in.Host, host))
			if err != nil {
				return TestResult{}, err
			}
			secret = stored
		}
		auth.given, auth.user, auth.secret = true, in.Username, secret
		res.Login = "given"
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, desc, err := rt.Resolver(auth).Resolve(ctx, ref)
	if err != nil {
		res.Message = explain(err)
		return res, nil
	}
	res.OK, res.Digest = true, desc.Digest.String()
	return res, nil
}

// testAuth is the saved settings, optionally overridden for one host by an
// unsaved form.
type testAuth struct {
	m            *Module
	host         string
	given        bool
	user, secret string
	insecure     *bool
}

func (a *testAuth) Credentials(h string) (string, string, error) {
	if a.given && h == a.host {
		return a.user, a.secret, nil
	}
	return a.m.Credentials(h)
}

func (a *testAuth) Insecure(h string) bool {
	if a.insecure != nil && h == a.host {
		return *a.insecure
	}
	return a.m.Insecure(h)
}

func explain(err error) string {
	msg := err.Error()
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "401") || strings.Contains(low, "unauthorized") || strings.Contains(low, "authorization failed"):
		return "The registry refused the login (wrong username, password or token, or the token lacks read access): " + msg
	case strings.Contains(low, "403") || strings.Contains(low, "denied"):
		return "Access denied: the account cannot read this image: " + msg
	case strings.Contains(low, "not found"):
		return "Image not found (or private and no login was given): " + msg
	case errors.Is(err, context.DeadlineExceeded):
		return "The registry did not answer within 20 seconds."
	}
	return msg
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
