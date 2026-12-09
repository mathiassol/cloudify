package auth

import (
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
)

// ActProjectAccess lets someone decide who can use a project.
const ActProjectAccess = "projects.access"

// Access levels for a project or one of its environments. Each is a fixed
// set of actions on the project's resource. None includes pods.advanced:
// privileged containers reach the server itself.
var accessLevels = map[string][]string{
	"viewer": {"pods.view", "pods.logs", "endpoints.view", "secrets.view"},
	"developer": {"pods.view", "pods.logs", "endpoints.view", "secrets.view",
		"pods.create", "pods.manage", "pods.terminal", "pods.files.read", "pods.files.write", "endpoints.manage", "secrets.write"},
	"admin": {"pods.view", "pods.logs", "endpoints.view", "secrets.view",
		"pods.create", "pods.manage", "pods.terminal", "pods.files.read", "pods.files.write", "endpoints.manage", "secrets.write",
		"pods.delete", "secrets.reveal", ActProjectAccess},
}

var levelOrder = []string{"admin", "developer", "viewer"}

// levelOf names the preset a set of actions equals, or "custom".
func levelOf(actions []string) string {
	for _, l := range levelOrder {
		want := slices.Clone(accessLevels[l])
		sort.Strings(want)
		if slices.Equal(want, actions) {
			return l
		}
	}
	return "custom"
}

// ProjectMember is one person's access to a project or one environment.
type ProjectMember struct {
	UserID      string   `json:"userId"`
	Username    string   `json:"username"`
	DisplayName string   `json:"displayName,omitempty"`
	Environment string   `json:"environment,omitempty"` // empty: the whole project
	Level       string   `json:"level"`                 // viewer, developer, admin or custom
	Actions     []string `json:"actions"`
}

// RoleAccess is a role that grants something on the project.
type RoleAccess struct {
	RoleID      string   `json:"roleId"`
	Name        string   `json:"name"`
	Environment string   `json:"environment,omitempty"`
	Actions     []string `json:"actions"`
}

func (m *Module) accessRoutes(r chi.Router) {
	r.Route("/access/projects/{project}", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleProjectAccess))
		r.Put("/", api.Handler(m.handleSetProjectAccess))
	})
}

