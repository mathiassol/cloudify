// Package auth is the accounts module: users, roles, grants, sessions,
// TOTP + passkey MFA, invites, personal access tokens and CLI device login.
package auth

import (
	"context"
	"errors"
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
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/store"
)

// Grant actions owned by this module.
const (
	ActUsersView     = "users.view"
	ActUsersManage   = "users.manage"
	ActRolesManage   = "roles.manage"
	ActInvitesManage = "invites.manage"
	ActAuditView     = "audit.view"
	ActSettings      = "settings.manage"
)

// Module implements core.Module.
type Module struct {
	c    *core.Core
	log  *slog.Logger
	keys *keyring.Keyring

	users    store.Collection[User]
	roles    store.Collection[Role]
	sessions store.Collection[Session]
	pats     store.Collection[PAT]
	invites  store.Collection[Invite]
	devices  store.Collection[DeviceCode]
	passkeys store.Collection[Passkey]
	audit    store.Collection[AuditEntry]

	throttle *throttle
	// userThrottle limits failed sign-ins per account from all addresses
	// together, so guessing from many addresses is slowed down too.
	userThrottle *throttle
	// Insecure disables the Secure cookie flag (dev over http).
	Insecure bool
	// now is replaceable in tests.
	now func() time.Time

	lastSeenMu sync.Mutex
	lastSeen   map[string]time.Time
	cancel     context.CancelFunc
}

// New returns the module.
func New() *Module {
	return &Module{throttle: newThrottle(5, 15*time.Minute), userThrottle: newThrottle(20, 15*time.Minute), now: time.Now, lastSeen: map[string]time.Time{}}
}

func (m *Module) Name() string { return "auth" }

func (m *Module) Init(c *core.Core) error {
	if c.Keys == nil {
		return errors.New("auth: core keyring not set")
	}
	m.c, m.log, m.keys = c, c.Log.With("module", "auth"), c.Keys
	s := c.Store
	m.users = store.NewCollection[User](s, colUsers)
	m.roles = store.NewCollection[Role](s, colRoles)
	m.sessions = store.NewCollection[Session](s, colSessions)
	m.pats = store.NewCollection[PAT](s, colPATs)
	m.invites = store.NewCollection[Invite](s, colInvites)
	m.devices = store.NewCollection[DeviceCode](s, colDevice)
	m.passkeys = store.NewCollection[Passkey](s, colPasskeys)
	m.audit = store.NewCollection[AuditEntry](s, colAudit)
	if c.Cfg.Dev {
		m.Insecure = true
	}
	c.SetAuthenticator(m)
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	go m.conflictLoop(ctx)
	go m.janitor(ctx)
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	return nil
}

func (m *Module) Grants() []authz.Def {
	return []authz.Def{
		{Action: ActUsersView, Group: "Accounts", Label: "View users", Description: "See user accounts and their permissions"},
		{Action: ActUsersManage, Group: "Accounts", Label: "Manage users", Description: "Create, edit, disable users and assign grants you hold yourself"},
		{Action: ActRolesManage, Group: "Accounts", Label: "Manage roles", Description: "Create and edit roles"},
		{Action: ActInvitesManage, Group: "Accounts", Label: "Manage invites", Description: "Create one-time invite links"},
		{Action: ActAuditView, Group: "Accounts", Label: "View audit log", Description: "Read the security audit log"},
		{Action: ActSettings, Group: "Cluster", Label: "Cluster settings", Description: "Change cluster-wide settings"},
		{Action: ActProjectAccess, Group: "Projects", Label: "Share projects", Description: "Decide who can use a project or environment (only with permissions you hold)", Kind: "project"},
	}
}

