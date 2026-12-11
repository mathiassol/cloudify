package auth

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
)

// LoginResponse is returned by every login step.
type LoginResponse struct {
	Status  string    `json:"status"` // ok | mfa
	Ticket  string    `json:"ticket,omitempty"`
	Methods []string  `json:"methods,omitempty"`
	User    *UserView `json:"user,omitempty"`
	// MustEnroll2FA tells the console to show the mandatory enrolment screen.
	MustEnroll2FA bool `json:"mustEnroll2fa,omitempty"`
}

type loginReq struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (m *Module) handleLogin(w http.ResponseWriter, r *http.Request) error {
	var req loginReq
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	name := strings.ToLower(strings.TrimSpace(req.Username))
	key := name + "|" + clientIP(r)
	if m.throttle.blocked(key, m.now()) || m.userThrottle.blocked(name, m.now()) {
		return errThrottled
	}
	failed := func() {
		m.throttle.fail(key, m.now())
		m.userThrottle.fail(name, m.now())
	}
	u, err := m.userByName(req.Username)
	if err != nil {
		return err
	}
	if u == nil || u.Disabled || u.PasswordHash == "" {
		CheckPassword(dummyHash, req.Password)
		failed()
		m.Audit(r, "auth.login_failed", req.Username, nil)
		return api.E(http.StatusUnauthorized, "invalid_credentials", "wrong username or password")
	}
	if !CheckPassword(u.PasswordHash, req.Password) {
		failed()
		m.Audit(r, "auth.login_failed", u.Username, nil)
		return api.E(http.StatusUnauthorized, "invalid_credentials", "wrong username or password")
	}
	m.throttle.reset(key)
	methods := m.mfaMethods(u)
	if len(methods) > 0 {
		ticket := m.sign(signedToken{Kind: "t", UserID: u.ID, Expires: m.now().Add(5 * time.Minute).Unix()})
		api.OK(w, LoginResponse{Status: "mfa", Ticket: ticket, Methods: methods})
		return nil
	}
	return m.completeLogin(w, r, u, "password")
}

func (m *Module) mfaMethods(u *User) []string {
	var out []string
	if u.TOTPEnabled() {
		out = append(out, "totp")
	}
	if m.hasPasskeys(u.ID) {
		out = append(out, "passkey")
	}
	if len(out) > 0 && len(u.Recovery) > 0 {
		out = append(out, "recovery")
	}
	return out
}

type mfaReq struct {
	Ticket string `json:"ticket"`
	Method string `json:"method"`
	Code   string `json:"code"`
}

func (m *Module) ticketUser(ticket string) (*User, error) {
	t, err := m.verify("t", ticket)
	if err != nil {
		return nil, api.E(http.StatusUnauthorized, "ticket_expired", "login expired, sign in again")
	}
	u, ok, _ := m.users.Get(t.UserID)
	if !ok || u.Disabled {
		return nil, api.ErrUnauthorized
	}
	return &u, nil
}

func (m *Module) handleLoginMFA(w http.ResponseWriter, r *http.Request) error {
	var req mfaReq
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	u, err := m.ticketUser(req.Ticket)
	if err != nil {
		return err
	}
	key := "mfa|" + u.ID
	if m.throttle.blocked(key, m.now()) {
		return errThrottled
	}
	switch req.Method {
	case "totp":
		if !m.checkTOTP(u, req.Code) {
			m.throttle.fail(key, m.now())
			m.Audit(r, "auth.mfa_failed", u.Username, map[string]any{"method": "totp"})
			return api.E(http.StatusUnauthorized, "invalid_code", "that code is not valid")
		}
	case "recovery":
		if !m.useRecovery(u, req.Code) {
			m.throttle.fail(key, m.now())
			return api.E(http.StatusUnauthorized, "invalid_code", "that recovery code is not valid")
		}
		m.Audit(r, "auth.recovery_code_used", u.Username, map[string]any{"remaining": len(u.Recovery)})
	default:
		return api.BadRequest("unknown method %q", req.Method)
	}
	m.throttle.reset(key)
	return m.completeLogin(w, r, u, "password+"+req.Method)
}