// projectEnvs returns a project's environments, read straight from the
// store so this module does not depend on the pods module.
func (m *Module) projectEnvs(id string) ([]string, bool) {
	raw, ok, err := m.c.Store.GetRaw("projects", id)
	if err != nil || !ok {
		return nil, false
	}
	var p struct {
		Environments []string `json:"environments"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return nil, false
	}
	return p.Environments, true
}

// mayShare reports whether p may change access to resource.
func mayShare(p *authz.Principal, resource string) bool {
	return p.Can(ActProjectAccess, resource) || p.Can(ActUsersManage, "*")
}

// splitScope maps a grant resource to the environment it covers in project
// (ok false when it is not about the project).
func splitScope(resource, project string) (env string, ok bool) {
	base := authz.ProjectResource(project, "")
	if resource == base {
		return "", true
	}
	if e, found := strings.CutPrefix(resource, base+"/"); found && e != "" {
		return e, true
	}
	return "", false
}

func (m *Module) handleProjectAccess(w http.ResponseWriter, r *http.Request) error {
	project := chi.URLParam(r, "project")
	envs, ok := m.projectEnvs(project)
	if !ok {
		return api.ErrNotFound
	}
	p := authz.From(r.Context())
	// Anyone who may share the project, or any of its environments, sees
	// the whole list.
	allowed := mayShare(p, authz.ProjectResource(project, ""))
	for _, e := range envs {
		allowed = allowed || mayShare(p, authz.ProjectResource(project, e))
	}
	if !allowed {
		return api.ErrForbidden
	}
	users, err := m.users.List()
	if err != nil {
		return err
	}
	members := []ProjectMember{}
	for _, u := range users {
		byEnv := map[string][]string{}
		for _, g := range u.Grants {
			if env, ok := splitScope(g.Resource, project); ok {
				byEnv[env] = append(byEnv[env], g.Action)
			}
		}
		for env, actions := range byEnv {
			sort.Strings(actions)
			members = append(members, ProjectMember{UserID: u.ID, Username: u.Username, DisplayName: u.DisplayName,
				Environment: env, Level: levelOf(actions), Actions: actions})
		}
	}
	sort.Slice(members, func(i, j int) bool {
		if members[i].Username != members[j].Username {
			return members[i].Username < members[j].Username
		}
		return members[i].Environment < members[j].Environment
	})
	roles := []RoleAccess{}
	if rl, err := m.roles.List(); err == nil {
		for _, role := range rl {
			byEnv := map[string][]string{}
			for _, g := range role.Grants {
				if env, ok := splitScope(g.Resource, project); ok {
					byEnv[env] = append(byEnv[env], g.Action)
				}
			}
			for env, actions := range byEnv {
				sort.Strings(actions)
				roles = append(roles, RoleAccess{RoleID: role.ID, Name: role.Name, Environment: env, Actions: actions})
			}
		}
	}
	levels := map[string][]string{}
	for l, a := range accessLevels {
		levels[l] = a
	}
	api.OK(w, map[string]any{"members": members, "roles": roles, "environments": envs, "levels": levels})
	return nil
}

// AccessInput sets one person's access to a project or environment.
type AccessInput struct {
	UserID string `json:"userId"`
	// Username may be given instead of UserID (project admins often cannot
	// list users).
	Username    string `json:"username,omitempty"`
	Environment string `json:"environment,omitempty"`
	// Level is viewer, developer or admin; empty removes the access.
	Level string `json:"level"`
}

func (m *Module) handleSetProjectAccess(w http.ResponseWriter, r *http.Request) error {
	project := chi.URLParam(r, "project")
	envs, ok := m.projectEnvs(project)
	if !ok {
		return api.ErrNotFound
	}
	var in AccessInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if in.Environment != "" && !slices.Contains(envs, in.Environment) {
		return api.BadRequest("project %s has no environment %q", project, in.Environment)
	}
	actions, known := accessLevels[in.Level]
	if in.Level != "" && !known {
		return api.BadRequest("level must be viewer, developer or admin")
	}
	resource := authz.ProjectResource(project, in.Environment)
	p := authz.From(r.Context())
	if !mayShare(p, resource) {
		return api.E(http.StatusForbidden, "forbidden", "you may not change who can use %s", strings.TrimPrefix(resource, "project:"))
	}
	if in.UserID == "" && in.Username != "" {
		byName, err := m.userByName(in.Username)
		if err != nil {
			return err
		}
		if byName != nil {
			in.UserID = byName.ID
		}
	}
	u, ok, err := m.users.Get(in.UserID)
	if err != nil {
		return err
	}
	if !ok {
		return api.BadRequest("no such user")
	}
	if u.Owner {
		return api.BadRequest("the owner can already do everything")
	}
	add := make([]authz.Grant, 0, len(actions))
	for _, a := range actions {
		add = append(add, authz.Grant{Action: a, Resource: resource})
	}
	if err := checkDelegation(p, add); err != nil {
		return err
	}
	// Taking access away is limited the same way: only what you hold.
	var keep []authz.Grant
	for _, g := range u.Grants {
		if g.Resource != resource {
			keep = append(keep, g)
			continue
		}
		if !p.Can(g.Action, g.Resource) {
			return api.E(http.StatusForbidden, "forbidden", "you cannot remove %s on %s because you do not hold it", g.Action, g.Resource)
		}
	}
	grants := append(keep, add...)
	if grants == nil {
		grants = []authz.Grant{}
	}
	if err := m.users.Patch(u.ID, map[string]any{"grants": grants}); err != nil {
		return err
	}
	m.Audit(r, "project.access", resource, map[string]any{"user": u.Username, "level": in.Level})
	api.OK(w, map[string]any{"ok": true})
	return nil
}
