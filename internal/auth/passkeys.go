package auth

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
)

const waCookie = "cfy_wa"

// waUser adapts User to webauthn.User.
type waUser struct {
	u     *User
	creds []webauthn.Credential
}

func (w waUser) WebAuthnID() []byte {
	b, _ := base64.RawURLEncoding.DecodeString(w.u.WebAuthnID)
	return b
}
func (w waUser) WebAuthnName() string { return w.u.Username }
func (w waUser) WebAuthnDisplayName() string {
	if w.u.DisplayName != "" {
		return w.u.DisplayName
	}
	return w.u.Username
}
func (w waUser) WebAuthnCredentials() []webauthn.Credential { return w.creds }

// webauthnFor builds a relying party bound to the request host. Passkeys are
// therefore scoped to the console domain (or localhost in dev).
func (m *Module) webauthnFor(r *http.Request) (*webauthn.WebAuthn, error) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	scheme := "https"
	if m.Insecure && r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https" {
		scheme = "http"
	}
	return webauthn.New(&webauthn.Config{
		RPDisplayName: "Cloudify",
		RPID:          host,
		RPOrigins:     []string{scheme + "://" + r.Host},
	})
}

func (m *Module) loadWAUser(u *User) (waUser, error) {
	if u.WebAuthnID == "" {
		u.WebAuthnID = ids.Random(32)
		u.WebAuthnID = base64.RawURLEncoding.EncodeToString([]byte(u.WebAuthnID))
		if err := m.users.Patch(u.ID, map[string]any{"webauthnId": u.WebAuthnID}); err != nil {
			return waUser{}, err
		}
	}
	pks, err := m.passkeys.FindBy("userId", u.ID)
	if err != nil {
		return waUser{}, err
	}
	wu := waUser{u: u}
	for _, pk := range pks {
		var c webauthn.Credential
		if json.Unmarshal(pk.Credential, &c) == nil {
			wu.creds = append(wu.creds, c)
		}
	}
	return wu, nil
}

// saveCeremony seals webauthn session data into a short-lived cookie so the
// finish step works on any node.
func (m *Module) saveCeremony(w http.ResponseWriter, r *http.Request, purpose string, sd *webauthn.SessionData) error {
	b, _ := json.Marshal(sd)
	sealed, err := m.keys.Seal(b, []byte("wa:"+purpose))
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: waCookie, Value: sealed, Path: "/api/v1/auth/", MaxAge: 300,
		HttpOnly: true, Secure: m.secure(r), SameSite: http.SameSiteStrictMode})
	return nil
}

func (m *Module) loadCeremony(w http.ResponseWriter, r *http.Request, purpose string) (webauthn.SessionData, error) {
	var sd webauthn.SessionData
	c, err := r.Cookie(waCookie)
	if err != nil {
		return sd, api.BadRequest("passkey ceremony expired, try again")
	}
	http.SetCookie(w, &http.Cookie{Name: waCookie, Value: "", Path: "/api/v1/auth/", MaxAge: -1})
	b, err := m.keys.Open(c.Value, []byte("wa:"+purpose))
	if err != nil || json.Unmarshal(b, &sd) != nil {
		return sd, api.BadRequest("passkey ceremony invalid, try again")
	}
	return sd, nil
}

// ---- registration ----

func (m *Module) handlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) error {
	u, err := m.currentUser(r)
	if err != nil {
		return err
	}
	wa, err := m.webauthnFor(r)
	if err != nil {
		return err
	}
	wu, err := m.loadWAUser(u)
	if err != nil {
		return err
	}
	var excl []protocol.CredentialDescriptor
	for _, c := range wu.creds {
		excl = append(excl, c.Descriptor())
	}
	opts, sd, err := wa.BeginRegistration(wu,
		webauthn.WithExclusions(excl),
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey: protocol.ResidentKeyRequirementRequired, RequireResidentKey: protocol.ResidentKeyRequired(),
			UserVerification: protocol.VerificationPreferred,
		}))
	if err != nil {
		return err
	}
	if err := m.saveCeremony(w, r, "reg:"+u.ID, sd); err != nil {
		return err
	}
	api.OK(w, opts)
	return nil
}

func (m *Module) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) error {
	u, err := m.currentUser(r)
	if err != nil {
		return err
	}
	sd, err := m.loadCeremony(w, r, "reg:"+u.ID)
	if err != nil {
		return err
	}
	wa, err := m.webauthnFor(r)
	if err != nil {
		return err
	}
	wu, err := m.loadWAUser(u)
	if err != nil {
		return err
	}
	cred, err := wa.FinishRegistration(wu, sd, r)
	if err != nil {
		return api.BadRequest("passkey registration failed: %v", err)
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		name = "Passkey"
	}
	cb, _ := json.Marshal(cred)
	pk := Passkey{ID: base64.RawURLEncoding.EncodeToString(cred.ID), UserID: u.ID, Name: truncate(name, 60), Credential: cb, CreatedAt: m.now().UTC()}
	if err := m.passkeys.Put(pk.ID, pk); err != nil {
		return err
	}
	m.Audit(r, "auth.passkey_added", u.Username, map[string]any{"name": pk.Name})
	resp := map[string]any{"passkey": passkeyView(pk), "id": pk.ID, "name": pk.Name, "createdAt": pk.CreatedAt}
	// First second factor enrolled via passkey: issue recovery codes too.
	if len(u.Recovery) == 0 && !u.TOTPEnabled() {
		codes, hashes := newRecoveryCodes()
		if err := m.users.Patch(u.ID, map[string]any{"recovery": hashes}); err == nil {
			resp["recoveryCodes"] = codes
		}
	}
	api.OK(w, resp)
	return nil
}

