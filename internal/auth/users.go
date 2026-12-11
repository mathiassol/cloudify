package auth

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
)

var usernameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,31}$`)

// ValidUsername checks the username format (lowercase, 2-32 chars).
func ValidUsername(s string) bool { return usernameRe.MatchString(s) }

// CreateUserInput is used by the API, setup wizard and invites.
type CreateUserInput struct {
	Username    string        `json:"username"`
	Password    string        `json:"password"`
	DisplayName string        `json:"displayName,omitempty"`
	Require2FA  bool          `json:"require2fa,omitempty"`
	Roles       []string      `json:"roles,omitempty"`
	Grants      []authz.Grant `json:"grants,omitempty"`
	Owner       bool          `json:"-"`
	CreatedBy   string        `json:"-"`
}

// CreateUser validates and stores a new user.
func (m *Module) CreateUser(in CreateUserInput) (*User, error) {
	name := strings.ToLower(strings.TrimSpace(in.Username))
	if !ValidUsername(name) {
		return nil, api.BadRequest("username must be 2-32 chars: lowercase letters, digits, '.', '_' or '-'")
	}
	if err := ValidatePassword(in.Password); err != nil {
		return nil, err
	}
	if existing, err := m.userByName(name); err != nil {
		return nil, err
	} else if existing != nil {
		return nil, api.Conflict("username %q is taken", name)
	}
	for _, rid := range in.Roles {
		if _, ok, _ := m.roles.Get(rid); !ok {
			return nil, api.BadRequest("unknown role %q", rid)
		}
	}
	u := User{ID: ids.New(), Username: name, DisplayName: strings.TrimSpace(in.DisplayName), PasswordHash: HashPassword(in.Password),
		Owner: in.Owner, Require2FA: in.Require2FA, Roles: in.Roles, Grants: normGrants(in.Grants), CreatedAt: m.now().UTC(), CreatedBy: in.CreatedBy}
	if err := m.users.Put(u.ID, u); err != nil {
		return nil, err
	}
	return &u, nil
}

// HasUsers reports whether any account exists (setup wizard).
func (m *Module) HasUsers() bool {
	l, _ := m.users.List()
	return len(l) > 0
}

func normGrants(gs []authz.Grant) []authz.Grant {
	out := []authz.Grant{}
	seen := map[authz.Grant]bool{}
	for _, g := range gs {
		g.Action, g.Resource = strings.TrimSpace(g.Action), strings.TrimSpace(g.Resource)
		if g.Resource == "" {
			g.Resource = "*"
		}
		if g.Action == "" || seen[g] {
			continue
		}
		seen[g] = true
		out = append(out, g)
	}
	return out
}

// checkDelegation ensures the caller holds every grant they hand out, which
// prevents privilege escalation by users with users.manage / roles.manage.
func checkDelegation(p *authz.Principal, gs []authz.Grant) error {
	for _, g := range gs {
		if !p.Can(g.Action, g.Resource) {
			return api.E(http.StatusForbidden, "forbidden", "you cannot grant %s on %s because you do not hold it", g.Action, g.Resource)
		}
	}
	return nil
}

// checkTarget refuses taking over or locking out an account that holds
// permissions the caller does not: setting its password or resetting its
// 2FA would let the caller sign in as it, and disabling or deleting it
// would let them remove someone above them.
func (m *Module) checkTarget(p *authz.Principal, u *User, what string) error {
	if u.Owner && !p.Owner {
		return api.E(http.StatusForbidden, "forbidden", "only an owner can %s an owner account", what)
	}
	for _, g := range m.effectiveGrants(u) {
		if !p.Can(g.Action, g.Resource) {
			return api.E(http.StatusForbidden, "forbidden", "you cannot %s %s: they hold %s on %s, which you do not", what, u.Username, g.Action, g.Resource)
		}
	}
	return nil
}

func (m *Module) checkRoleDelegation(p *authz.Principal, roleIDs []string) error {
	for _, rid := range roleIDs {
		role, ok, _ := m.roles.Get(rid)
		if !ok {
			return api.BadRequest("unknown role %q", rid)
		}
		if err := checkDelegation(p, role.Grants); err != nil {
			return err
		}
	}
	return nil
}

func (m *Module) handleUserList(w http.ResponseWriter, r *http.Request) error {
	l, err := m.users.List()
	if err != nil {
		return err
	}
	out := make([]UserView, 0, len(l))
	for i := range l {
		out = append(out, m.view(&l[i]))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Owner != out[j].Owner {
			return out[i].Owner
		}
		return out[i].Username < out[j].Username
	})
	api.OK(w, map[string]any{"users": out})
	return nil
}

func (m *Module) handleUserGet(w http.ResponseWriter, r *http.Request) error {
	u, err := m.users.MustGet(chi.URLParam(r, "id"))
	if err != nil {
		return api.ErrNotFound
	}
	v := m.view(&u)
	api.OK(w, map[string]any{"user": v, "effectiveGrants": m.effectiveGrants(&u)})
	return nil
}

func (m *Module) handleUserCreate(w http.ResponseWriter, r *http.Request) error {
	var in CreateUserInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	p := authz.From(r.Context())
	if err := checkDelegation(p, normGrants(in.Grants)); err != nil {
		return err
	}
	if err := m.checkRoleDelegation(p, in.Roles); err != nil {
		return err
	}
	in.CreatedBy = p.UserID
	u, err := m.CreateUser(in)
	if err != nil {
		return err
	}
	m.Audit(r, "users.created", u.Username, nil)
	api.JSON(w, http.StatusCreated, map[string]any{"user": m.view(u)})
	return nil
}

type userPatch struct {
	DisplayName *string        `json:"displayName"`
	Disabled    *bool          `json:"disabled"`
	Require2FA  *bool          `json:"require2fa"`
	Roles       *[]string      `json:"roles"`
	Grants      *[]authz.Grant `json:"grants"`
}

func (m *Module) handleUserPatch(w http.ResponseWriter, r *http.Request) error {
	var in userPatch
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	p := authz.From(r.Context())
	u, err := m.users.MustGet(chi.URLParam(r, "id"))
	if err != nil {
		return api.ErrNotFound
	}
	if u.Owner && !p.Owner {
		return api.E(http.StatusForbidden, "forbidden", "only the owner can edit the owner account")
	}
	fields := map[string]any{}
	if in.DisplayName != nil {
		fields["displayName"] = strings.TrimSpace(*in.DisplayName)
	}
	if in.Disabled != nil {
		if u.Owner && *in.Disabled {
			return api.BadRequest("the owner account cannot be disabled")
		}
		if u.ID == p.UserID && *in.Disabled {
			return api.BadRequest("you cannot disable yourself")
		}
		if *in.Disabled != u.Disabled {
			what := "enable"
			if *in.Disabled {
				what = "disable"
			}
			if err := m.checkTarget(p, &u, what); err != nil {
				return err
			}
		}
		fields["disabled"] = *in.Disabled
	}
	if in.Require2FA != nil {
		fields["require2fa"] = *in.Require2FA
	}
	if in.Roles != nil {
		if err := m.checkRoleDelegation(p, *in.Roles); err != nil {
			return err
		}
		fields["roles"] = *in.Roles
	}
	if in.Grants != nil {
		gs := normGrants(*in.Grants)
		if err := checkDelegation(p, gs); err != nil {
			return err
		}
		fields["grants"] = gs
	}
	if err := m.users.Patch(u.ID, fields); err != nil {
		return err
	}
	if in.Disabled != nil && *in.Disabled {
		m.revokeSessions(u.ID, "")
	}
	m.Audit(r, "users.updated", u.Username, map[string]any{"fields": keys(fields)})
	u, _ = m.users.MustGet(u.ID)
	api.OK(w, map[string]any{"user": m.view(&u), "effectiveGrants": m.effectiveGrants(&u)})
	return nil
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (m *Module) handleUserDelete(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	u, err := m.users.MustGet(chi.URLParam(r, "id"))
	if err != nil {
		return api.ErrNotFound
	}
	if u.Owner {
		return api.BadRequest("the owner account cannot be deleted")
	}
	if u.ID == p.UserID {
		return api.BadRequest("you cannot delete yourself")
	}
	if err := m.checkTarget(p, &u, "delete"); err != nil {
		return err
	}
	m.revokeSessions(u.ID, "")
	if l, _ := m.pats.FindBy("userId", u.ID); l != nil {
		for _, t := range l {
			_ = m.pats.Patch(t.ID, map[string]any{"revoked": true})
		}
	}
	if l, _ := m.passkeys.FindBy("userId", u.ID); l != nil {
		for _, pk := range l {
			_ = m.passkeys.Delete(pk.ID)
		}
	}
	if err := m.users.Delete(u.ID); err != nil {
		return err
	}
	m.Audit(r, "users.deleted", u.Username, nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

func (m *Module) handleUserSetPassword(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Password string `json:"password"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	p := authz.From(r.Context())
	u, err := m.users.MustGet(chi.URLParam(r, "id"))
	if err != nil {
		return api.ErrNotFound
	}
	if err := m.checkTarget(p, &u, "set the password of"); err != nil {
		return err
	}
	if err := ValidatePassword(in.Password); err != nil {
		return err
	}
	if err := m.users.Patch(u.ID, map[string]any{"passwordHash": HashPassword(in.Password)}); err != nil {
		return err
	}
	m.revokeSessions(u.ID, p.SessionID)
	m.Audit(r, "users.password_reset", u.Username, nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

func (m *Module) handleUserReset2FA(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	u, err := m.users.MustGet(chi.URLParam(r, "id"))
	if err != nil {
		return api.ErrNotFound
	}
	if err := m.checkTarget(p, &u, "reset the two-factor sign-in of"); err != nil {
		return err
	}
	if err := m.users.Patch(u.ID, map[string]any{"totpSealed": nil, "totpPending": nil, "recovery": nil}); err != nil {
		return err
	}
	if l, _ := m.passkeys.FindBy("userId", u.ID); l != nil {
		for _, pk := range l {
			_ = m.passkeys.Delete(pk.ID)
		}
	}
	m.revokeSessions(u.ID, "")
	m.Audit(r, "users.2fa_reset", u.Username, nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// ---- roles ----

type roleInput struct {
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Grants      []authz.Grant `json:"grants"`
}

func (m *Module) handleRoleList(w http.ResponseWriter, r *http.Request) error {
	l, err := m.roles.List()
	if err != nil {
		return err
	}
	sort.Slice(l, func(i, j int) bool { return l[i].Name < l[j].Name })
	if l == nil {
		l = []Role{}
	}
	api.OK(w, map[string]any{"roles": l})
	return nil
}

func (m *Module) handleRoleCreate(w http.ResponseWriter, r *http.Request) error {
	var in roleInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 48 {
		return api.BadRequest("role name must be 1-48 characters")
	}
	gs := normGrants(in.Grants)
	if err := checkDelegation(authz.From(r.Context()), gs); err != nil {
		return err
	}
	role := Role{ID: ids.New(), Name: in.Name, Description: in.Description, Grants: gs, CreatedAt: m.now().UTC()}
	if err := m.roles.Put(role.ID, role); err != nil {
		return err
	}
	m.Audit(r, "roles.created", role.Name, nil)
	api.JSON(w, http.StatusCreated, map[string]any{"role": role})
	return nil
}

func (m *Module) handleRolePatch(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name        *string        `json:"name"`
		Description *string        `json:"description"`
		Grants      *[]authz.Grant `json:"grants"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	role, err := m.roles.MustGet(chi.URLParam(r, "id"))
	if err != nil {
		return api.ErrNotFound
	}
	if in.Name != nil {
		role.Name = strings.TrimSpace(*in.Name)
		if role.Name == "" || len(role.Name) > 48 {
			return api.BadRequest("role name must be 1-48 characters")
		}
	}
	if in.Description != nil {
		role.Description = *in.Description
	}
	if in.Grants != nil {
		role.Grants = normGrants(*in.Grants)
		if err := checkDelegation(authz.From(r.Context()), role.Grants); err != nil {
			return err
		}
	}
	if err := m.roles.Put(role.ID, role); err != nil {
		return err
	}
	m.Audit(r, "roles.updated", role.Name, nil)
	api.OK(w, map[string]any{"role": role})
	return nil
}

func (m *Module) handleRoleDelete(w http.ResponseWriter, r *http.Request) error {
	id := chi.URLParam(r, "id")
	role, err := m.roles.MustGet(id)
	if err != nil {
		return api.ErrNotFound
	}
	users, _ := m.users.List()
	for _, u := range users {
		for i, rid := range u.Roles {
			if rid == id {
				rest := append(append([]string{}, u.Roles[:i]...), u.Roles[i+1:]...)
				_ = m.users.Patch(u.ID, map[string]any{"roles": rest})
				break
			}
		}
	}
	if err := m.roles.Delete(id); err != nil {
		return err
	}
	m.Audit(r, "roles.deleted", role.Name, nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// ---- invites ----

// InvitePrefix prefixes invite tokens.
const InvitePrefix = "cfy_inv_"

type inviteInput struct {
	Note       string        `json:"note"`
	ExpiresIn  int           `json:"expiresInHours"`
	Require2FA bool          `json:"require2fa"`
	Roles      []string      `json:"roles"`
	Grants     []authz.Grant `json:"grants"`
}

func (m *Module) handleInviteCreate(w http.ResponseWriter, r *http.Request) error {
	var in inviteInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	p := authz.From(r.Context())
	gs := normGrants(in.Grants)
	if err := checkDelegation(p, gs); err != nil {
		return err
	}
	if err := m.checkRoleDelegation(p, in.Roles); err != nil {
		return err
	}
	if in.ExpiresIn <= 0 {
		in.ExpiresIn = 72
	}
	if in.ExpiresIn > 24*30 {
		return api.BadRequest("invites can last at most 30 days")
	}
	token := ids.Secret(InvitePrefix, 20)
	inv := Invite{ID: sha(token), Note: truncate(in.Note, 120), CreatedBy: p.UserID, CreatedAt: m.now().UTC(),
		ExpiresAt: m.now().UTC().Add(time.Duration(in.ExpiresIn) * time.Hour), Require2FA: in.Require2FA, Roles: in.Roles, Grants: gs}
	if err := m.invites.Put(inv.ID, inv); err != nil {
		return err
	}
	m.Audit(r, "invites.created", inv.Note, nil)
	api.JSON(w, http.StatusCreated, map[string]any{"invite": inv, "token": token, "path": "/invite/" + token, "url": BaseURL(r) + "/invite/" + token})
	return nil
}

// BaseURL derives the external base URL from the request.
func BaseURL(r *http.Request) string {
	// Behind cloudflared requests carry CF/X-Forwarded headers (HTTPS at the
	// edge); a direct plain-HTTP request (LAN or localhost) stays http.
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" || r.Header.Get("CF-Connecting-IP") != "" || r.Header.Get("Cf-Ray") != "" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (m *Module) handleInviteList(w http.ResponseWriter, r *http.Request) error {
	l, err := m.invites.List()
	if err != nil {
		return err
	}
	sort.Slice(l, func(i, j int) bool { return l[i].CreatedAt.After(l[j].CreatedAt) })
	if l == nil {
		l = []Invite{}
	}
	api.OK(w, map[string]any{"invites": l})
	return nil
}

func (m *Module) handleInviteRevoke(w http.ResponseWriter, r *http.Request) error {
	inv, err := m.invites.MustGet(chi.URLParam(r, "id"))
	if err != nil {
		return api.ErrNotFound
	}
	if err := m.invites.Patch(inv.ID, map[string]any{"revoked": true}); err != nil {
		return err
	}
	m.Audit(r, "invites.revoked", inv.Note, nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

func (m *Module) validInvite(token string) (*Invite, error) {
	inv, ok, _ := m.invites.Get(sha(token))
	if !ok || inv.Revoked || inv.UsedAt != nil || m.now().After(inv.ExpiresAt) {
		return nil, api.E(http.StatusGone, "invite_invalid", "this invite link is invalid, used or expired")
	}
	return &inv, nil
}

func (m *Module) handleInviteInfo(w http.ResponseWriter, r *http.Request) error {
	inv, err := m.validInvite(chi.URLParam(r, "token"))
	if err != nil {
		return err
	}
	inviter := ""
	if u, ok, _ := m.users.Get(inv.CreatedBy); ok {
		inviter = u.Username
		if u.DisplayName != "" {
			inviter = u.DisplayName
		}
	}
	api.OK(w, map[string]any{"valid": true, "invitedBy": inviter, "require2fa": inv.Require2FA || m.settings().Require2FA, "expiresAt": inv.ExpiresAt})
	return nil
}

func (m *Module) handleInviteAccept(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		DisplayName string `json:"displayName"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	// Serialise accepts on this node and claim the invite before creating the
	// account so concurrent accepts of the same link cannot both succeed here.
	inviteMu.Lock()
	inv, err := m.validInvite(chi.URLParam(r, "token"))
	if err != nil {
		inviteMu.Unlock()
		return err
	}
	if err := ValidatePassword(in.Password); err != nil {
		inviteMu.Unlock()
		return err
	}
	now := m.now().UTC()
	if err := m.invites.Patch(inv.ID, map[string]any{"usedAt": now}); err != nil {
		inviteMu.Unlock()
		return err
	}
	inviteMu.Unlock()
	u, err := m.CreateUser(CreateUserInput{Username: in.Username, Password: in.Password, DisplayName: in.DisplayName,
		Require2FA: inv.Require2FA, Roles: inv.Roles, Grants: inv.Grants, CreatedBy: inv.CreatedBy})
	if err != nil {
		_ = m.invites.Patch(inv.ID, map[string]any{"usedAt": nil}) // release the claim
		return err
	}
	_ = m.invites.Patch(inv.ID, map[string]any{"usedBy": u.ID})
	m.Audit(r, "invites.accepted", u.Username, nil)
	return m.completeLogin(w, r, u, "invite")
}

// Owner returns the owner account.
func (m *Module) Owner() (*User, error) {
	l, err := m.users.FindBy("owner", true)
	if err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, api.ErrNotFound
	}
	return &l[0], nil
}

var inviteMu sync.Mutex

// UsersWith returns the enabled users that hold action (unscoped), owners
// included. Other modules use it to act on permissions (e.g. server SSH keys).
func (m *Module) UsersWith(action string) []User {
	l, _ := m.users.List()
	var out []User
	for i := range l {
		u := l[i]
		if u.Disabled {
			continue
		}
		if m.principalFor(&u).Can(action, "*") {
			out = append(out, u)
		}
	}
	return out
}

// UserName returns a user's username ("" if unknown).
func (m *Module) UserName(id string) string {
	if u, ok, _ := m.users.Get(id); ok {
		return u.Username
	}
	return ""
}
