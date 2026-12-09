// Package authz defines grants, principals and permission checks. It has no
// dependencies on the auth module so every module can enforce permissions.
package authz

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/mathiassol/cloudify/internal/api"
)

// Grant allows Action on Resource. Action may end in ".*" or be "*".
// Resource is "*", "<kind>:*" or "<kind>:<id>".
type Grant struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
}

// Match reports whether g permits action on resource.
func Match(g Grant, action, resource string) bool {
	return matchAction(g.Action, action) && matchResource(g.Resource, resource)
}

func matchAction(pat, action string) bool {
	if pat == "*" || pat == action {
		return true
	}
	if strings.HasSuffix(pat, ".*") {
		return strings.HasPrefix(action, strings.TrimSuffix(pat, "*"))
	}
	return false
}

// MatchResource reports whether a grant's resource pattern covers res.
func MatchResource(pat, res string) bool { return matchResource(pat, res) }

func matchResource(pat, res string) bool {
	if pat == "*" || pat == "" || pat == res {
		return true
	}
	if strings.HasSuffix(pat, ":*") {
		return strings.HasPrefix(res, strings.TrimSuffix(pat, "*"))
	}
	return false
}

// Principal is the authenticated caller.
type Principal struct {
	UserID    string  `json:"userId"`
	Username  string  `json:"username"`
	Owner     bool    `json:"owner"`
	Grants    []Grant `json:"grants"`
	SessionID string  `json:"-"`
	TokenID   string  `json:"-"`
	// Restricted is set while the user must finish 2FA enrolment.
	Restricted bool `json:"-"`
}

// Can reports whether p may perform action on resource, or on a resource
// that contains it (a pod's project or environment, see SetParents).
func (p *Principal) Can(action, resource string) bool {
	if p == nil {
		return false
	}
	if p.Owner {
		return true
	}
	if p.holds(action, resource) {
		return true
	}
	for _, parent := range Parents(resource) {
		if p.holds(action, parent) {
			return true
		}
	}
	return false
}

func (p *Principal) holds(action, resource string) bool {
	for _, g := range p.Grants {
		if Match(g, action, resource) {
			return true
		}
	}
	return false
}

var parentsFn atomic.Pointer[func(string) []string]

// SetParents installs the function that lists the resources containing a
// resource, so a grant on "project:shop" or "project:shop/prod" covers the
// pods in it. The pods module sets it.
func SetParents(f func(resource string) []string) { parentsFn.Store(&f) }

// Parents lists the resources that contain resource, innermost first.
// "project:<p>/<env>" is always inside "project:<p>".
func Parents(resource string) []string {
	var out []string
	if f := parentsFn.Load(); f != nil {
		out = (*f)(resource)
	}
	if rest, ok := strings.CutPrefix(resource, "project:"); ok {
		if p, _, ok := strings.Cut(rest, "/"); ok {
			out = append(out, "project:"+p)
		}
	}
	return out
}

// ProjectResource is the resource for a project, or one of its environments
// when env is set.
func ProjectResource(project, env string) string {
	if env == "" {
		return "project:" + project
	}
	return "project:" + project + "/" + env
}

// CanAny reports whether p holds action on at least one resource of kind
// (used for list endpoints that filter results).
func (p *Principal) CanAny(action string) bool {
	if p == nil {
		return false
	}
	if p.Owner {
		return true
	}
	for _, g := range p.Grants {
		if matchAction(g.Action, action) {
			return true
		}
	}
	return false
}

type ctxKey struct{}

// With stores p in ctx.
func With(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// From returns the principal in ctx or nil.
func From(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}

// Any is a resource function for actions not scoped to a resource.
func Any(*http.Request) string { return "*" }

// Require returns middleware enforcing action on the resource computed by res.
func Require(action string, res func(*http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := From(r.Context())
			if p == nil {
				api.Fail(w, api.ErrUnauthorized)
				return
			}
			if !p.Can(action, res(r)) {
				api.Fail(w, api.E(http.StatusForbidden, "forbidden", "missing permission %s", action))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Authenticated rejects requests without a principal.
func Authenticated(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if From(r.Context()) == nil {
			api.Fail(w, api.ErrUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Def documents one grantable action for the permission editor.
type Def struct {
	Action      string `json:"action"`
	Group       string `json:"group"`
	Label       string `json:"label"`
	Description string `json:"description"`
	// Kind is the resource kind this action can be scoped to ("pod", ...),
	// empty when it is cluster-wide only.
	Kind string `json:"kind,omitempty"`
}

var registry = struct {
	sync.Mutex
	defs map[string]Def
}{defs: map[string]Def{}}

// Register adds action definitions to the catalog.
func Register(defs ...Def) {
	registry.Lock()
	defer registry.Unlock()
	for _, d := range defs {
		registry.defs[d.Action] = d
	}
}

// Catalog returns all registered actions sorted by group then action.
func Catalog() []Def {
	registry.Lock()
	defer registry.Unlock()
	out := make([]Def, 0, len(registry.defs))
	for _, d := range registry.defs {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return out[i].Action < out[j].Action
	})
	return out
}