type pkView struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
}

func passkeyView(p Passkey) pkView {
	v := pkView{ID: p.ID, Name: p.Name, CreatedAt: p.CreatedAt}
	if !p.LastUsedAt.IsZero() {
		t := p.LastUsedAt
		v.LastUsedAt = &t
	}
	return v
}

func (m *Module) handlePasskeyList(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	l, err := m.passkeys.FindBy("userId", p.UserID)
	if err != nil {
		return err
	}
	out := []pkView{}
	for _, pk := range l {
		out = append(out, passkeyView(pk))
	}
	api.OK(w, map[string]any{"passkeys": out})
	return nil
}

func (m *Module) handlePasskeyDelete(w http.ResponseWriter, r *http.Request) error {
	u, err := m.currentUser(r)
	if err != nil {
		return err
	}
	pk, err := m.passkeys.MustGet(chi.URLParam(r, "id"))
	if err != nil || pk.UserID != u.ID {
		return api.ErrNotFound
	}
	all, _ := m.passkeys.FindBy("userId", u.ID)
	if m.needs2FA(u) && !u.TOTPEnabled() && len(all) <= 1 {
		return api.BadRequest("two-factor authentication is required; set up an authenticator app before removing your last passkey")
	}
	if err := m.passkeys.Delete(pk.ID); err != nil {
		return err
	}
	m.Audit(r, "auth.passkey_removed", u.Username, map[string]any{"name": pk.Name})
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// ---- passkey as second factor ----

type ticketReq struct {
	Ticket string `json:"ticket"`
}

func (m *Module) handleMFAPasskeyBegin(w http.ResponseWriter, r *http.Request) error {
	var req ticketReq
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	u, err := m.ticketUser(req.Ticket)
	if err != nil {
		return err
	}
	wa, err := m.webauthnFor(r)
	if err != nil {
		return err
	}
	wu, err := m.loadWAUser(u)
	if err != nil {
		return err
	}
	opts, sd, err := wa.BeginLogin(wu)
	if err != nil {
		return api.BadRequest("no passkeys available: %v", err)
	}
	if err := m.saveCeremony(w, r, "mfa:"+u.ID, sd); err != nil {
		return err
	}
	api.OK(w, opts)
	return nil
}

func (m *Module) handleMFAPasskeyFinish(w http.ResponseWriter, r *http.Request) error {
	u, err := m.ticketUser(r.URL.Query().Get("ticket"))
	if err != nil {
		return err
	}
	sd, err := m.loadCeremony(w, r, "mfa:"+u.ID)
	if err != nil {
		return err
	}
	wa, err := m.webauthnFor(r)
	if err != nil {
		return err
	}
	wu, err := m.loadWAUser(u)
	if err != nil {
		return err
	}
	cred, err := wa.FinishLogin(wu, sd, r)
	if err != nil {
		m.Audit(r, "auth.mfa_failed", u.Username, map[string]any{"method": "passkey"})
		return api.E(http.StatusUnauthorized, "passkey_failed", "passkey verification failed")
	}
	m.updateCredential(cred)
	return m.completeLogin(w, r, u, "password+passkey")
}

// ---- passwordless passkey login ----

func (m *Module) handlePasskeyLoginBegin(w http.ResponseWriter, r *http.Request) error {
	wa, err := m.webauthnFor(r)
	if err != nil {
		return err
	}
	opts, sd, err := wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return err
	}
	if err := m.saveCeremony(w, r, "login", sd); err != nil {
		return err
	}
	api.OK(w, opts)
	return nil
}

func (m *Module) handlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) error {
	sd, err := m.loadCeremony(w, r, "login")
	if err != nil {
		return err
	}
	wa, err := m.webauthnFor(r)
	if err != nil {
		return err
	}
	var found *User
	handler := func(rawID, userHandle []byte) (webauthn.User, error) {
		pk, ok, _ := m.passkeys.Get(base64.RawURLEncoding.EncodeToString(rawID))
		if !ok {
			return nil, api.ErrUnauthorized
		}
		u, ok, _ := m.users.Get(pk.UserID)
		if !ok || u.Disabled {
			return nil, api.ErrUnauthorized
		}
		found = &u
		return m.loadWAUser(&u)
	}
	_, cred, err := wa.FinishPasskeyLogin(handler, sd, r)
	if err != nil || found == nil {
		return api.E(http.StatusUnauthorized, "passkey_failed", "passkey sign-in failed")
	}
	m.updateCredential(cred)
	return m.completeLogin(w, r, found, "passkey")
}

// updateCredential persists the sign counter / flags after a login.
func (m *Module) updateCredential(cred *webauthn.Credential) {
	id := base64.RawURLEncoding.EncodeToString(cred.ID)
	cb, _ := json.Marshal(cred)
	_ = m.passkeys.Patch(id, map[string]any{"credential": cb, "lastUsedAt": m.now().UTC()})
}
