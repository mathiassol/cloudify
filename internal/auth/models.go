package auth

import (
	"time"

	"github.com/mathiassol/cloudify/internal/authz"
)

// Collection names.
const (
	colUsers    = "users"
	colRoles    = "roles"
	colSessions = "sessions"
	colPATs     = "pats"
	colInvites  = "invites"
	colDevice   = "device_codes"
	colPasskeys = "passkeys"
	colAudit    = "audit"
	colSettings = "settings"
)

// User is an account. Secrets (TOTP) are sealed with the cluster key.
type User struct {
	ID           string        `json:"id"`
	Username     string        `json:"username"`
	DisplayName  string        `json:"displayName,omitempty"`
	PasswordHash string        `json:"passwordHash,omitempty"`
	Owner        bool          `json:"owner,omitempty"`
	Disabled     bool          `json:"disabled,omitempty"`
	Require2FA   bool          `json:"require2fa,omitempty"`
	TOTPSealed   string        `json:"totpSealed,omitempty"`
	TOTPPending  string        `json:"totpPending,omitempty"`
	TOTPLastStep int64         `json:"totpLastStep,omitempty"`
	Recovery     []string      `json:"recovery,omitempty"` // sha256 hex of unused codes
	Roles        []string      `json:"roles,omitempty"`
	Grants       []authz.Grant `json:"grants,omitempty"`
	WebAuthnID   string        `json:"webauthnId,omitempty"` // stable random user handle (base64url)
	CreatedAt    time.Time     `json:"createdAt"`
	CreatedBy    string        `json:"createdBy,omitempty"`
	LastLoginAt  time.Time     `json:"lastLoginAt,omitempty"`
	RenamedFrom  string        `json:"renamedFrom,omitempty"`
	// SSO links sign-in providers to the account: provider id -> subject.
	SSO map[string]string `json:"sso,omitempty"`
	// SSORoles are the roles the provider's groups gave at the last sign-in.
	SSORoles []string `json:"ssoRoles,omitempty"`
}

// TOTPEnabled reports whether an authenticator app is enrolled.
func (u *User) TOTPEnabled() bool { return u.TOTPSealed != "" }

// UserView is the public representation of a user.
type UserView struct {
	ID             string        `json:"id"`
	Username       string        `json:"username"`
	DisplayName    string        `json:"displayName,omitempty"`
	Owner          bool          `json:"owner"`
	Disabled       bool          `json:"disabled"`
	Require2FA     bool          `json:"require2fa"`     // effective (owner, per-user or global)
	Require2FASelf bool          `json:"require2faSelf"` // stored per-user setting
	TOTP           bool          `json:"totp"`
	Passkeys       int           `json:"passkeys"`
	Roles          []string      `json:"roles"`
	Grants         []authz.Grant `json:"grants"`
	CreatedAt      time.Time     `json:"createdAt"`
	LastLoginAt    *time.Time    `json:"lastLoginAt,omitempty"`
	RenamedFrom    string        `json:"renamedFrom,omitempty"`
	SSO            []string      `json:"sso"`      // linked sign-in providers
	SSORoles       []string      `json:"ssoRoles"` // roles from provider groups
	HasPassword    bool          `json:"hasPassword"`
}

// Role is a named set of grants.
type Role struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Grants      []authz.Grant `json:"grants"`
	CreatedAt   time.Time     `json:"createdAt"`
}

// Passkey is a stored WebAuthn credential (credential JSON kept opaque).
type Passkey struct {
	ID         string    `json:"id"` // base64url credential id
	UserID     string    `json:"userId"`
	Name       string    `json:"name"`
	Credential []byte    `json:"credential"` // json of webauthn.Credential
	CreatedAt  time.Time `json:"createdAt"`
	LastUsedAt time.Time `json:"lastUsedAt,omitempty"`
}

// Session is a browser login.
type Session struct {
	ID         string    `json:"id"`
	UserID     string    `json:"userId"`
	CreatedAt  time.Time `json:"createdAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	IP         string    `json:"ip,omitempty"`
	UserAgent  string    `json:"userAgent,omitempty"`
	Method     string    `json:"method,omitempty"` // password+totp, passkey, ...
	Revoked    bool      `json:"revoked,omitempty"`
}

// PAT is a personal access token used by the CLI and automation.
type PAT struct {
	ID         string        `json:"id"`
	UserID     string        `json:"userId"`
	Name       string        `json:"name"`
	Hash       string        `json:"hash"` // sha256 hex of secret
	CreatedAt  time.Time     `json:"createdAt"`
	ExpiresAt  *time.Time    `json:"expiresAt,omitempty"`
	LastUsedAt time.Time     `json:"lastUsedAt,omitempty"`
	Grants     []authz.Grant `json:"grants,omitempty"` // optional restriction
	Revoked    bool          `json:"revoked,omitempty"`
}

// Invite is a one-time account creation link.
type Invite struct {
	ID         string        `json:"id"` // sha256 of token
	Note       string        `json:"note,omitempty"`
	CreatedBy  string        `json:"createdBy"`
	CreatedAt  time.Time     `json:"createdAt"`
	ExpiresAt  time.Time     `json:"expiresAt"`
	UsedAt     *time.Time    `json:"usedAt,omitempty"`
	UsedBy     string        `json:"usedBy,omitempty"`
	Require2FA bool          `json:"require2fa,omitempty"`
	Roles      []string      `json:"roles,omitempty"`
	Grants     []authz.Grant `json:"grants,omitempty"`
	Revoked    bool          `json:"revoked,omitempty"`
}

// DeviceCode backs the CLI device login flow.
type DeviceCode struct {
	ID         string    `json:"id"` // sha256 of device code
	UserCode   string    `json:"userCode"`
	ClientName string    `json:"clientName"`
	Status     string    `json:"status"` // pending|approved|denied|consumed
	UserID     string    `json:"userId,omitempty"`
	TokenID    string    `json:"tokenId,omitempty"`
	TokenSeal  string    `json:"tokenSeal,omitempty"` // sealed PAT, removed when consumed
	CreatedAt  time.Time `json:"createdAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	IP         string    `json:"ip,omitempty"`
}

// AuditEntry records a security-relevant action.
type AuditEntry struct {
	ID       string         `json:"id"`
	Time     time.Time      `json:"time"`
	Actor    string         `json:"actor,omitempty"` // username
	ActorID  string         `json:"actorId,omitempty"`
	Action   string         `json:"action"`
	Target   string         `json:"target,omitempty"`
	IP       string         `json:"ip,omitempty"`
	Node     string         `json:"node,omitempty"`
	Details  map[string]any `json:"details,omitempty"`
	Severity string         `json:"severity,omitempty"` // info|warn
}

// Settings are cluster-wide auth settings (settings/auth).
type Settings struct {
	Require2FA bool `json:"require2fa"`
	// SessionHours is the browser session lifetime.
	SessionHours int `json:"sessionHours"`
}