// Routes mounts the auth API.
func (m *Module) Routes(r chi.Router) {
	r.Route("/auth", func(r chi.Router) {
		m.ssoRoutes(r)
		r.Post("/login", api.Handler(m.handleLogin))
		r.Post("/login/mfa", api.Handler(m.handleLoginMFA))
		r.Post("/login/mfa/passkey/begin", api.Handler(m.handleMFAPasskeyBegin))
		r.Post("/login/mfa/passkey/finish", api.Handler(m.handleMFAPasskeyFinish))
		r.Post("/passkey/begin", api.Handler(m.handlePasskeyLoginBegin))
		r.Post("/passkey/finish", api.Handler(m.handlePasskeyLoginFinish))
		r.Post("/device/start", api.Handler(m.handleDeviceStart))
		r.Post("/device/poll", api.Handler(m.handleDevicePoll))

		r.Group(func(r chi.Router) {
			r.Use(authz.Authenticated)
			r.Post("/logout", api.Handler(m.handleLogout))
			r.Get("/me", api.Handler(m.handleMe))
			r.Patch("/me", api.Handler(m.handleMePatch))
			r.Get("/passkeys", api.Handler(m.handlePasskeyList))
			// Sign-in methods change only from a signed-in browser: a
			// passkey or authenticator added with an access token would turn
			// a token (perhaps restricted to a few permissions) into full
			// sign-ins as its user.
			r.Group(func(r chi.Router) {
				r.Use(sessionOnly)
				r.Post("/password", api.Handler(m.handleChangePassword))
				r.Post("/totp/setup", api.Handler(m.handleTOTPSetup))
				r.Post("/totp/confirm", api.Handler(m.handleTOTPConfirm))
				r.Post("/totp/disable", api.Handler(m.handleTOTPDisable))
				r.Post("/recovery/regenerate", api.Handler(m.handleRecoveryRegen))
				r.Post("/passkeys/register/begin", api.Handler(m.handlePasskeyRegisterBegin))
				r.Post("/passkeys/register/finish", api.Handler(m.handlePasskeyRegisterFinish))
				r.Delete("/passkeys/{id}", api.Handler(m.handlePasskeyDelete))
				r.Delete("/sso/links/{provider}", api.Handler(m.handleSSOUnlink))
			})
			r.Get("/sessions", api.Handler(m.handleSessionList))
			r.Delete("/sessions/{id}", api.Handler(m.handleSessionRevoke))
			r.Get("/device/{code}", api.Handler(m.handleDeviceInfo))
			r.Post("/device/{code}/approve", api.Handler(m.handleDeviceApprove))
			r.Post("/device/{code}/deny", api.Handler(m.handleDeviceDeny))
			r.Get("/settings", api.Handler(m.handleSettingsGet))
			r.With(authz.Require(ActSettings, authz.Any)).Patch("/settings", api.Handler(m.handleSettingsPatch))
		})
	})
	r.Route("/tokens", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleTokenList))
		r.Post("/", api.Handler(m.handleTokenCreate))
		r.Delete("/{id}", api.Handler(m.handleTokenRevoke))
	})
	r.Route("/users", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.With(authz.Require(ActUsersView, authz.Any)).Get("/", api.Handler(m.handleUserList))
		r.With(authz.Require(ActUsersView, authz.Any)).Get("/{id}", api.Handler(m.handleUserGet))
		r.With(authz.Require(ActUsersManage, authz.Any)).Post("/", api.Handler(m.handleUserCreate))
		r.With(authz.Require(ActUsersManage, authz.Any)).Patch("/{id}", api.Handler(m.handleUserPatch))
		r.With(authz.Require(ActUsersManage, authz.Any)).Delete("/{id}", api.Handler(m.handleUserDelete))
		r.With(authz.Require(ActUsersManage, authz.Any)).Post("/{id}/password", api.Handler(m.handleUserSetPassword))
		r.With(authz.Require(ActUsersManage, authz.Any)).Post("/{id}/reset-2fa", api.Handler(m.handleUserReset2FA))
	})
	r.Route("/roles", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleRoleList))
		r.With(authz.Require(ActRolesManage, authz.Any)).Post("/", api.Handler(m.handleRoleCreate))
		r.With(authz.Require(ActRolesManage, authz.Any)).Patch("/{id}", api.Handler(m.handleRolePatch))
		r.With(authz.Require(ActRolesManage, authz.Any)).Delete("/{id}", api.Handler(m.handleRoleDelete))
	})
	r.Route("/invites", func(r chi.Router) {
		r.Get("/accept/{token}", api.Handler(m.handleInviteInfo))
		r.Post("/accept/{token}", api.Handler(m.handleInviteAccept))
		r.Group(func(r chi.Router) {
			r.Use(authz.Authenticated, authz.Require(ActInvitesManage, authz.Any))
			r.Get("/", api.Handler(m.handleInviteList))
			r.Post("/", api.Handler(m.handleInviteCreate))
			r.Delete("/{id}", api.Handler(m.handleInviteRevoke))
		})
	})
	r.With(authz.Authenticated).Get("/grants/catalog", api.Handler(func(w http.ResponseWriter, r *http.Request) error {
		api.OK(w, map[string]any{"actions": authz.Catalog()})
		return nil
	}))
	r.With(authz.Authenticated, authz.Require(ActAuditView, authz.Any)).Get("/audit", api.Handler(m.handleAuditList))
	m.accessRoutes(r)
}