// completeLogin creates a session and sets the cookie.
func (m *Module) completeLogin(w http.ResponseWriter, r *http.Request, u *User, method string) error {
	now := m.now().UTC()
	exp := now.Add(time.Duration(m.settings().SessionHours) * time.Hour)
	s := Session{ID: ids.New(), UserID: u.ID, CreatedAt: now, ExpiresAt: exp, LastSeenAt: now,
		IP: clientIP(r), UserAgent: truncate(r.UserAgent(), 200), Method: method}
	if err := m.sessions.Put(s.ID, s); err != nil {
		return err
	}
	_ = m.users.Patch(u.ID, map[string]any{"lastLoginAt": now})
	m.setCookie(w, r, m.sign(signedToken{Kind: "s", Subject: s.ID, UserID: u.ID, Expires: exp.Unix()}), exp)
	p := m.principalFor(u)
	r = r.WithContext(authz.With(r.Context(), p))
	m.Audit(r, "auth.login", u.Username, map[string]any{"method": method})
	v := m.view(u)
	api.OK(w, LoginResponse{Status: "ok", User: &v, MustEnroll2FA: p.Restricted})
	return nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (m *Module) handleLogout(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	if p.SessionID != "" {
		_ = m.sessions.Patch(p.SessionID, map[string]any{"revoked": true})
	}
	m.clearCookie(w, r)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// MeResponse describes the current user.
type MeResponse struct {
	User          UserView      `json:"user"`
	Grants        []authz.Grant `json:"grants"`
	MustEnroll2FA bool          `json:"mustEnroll2fa"`
	Recovery      int           `json:"recoveryCodesLeft"`
	ViaToken      bool          `json:"viaToken"`
}

func (m *Module) handleMe(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	u, err := m.users.MustGet(p.UserID)
	if err != nil {
		return api.ErrUnauthorized
	}
	api.OK(w, MeResponse{User: m.view(&u), Grants: p.Grants, MustEnroll2FA: p.Restricted, Recovery: len(u.Recovery), ViaToken: p.TokenID != ""})
	return nil
}

func (m *Module) view(u *User) UserView {
	pk, _ := m.passkeys.FindBy("userId", u.ID)
	v := UserView{ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Owner: u.Owner, Disabled: u.Disabled,
		Require2FA: m.needs2FA(u), Require2FASelf: u.Require2FA, TOTP: u.TOTPEnabled(), Passkeys: len(pk), Roles: u.Roles, Grants: u.Grants,
		CreatedAt: u.CreatedAt, RenamedFrom: u.RenamedFrom}
	if v.Roles == nil {
		v.Roles = []string{}
	}
	if v.Grants == nil {
		v.Grants = []authz.Grant{}
	}
	v.SSO, v.SSORoles, v.HasPassword = []string{}, u.SSORoles, u.PasswordHash != ""
	for id := range u.SSO {
		v.SSO = append(v.SSO, id)
	}
	sort.Strings(v.SSO)
	if v.SSORoles == nil {
		v.SSORoles = []string{}
	}
	if !u.LastLoginAt.IsZero() {
		t := u.LastLoginAt
		v.LastLoginAt = &t
	}
	return v
}

func (m *Module) currentUser(r *http.Request) (*User, error) {
	p := authz.From(r.Context())
	u, err := m.users.MustGet(p.UserID)
	if err != nil {
		return nil, api.ErrUnauthorized
	}
	return &u, nil
}

type pwChangeReq struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

func (m *Module) handleChangePassword(w http.ResponseWriter, r *http.Request) error {
	var req pwChangeReq
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	u, err := m.currentUser(r)
	if err != nil {
		return err
	}
	if !CheckPassword(u.PasswordHash, req.Current) {
		return api.E(http.StatusUnauthorized, "invalid_credentials", "current password is wrong")
	}
	if err := ValidatePassword(req.New); err != nil {
		return err
	}
	if err := m.users.Patch(u.ID, map[string]any{"passwordHash": HashPassword(req.New)}); err != nil {
		return err
	}
	m.revokeSessions(u.ID, authz.From(r.Context()).SessionID)
	m.Audit(r, "auth.password_changed", u.Username, nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// revokeSessions revokes all of a user's sessions except keep.
func (m *Module) revokeSessions(userID, keep string) {
	l, _ := m.sessions.FindBy("userId", userID)
	for _, s := range l {
		if s.ID != keep && !s.Revoked {
			_ = m.sessions.Patch(s.ID, map[string]any{"revoked": true})
		}
	}
}

// ---- TOTP ----

func (m *Module) handleTOTPSetup(w http.ResponseWriter, r *http.Request) error {
	u, err := m.currentUser(r)
	if err != nil {
		return err
	}
	if u.TOTPEnabled() {
		return api.Conflict("an authenticator app is already set up; disable it first")
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "Cloudify", AccountName: u.Username, Algorithm: otp.AlgorithmSHA1, Digits: otp.DigitsSix})
	if err != nil {
		return err
	}
	sealed, err := m.keys.Seal([]byte(key.Secret()), []byte("totp:"+u.ID))
	if err != nil {
		return err
	}
	if err := m.users.Patch(u.ID, map[string]any{"totpPending": sealed}); err != nil {
		return err
	}
	api.OK(w, map[string]any{"secret": key.Secret(), "url": key.URL()})
	return nil
}

type codeReq struct {
	Code     string `json:"code"`
	Password string `json:"password,omitempty"`
}

func (m *Module) handleTOTPConfirm(w http.ResponseWriter, r *http.Request) error {
	var req codeReq
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	u, err := m.currentUser(r)
	if err != nil {
		return err
	}
	if u.TOTPPending == "" {
		return api.BadRequest("start setup first")
	}
	secret, err := m.keys.Open(u.TOTPPending, []byte("totp:"+u.ID))
	if err != nil {
		return err
	}
	step, ok := validateTOTP(string(secret), req.Code, m.now())
	if !ok {
		return api.E(http.StatusBadRequest, "invalid_code", "that code is not valid, check your device clock")
	}
	codes, hashes := newRecoveryCodes()
	if err := m.users.Patch(u.ID, map[string]any{"totpSealed": u.TOTPPending, "totpPending": nil, "totpLastStep": step, "recovery": hashes}); err != nil {
		return err
	}
	m.Audit(r, "auth.totp_enabled", u.Username, nil)
	api.OK(w, map[string]any{"recoveryCodes": codes})
	return nil
}

func (m *Module) handleTOTPDisable(w http.ResponseWriter, r *http.Request) error {
	var req codeReq
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	u, err := m.currentUser(r)
	if err != nil {
		return err
	}
	if !CheckPassword(u.PasswordHash, req.Password) || !m.checkTOTP(u, req.Code) {
		return api.E(http.StatusUnauthorized, "invalid_credentials", "password or code is wrong")
	}
	if m.needs2FA(u) && !m.hasPasskeys(u.ID) {
		return api.BadRequest("two-factor authentication is required for your account; add a passkey before removing the authenticator app")
	}
	if err := m.users.Patch(u.ID, map[string]any{"totpSealed": nil, "recovery": nil}); err != nil {
		return err
	}
	m.Audit(r, "auth.totp_disabled", u.Username, nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// validateTOTP checks code with ±1 step skew, returning the matched step.
func validateTOTP(secret, code string, now time.Time) (int64, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != 6 {
		return 0, false
	}
	step := now.Unix() / 30
	for _, d := range []int64{0, -1, 1} {
		want, err := totp.GenerateCodeCustom(secret, time.Unix((step+d)*30, 0), totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err == nil && want == code {
			return step + d, true
		}
	}
	return 0, false
}

// checkTOTP validates and records the step to prevent code replay.
func (m *Module) checkTOTP(u *User, code string) bool {
	if !u.TOTPEnabled() {
		return false
	}
	secret, err := m.keys.Open(u.TOTPSealed, []byte("totp:"+u.ID))
	if err != nil {
		return false
	}
	step, ok := validateTOTP(string(secret), code, m.now())
	if !ok || step <= u.TOTPLastStep {
		return false
	}
	_ = m.users.Patch(u.ID, map[string]any{"totpLastStep": step})
	u.TOTPLastStep = step
	return true
}

func newRecoveryCodes() (codes, hashes []string) {
	for i := 0; i < 10; i++ {
		c := ids.Random(5)
		c = c[:4] + "-" + c[4:]
		codes = append(codes, c)
		hashes = append(hashes, sha(c))
	}
	return
}

func (m *Module) useRecovery(u *User, code string) bool {
	h := sha(strings.ToLower(strings.TrimSpace(code)))
	for i, x := range u.Recovery {
		if x == h {
			rest := append(append([]string{}, u.Recovery[:i]...), u.Recovery[i+1:]...)
			_ = m.users.Patch(u.ID, map[string]any{"recovery": rest})
			u.Recovery = rest
			return true
		}
	}
	return false
}

func (m *Module) handleRecoveryRegen(w http.ResponseWriter, r *http.Request) error {
	var req codeReq
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	u, err := m.currentUser(r)
	if err != nil {
		return err
	}
	if !CheckPassword(u.PasswordHash, req.Password) {
		return api.E(http.StatusUnauthorized, "invalid_credentials", "password is wrong")
	}
	codes, hashes := newRecoveryCodes()
	if err := m.users.Patch(u.ID, map[string]any{"recovery": hashes}); err != nil {
		return err
	}
	m.Audit(r, "auth.recovery_regenerated", u.Username, nil)
	api.OK(w, map[string]any{"recoveryCodes": codes})
	return nil
}

// ---- sessions ----

type sessionView struct {
	Session
	Current bool `json:"current"`
}

func (m *Module) handleSessionList(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	l, err := m.sessions.FindBy("userId", p.UserID)
	if err != nil {
		return err
	}
	out := []sessionView{}
	for _, s := range l {
		if s.Revoked || m.now().After(s.ExpiresAt) {
			continue
		}
		out = append(out, sessionView{Session: s, Current: s.ID == p.SessionID})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeenAt.After(out[j].LastSeenAt) })
	api.OK(w, map[string]any{"sessions": out})
	return nil
}

func (m *Module) handleSessionRevoke(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	s, err := m.sessions.MustGet(chi.URLParam(r, "id"))
	if err != nil || (s.UserID != p.UserID && !p.Can(ActUsersManage, "*")) {
		return api.ErrNotFound
	}
	if err := m.sessions.Patch(s.ID, map[string]any{"revoked": true}); err != nil {
		return err
	}
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// ---- settings ----

func (m *Module) handleSettingsGet(w http.ResponseWriter, r *http.Request) error {
	api.OK(w, m.settings())
	return nil
}

func (m *Module) handleSettingsPatch(w http.ResponseWriter, r *http.Request) error {
	var req map[string]json.RawMessage
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	fields := map[string]any{}
	for k, v := range req {
		switch k {
		case "require2fa":
			var b bool
			if json.Unmarshal(v, &b) != nil {
				return api.BadRequest("require2fa must be boolean")
			}
			fields[k] = b
		case "sessionHours":
			var n int
			if json.Unmarshal(v, &n) != nil || n < 1 || n > 24*90 {
				return api.BadRequest("sessionHours must be 1..2160")
			}
			fields[k] = n
		default:
			return api.BadRequest("unknown setting %q", k)
		}
	}
	if err := m.c.Store.Put(colSettings, "auth", fields); err != nil {
		return err
	}
	m.Audit(r, "settings.auth_changed", "auth", map[string]any{"fields": fields})
	api.OK(w, m.settings())
	return nil
}

func (m *Module) handleMePatch(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		DisplayName *string `json:"displayName"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	u, err := m.currentUser(r)
	if err != nil {
		return err
	}
	if in.DisplayName != nil {
		name := strings.TrimSpace(*in.DisplayName)
		if len(name) > 64 {
			return api.BadRequest("display name must be at most 64 characters")
		}
		if err := m.users.Patch(u.ID, map[string]any{"displayName": name}); err != nil {
			return err
		}
	}
	nu, _ := m.users.MustGet(u.ID)
	api.OK(w, map[string]any{"user": m.view(&nu)})
	return nil
}