// sessionOnly refuses access tokens: the route changes how the account
// signs in, which only the person at a console session may do.
func sessionOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := authz.From(r.Context()); p == nil || p.TokenID != "" || p.SessionID == "" {
			api.Fail(w, api.E(http.StatusForbidden, "session_required", "change sign-in methods from the console, not with an access token"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// settings returns cluster auth settings with defaults.
func (m *Module) settings() Settings {
	s := Settings{SessionHours: 24 * 7}
	if raw, ok, _ := m.c.Store.GetRaw(colSettings, "auth"); ok {
		_ = jsonUnmarshal(raw, &s)
	}
	if s.SessionHours <= 0 {
		s.SessionHours = 24 * 7
	}
	return s
}

// needs2FA reports whether user must have a second factor.
func (m *Module) needs2FA(u *User) bool {
	return u.Owner || u.Require2FA || m.settings().Require2FA
}

func (m *Module) hasPasskeys(userID string) bool {
	l, _ := m.passkeys.FindBy("userId", userID)
	return len(l) > 0
}

// effectiveGrants merges direct and role grants.
func (m *Module) effectiveGrants(u *User) []authz.Grant {
	seen := map[authz.Grant]bool{}
	out := []authz.Grant{}
	add := func(gs []authz.Grant) {
		for _, g := range gs {
			if !seen[g] {
				seen[g] = true
				out = append(out, g)
			}
		}
	}
	add(u.Grants)
	for _, rid := range append(append([]string(nil), u.Roles...), u.SSORoles...) {
		if r, ok, _ := m.roles.Get(rid); ok {
			add(r.Grants)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Action != out[j].Action {
			return out[i].Action < out[j].Action
		}
		return out[i].Resource < out[j].Resource
	})
	return out
}

// principalFor builds the request principal for a user.
func (m *Module) principalFor(u *User) *authz.Principal {
	p := &authz.Principal{UserID: u.ID, Username: u.Username, Owner: u.Owner, Grants: m.effectiveGrants(u)}
	if m.needs2FA(u) && !u.TOTPEnabled() && !m.hasPasskeys(u.ID) {
		p.Restricted = true
	}
	return p
}

// userByName finds a user case-insensitively.
func (m *Module) userByName(name string) (*User, error) {
	l, err := m.users.FindBy("username", strings.ToLower(strings.TrimSpace(name)))
	if err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, nil
	}
	return &l[0], nil
}

// Audit records an entry. Exported so other modules can log security events.
func (m *Module) Audit(r *http.Request, action, target string, details map[string]any) {
	e := AuditEntry{ID: ids.Sortable(), Time: m.now().UTC(), Action: action, Target: target, Node: m.c.NodeID, Details: details}
	if r != nil {
		e.IP = clientIP(r)
		if p := authz.From(r.Context()); p != nil {
			e.Actor, e.ActorID = p.Username, p.UserID
		}
	}
	if err := m.audit.Put(e.ID, e); err != nil {
		m.log.Warn("audit write failed", "err", err)
	}
}

func clientIP(r *http.Request) string { return api.ClientIP(r) }

// janitor purges expired sessions, device codes and invites hourly.
func (m *Module) janitor(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := m.now()
		if l, err := m.sessions.List(); err == nil {
			for _, s := range l {
				if now.After(s.ExpiresAt.Add(24 * time.Hour)) {
					_ = m.sessions.Delete(s.ID)
				}
			}
		}
		if l, err := m.devices.List(); err == nil {
			for _, d := range l {
				if now.After(d.ExpiresAt.Add(time.Hour)) {
					_ = m.devices.Delete(d.ID)
				}
			}
		}
	}
}

// PrincipalForUser returns the current permissions of a user by id, for work
// done on their behalf without a request (deploys started by a Git push).
// It reports false for unknown or disabled users.
func (m *Module) PrincipalForUser(id string) (*authz.Principal, bool) {
	u, ok, err := m.users.Get(id)
	if err != nil || !ok || u.Disabled {
		return nil, false
	}
	return m.principalFor(&u), true
}
