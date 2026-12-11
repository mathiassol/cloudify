package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/store"
)

// Single sign-on: people sign in with an OpenID Connect provider (Google,
// Microsoft, Authentik, Keycloak, ...) or GitHub, and their groups there
// can map to Cloudify roles.

const (
	colSSO    = "sso_providers"
	ssoCookie = "cfy_sso"

	SSOKindOIDC   = "oidc"
	SSOKindGitHub = "github"
)

// SSOProvider is one configured identity provider.
type SSOProvider struct {
	ID   string `json:"id"`   // in URLs: /api/v1/auth/sso/<id>/...
	Name string `json:"name"` // button label
	Kind string `json:"kind"` // oidc | github
	// Issuer is the OIDC issuer URL; for GitHub the web address
	// (https://github.com, or a GitHub Enterprise server).
	Issuer       string   `json:"issuer"`
	ClientID     string   `json:"clientId"`
	SecretSealed string   `json:"secretSealed,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`      // extra scopes, e.g. groups
	GroupsClaim  string   `json:"groupsClaim,omitempty"` // default "groups"
	// AllowedDomains and AllowedGroups limit who may sign in (verified email
	// domain, or membership of one of the groups). Empty: no limit.
	AllowedDomains []string `json:"allowedDomains,omitempty"`
	AllowedGroups  []string `json:"allowedGroups,omitempty"`
	// AutoCreate makes an account on first sign-in; otherwise people link
	// the provider to their account first (Account page).
	AutoCreate bool `json:"autoCreate,omitempty"`
	// RoleMap gives roles to members of groups ("*": everyone who signs in).
	// They are recomputed at every sign-in.
	RoleMap   map[string][]string `json:"roleMap,omitempty"`
	Enabled   bool                `json:"enabled"`
	CreatedAt time.Time           `json:"createdAt"`
	UpdatedAt time.Time           `json:"updatedAt"`
}

// ssoIdentity is who the provider says signed in.
type ssoIdentity struct {
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	Username      string
	Groups        []string
}

// ssoState travels in a sealed cookie between start and callback, so the
// callback works on any server.
type ssoState struct {
	Provider string `json:"p"`
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"x,omitempty"`
	Redirect string `json:"r"`
	LinkUser string `json:"l,omitempty"`
	Expires  int64  `json:"e"`
}

func (m *Module) ssoProviders() store.Collection[SSOProvider] {
	return store.NewCollection[SSOProvider](m.c.Store, colSSO)
}

// ssoRoutes are mounted under /auth.
func (m *Module) ssoRoutes(r chi.Router) {
	r.Get("/sso", api.Handler(m.handleSSOList))
	r.Get("/sso/{provider}/start", m.handleSSOStart)
	r.Get("/sso/{provider}/callback", m.handleSSOCallback)
	r.Group(func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Delete("/sso/links/{provider}", api.Handler(m.handleSSOUnlink))
		r.With(authz.Require(ActSettings, authz.Any)).Get("/sso/providers", api.Handler(m.handleSSOProviders))
		r.With(authz.Require(ActSettings, authz.Any)).Put("/sso/providers/{provider}", api.Handler(m.handleSSOSave))
		r.With(authz.Require(ActSettings, authz.Any)).Delete("/sso/providers/{provider}", api.Handler(m.handleSSODelete))
	})
}

// handleSSOList is public: the sign-in page shows a button per provider.
func (m *Module) handleSSOList(w http.ResponseWriter, r *http.Request) error {
	l, _ := m.ssoProviders().List()
	out := []map[string]string{}
	sort.Slice(l, func(i, j int) bool { return l[i].Name < l[j].Name })
	for _, p := range l {
		if p.Enabled {
			out = append(out, map[string]string{"id": p.ID, "name": p.Name, "kind": p.Kind})
		}
	}
	api.OK(w, map[string]any{"providers": out})
	return nil
}

var (
	oidcMu    sync.Mutex
	oidcCache = map[string]struct {
		p   *oidc.Provider
		exp time.Time
	}{}
)

// discover finds an OIDC provider's endpoints (cached for an hour).
func discover(ctx context.Context, issuer string) (*oidc.Provider, error) {
	oidcMu.Lock()
	c, ok := oidcCache[issuer]
	oidcMu.Unlock()
	if ok && time.Now().Before(c.exp) {
		return c.p, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	p, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, err
	}
	oidcMu.Lock()
	oidcCache[issuer] = struct {
		p   *oidc.Provider
		exp time.Time
	}{p, time.Now().Add(time.Hour)}
	oidcMu.Unlock()
	return p, nil
}

func githubAPI(base string) string {
	base = strings.TrimRight(base, "/")
	if base == "" || base == "https://github.com" {
		return "https://api.github.com"
	}
	return base + "/api/v3"
}

func (m *Module) oauthConfig(ctx context.Context, p SSOProvider, redirect string) (*oauth2.Config, *oidc.Provider, error) {
	secret := ""
	if p.SecretSealed != "" {
		b, err := m.c.Keys.Open(p.SecretSealed, []byte("sso:"+p.ID))
		if err != nil {
			return nil, nil, errors.New("cannot decrypt the client secret")
		}
		secret = string(b)
	}
	cfg := &oauth2.Config{ClientID: p.ClientID, ClientSecret: secret, RedirectURL: redirect}
	switch p.Kind {
	case SSOKindGitHub:
		base := strings.TrimRight(p.Issuer, "/")
		if base == "" {
			base = "https://github.com"
		}
		cfg.Endpoint = oauth2.Endpoint{AuthURL: base + "/login/oauth/authorize", TokenURL: base + "/login/oauth/access_token"}
		cfg.Scopes = append([]string{"read:user", "user:email", "read:org"}, p.Scopes...)
		return cfg, nil, nil
	default:
		op, err := discover(ctx, p.Issuer)
		if err != nil {
			return nil, nil, fmt.Errorf("could not reach %s: %w", p.Issuer, err)
		}
		cfg.Endpoint = op.Endpoint()
		cfg.Scopes = append([]string{oidc.ScopeOpenID, "profile", "email"}, p.Scopes...)
		return cfg, op, nil
	}
}

// safeNext keeps redirects on this site: a path that starts with a single
// '/'. Browsers drop tabs and newlines inside URLs and read '\' as '/', so
// "/\t/evil.com" or "/\evil.com" would become "//evil.com", another site.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		return "/"
	}
	for _, c := range next {
		if c < 0x20 || c == 0x7f || c == '\\' {
			return "/"
		}
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return "/"
	}
	return next
}

func (m *Module) handleSSOStart(w http.ResponseWriter, r *http.Request) {
	p, ok, _ := m.ssoProviders().Get(chi.URLParam(r, "provider"))
	if !ok || !p.Enabled {
		m.ssoPage(w, http.StatusNotFound, "This sign-in option is not available", "Ask your admin, or sign in another way.")
		return
	}
	redirect := BaseURL(r) + "/api/v1/auth/sso/" + url.PathEscape(p.ID) + "/callback"
	cfg, _, err := m.oauthConfig(r.Context(), p, redirect)
	if err != nil {
		m.ssoPage(w, http.StatusBadGateway, "Could not reach "+p.Name, err.Error())
		return
	}
	st := ssoState{Provider: p.ID, State: ids.Random(24), Nonce: ids.Random(24), Verifier: oauth2.GenerateVerifier(),
		Next: safeNext(r.URL.Query().Get("next")), Redirect: redirect, Expires: m.now().Add(10 * time.Minute).Unix()}
	if r.URL.Query().Get("link") == "1" {
		pr := authz.From(r.Context())
		if pr == nil || pr.SessionID == "" || pr.Restricted {
			m.ssoPage(w, http.StatusUnauthorized, "Sign in first", "Linking a sign-in option needs you to be signed in to Cloudify.")
			return
		}
		st.LinkUser, st.Next = pr.UserID, "/account"
	}
	b, _ := json.Marshal(st)
	sealed, err := m.c.Keys.Seal(b, []byte("sso-state"))
	if err != nil {
		m.ssoPage(w, http.StatusInternalServerError, "Something went wrong", err.Error())
		return
	}
	// Lax: the provider sends the browser back with a top-level GET.
	http.SetCookie(w, &http.Cookie{Name: ssoCookie, Value: sealed, Path: "/api/v1/auth/sso/", MaxAge: 600,
		HttpOnly: true, Secure: m.secure(r), SameSite: http.SameSiteLaxMode})
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(st.Verifier)}
	if p.Kind != SSOKindGitHub {
		opts = append(opts, oidc.Nonce(st.Nonce))
	}
	http.Redirect(w, r, cfg.AuthCodeURL(st.State, opts...), http.StatusFound)
}

func (m *Module) handleSSOCallback(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, title, msg string) { m.ssoPage(w, code, title, msg) }
	c, err := r.Cookie(ssoCookie)
	if err != nil {
		fail(http.StatusBadRequest, "Sign-in expired", "Start again from the sign-in page (it must finish within 10 minutes, in the same browser).")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: ssoCookie, Path: "/api/v1/auth/sso/", MaxAge: -1, HttpOnly: true, Secure: m.secure(r), SameSite: http.SameSiteLaxMode})
	raw, err := m.c.Keys.Open(c.Value, []byte("sso-state"))
	var st ssoState
	if err != nil || json.Unmarshal(raw, &st) != nil || m.now().Unix() > st.Expires || st.Provider != chi.URLParam(r, "provider") ||
		subtle.ConstantTimeCompare([]byte(st.State), []byte(r.URL.Query().Get("state"))) != 1 {
		fail(http.StatusBadRequest, "Sign-in expired", "Start again from the sign-in page.")
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		fail(http.StatusUnauthorized, "Sign-in was cancelled", strings.TrimSpace(e+": "+r.URL.Query().Get("error_description")))
		return
	}
	p, ok, _ := m.ssoProviders().Get(st.Provider)
	if !ok || !p.Enabled {
		fail(http.StatusNotFound, "This sign-in option is not available", "Ask your admin.")
		return
	}
	ident, err := m.ssoIdentify(r.Context(), p, st, r.URL.Query().Get("code"))
	if err != nil {
		m.Audit(r, "auth.sso_failed", p.ID, map[string]any{"error": err.Error()})
		fail(http.StatusUnauthorized, "Could not sign you in with "+p.Name, err.Error())
		return
	}
	if err := m.ssoComplete(w, r, p, ident, st); err != nil {
		var ae *api.Err
		msg := err.Error()
		if errors.As(err, &ae) {
			msg = ae.Message
		}
		m.Audit(r, "auth.sso_refused", p.ID, map[string]any{"subject": ident.Subject, "email": ident.Email, "reason": msg})
		fail(http.StatusForbidden, "You cannot sign in here with "+p.Name, msg)
	}
}

// ssoIdentify exchanges the code and finds out who signed in.
func (m *Module) ssoIdentify(ctx context.Context, p SSOProvider, st ssoState, code string) (ssoIdentity, error) {
	cfg, op, err := m.oauthConfig(ctx, p, st.Redirect)
	if err != nil {
		return ssoIdentity{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tok, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(st.Verifier))
	if err != nil {
		return ssoIdentity{}, fmt.Errorf("the provider did not accept the sign-in: %w", err)
	}
	if p.Kind == SSOKindGitHub {
		return githubIdentity(ctx, cfg.Client(ctx, tok), githubAPI(p.Issuer))
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		return ssoIdentity{}, errors.New("the provider sent no ID token")
	}
	idt, err := op.Verifier(&oidc.Config{ClientID: p.ClientID}).Verify(ctx, rawID)
	if err != nil {
		return ssoIdentity{}, fmt.Errorf("the ID token is not valid: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(st.Nonce)) != 1 {
		return ssoIdentity{}, errors.New("the ID token does not belong to this sign-in")
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		return ssoIdentity{}, err
	}
	str := func(k string) string { s, _ := claims[k].(string); return s }
	id := ssoIdentity{Subject: idt.Subject, Email: str("email"), Name: str("name"), Username: str("preferred_username")}
	id.EmailVerified, _ = claims["email_verified"].(bool)
	gc := p.GroupsClaim
	if gc == "" {
		gc = "groups"
	}
	switch g := claims[gc].(type) {
	case []any:
		for _, x := range g {
			if s, ok := x.(string); ok {
				id.Groups = append(id.Groups, s)
			}
		}
	case string:
		id.Groups = append(id.Groups, g)
	}
	return id, nil
}

func githubIdentity(ctx context.Context, hc *http.Client, apiBase string) (ssoIdentity, error) {
	get := func(path string, v any) error {
		req, _ := http.NewRequestWithContext(ctx, "GET", apiBase+path, nil)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			return fmt.Errorf("GitHub %s answered %d: %s", path, resp.StatusCode, strings.TrimSpace(string(b)))
		}
		return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(v)
	}
	var u struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := get("/user", &u); err != nil {
		return ssoIdentity{}, err
	}
	id := ssoIdentity{Subject: fmt.Sprint(u.ID), Username: u.Login, Name: u.Name}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if get("/user/emails", &emails) == nil {
		for _, e := range emails {
			if e.Primary {
				id.Email, id.EmailVerified = e.Email, e.Verified
			}
		}
	}
	var orgs []struct {
		Login string `json:"login"`
	}
	if get("/user/orgs?per_page=100", &orgs) == nil {
		for _, o := range orgs {
			id.Groups = append(id.Groups, o.Login)
		}
	}
	var teams []struct {
		Slug string `json:"slug"`
		Org  struct {
			Login string `json:"login"`
		} `json:"organization"`
	}
	if get("/user/teams?per_page=100", &teams) == nil {
		for _, t := range teams {
			id.Groups = append(id.Groups, t.Org.Login+"/"+t.Slug)
		}
	}
	return id, nil
}

func (p SSOProvider) allows(id ssoIdentity) error {
	if len(p.AllowedDomains) > 0 {
		_, domain, _ := strings.Cut(strings.ToLower(id.Email), "@")
		if !id.EmailVerified || !slices.Contains(p.AllowedDomains, domain) {
			return api.E(http.StatusForbidden, "forbidden", "only verified addresses at %s may sign in", strings.Join(p.AllowedDomains, ", "))
		}
	}
	if len(p.AllowedGroups) > 0 && !slices.ContainsFunc(id.Groups, func(g string) bool { return slices.Contains(p.AllowedGroups, g) }) {
		return api.E(http.StatusForbidden, "forbidden", "only members of %s may sign in", strings.Join(p.AllowedGroups, ", "))
	}
	return nil
}

func (p SSOProvider) roles(groups []string) []string {
	var out []string
	add := func(rs []string) {
		for _, r := range rs {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	add(p.RoleMap["*"])
	for _, g := range groups {
		add(p.RoleMap[g])
	}
	sort.Strings(out)
	return out
}

var usernameStrip = regexp.MustCompile(`[^a-z0-9._-]+`)

// ssoUsername picks a free username for a new account.
func (m *Module) ssoUsername(id ssoIdentity) (string, error) {
	base := id.Username
	if base == "" {
		base, _, _ = strings.Cut(id.Email, "@")
	}
	base = strings.Trim(usernameStrip.ReplaceAllString(strings.ToLower(base), "-"), "-._")
	if len(base) > 28 {
		base = base[:28]
	}
	if len(base) < 2 {
		base = "user"
	}
	for i := 0; i < 50; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s-%d", base, i+1)
		}
		if !ValidUsername(name) {
			continue
		}
		if u, err := m.userByName(name); err != nil {
			return "", err
		} else if u == nil {
			return name, nil
		}
	}
	return "", errors.New("could not find a free username")
}

func (m *Module) ssoComplete(w http.ResponseWriter, r *http.Request, p SSOProvider, id ssoIdentity, st ssoState) error {
	if id.Subject == "" {
		return errors.New("the provider did not say who you are")
	}
	if err := p.allows(id); err != nil {
		return err
	}
	users, err := m.users.List()
	if err != nil {
		return err
	}
	var u *User
	for i := range users {
		if users[i].SSO[p.ID] == id.Subject {
			u = &users[i]
			break
		}
	}
	if st.LinkUser != "" {
		pr := authz.From(r.Context())
		if pr == nil || pr.UserID != st.LinkUser {
			return errors.New("sign in to Cloudify as the account you are linking first")
		}
		if u != nil && u.ID != st.LinkUser {
			return fmt.Errorf("this %s account is already linked to another Cloudify account", p.Name)
		}
		me, ok, _ := m.users.Get(st.LinkUser)
		if !ok {
			return api.ErrUnauthorized
		}
		links := map[string]string{}
		for k, v := range me.SSO {
			links[k] = v
		}
		links[p.ID] = id.Subject
		if err := m.users.Patch(me.ID, map[string]any{"sso": links}); err != nil {
			return err
		}
		m.Audit(r, "auth.sso_link", me.Username, map[string]any{"provider": p.ID, "email": id.Email})
		m.ssoRedirect(w, "/account?linked="+url.QueryEscape(p.ID))
		return nil
	}
	if u == nil {
		if !p.AutoCreate {
			return fmt.Errorf("no Cloudify account is linked to this %s account. Sign in another way and link it on your account page, or ask an admin", p.Name)
		}
		name, err := m.ssoUsername(id)
		if err != nil {
			return err
		}
		nu := User{ID: ids.New(), Username: name, DisplayName: id.Name, SSO: map[string]string{p.ID: id.Subject},
			CreatedAt: m.now().UTC(), CreatedBy: "sso:" + p.ID}
		if err := m.users.Put(nu.ID, nu); err != nil {
			return err
		}
		m.Audit(r, "user.create", name, map[string]any{"via": "sso:" + p.ID, "email": id.Email})
		u = &nu
	}
	if u.Disabled {
		return errors.New("your Cloudify account is disabled")
	}
	if len(p.RoleMap) > 0 {
		roles := p.roles(id.Groups)
		if !slices.Equal(roles, u.SSORoles) {
			if err := m.users.Patch(u.ID, map[string]any{"ssoRoles": roles}); err != nil {
				return err
			}
			u.SSORoles = roles
		}
	}
	now := m.now().UTC()
	exp := now.Add(time.Duration(m.settings().SessionHours) * time.Hour)
	method := "sso:" + p.ID
	s := Session{ID: ids.New(), UserID: u.ID, CreatedAt: now, ExpiresAt: exp, LastSeenAt: now,
		IP: clientIP(r), UserAgent: truncate(r.UserAgent(), 200), Method: method}
	if err := m.sessions.Put(s.ID, s); err != nil {
		return err
	}
	_ = m.users.Patch(u.ID, map[string]any{"lastLoginAt": now})
	m.setCookie(w, r, m.sign(signedToken{Kind: "s", Subject: s.ID, UserID: u.ID, Expires: exp.Unix(), Data: json.RawMessage(`{"sso":true}`)}), exp)
	r = r.WithContext(authz.With(r.Context(), &authz.Principal{UserID: u.ID, Username: u.Username}))
	m.Audit(r, "auth.login", u.Username, map[string]any{"method": method, "groups": id.Groups})
	m.ssoRedirect(w, st.Next)
	return nil
}

var ssoTmpl = template.Must(template.New("sso").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">{{if .Next}}<meta http-equiv="refresh" content="0;url={{.Next}}">{{end}}
<title>{{.Title}}</title><style>body{font:15px/1.5 system-ui,sans-serif;max-width:32rem;margin:15vh auto;padding:0 16px;color:#1f2328;background:#fff}
@media (prefers-color-scheme:dark){body{color:#e6edf3;background:#0d1117}a{color:#7aa2ff}}</style></head>
<body>{{if .Next}}<p>Signing you in… <a href="{{.Next}}">Continue</a></p>{{else}}<h1 style="font-size:20px">{{.Title}}</h1><p>{{.Message}}</p><p><a href="/login">Back to sign-in</a></p>{{end}}</body></html>`))

// ssoRedirect finishes on a page of this site, so the browser sends the new
// (SameSite=Strict) session cookie with the next request.
func (m *Module) ssoRedirect(w http.ResponseWriter, next string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = ssoTmpl.Execute(w, map[string]string{"Next": safeNext(next), "Title": "Signing in"})
}

func (m *Module) ssoPage(w http.ResponseWriter, code int, title, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = ssoTmpl.Execute(w, map[string]string{"Title": title, "Message": msg})
}

// ---- settings API ----

// SSOProviderView hides the client secret.
type SSOProviderView struct {
	SSOProvider
	HasSecret   bool   `json:"hasSecret"`
	CallbackURL string `json:"callbackUrl"`
}

func (m *Module) handleSSOProviders(w http.ResponseWriter, r *http.Request) error {
	l, _ := m.ssoProviders().List()
	sort.Slice(l, func(i, j int) bool { return l[i].Name < l[j].Name })
	out := []SSOProviderView{}
	for _, p := range l {
		v := SSOProviderView{SSOProvider: p, HasSecret: p.SecretSealed != "", CallbackURL: BaseURL(r) + "/api/v1/auth/sso/" + p.ID + "/callback"}
		v.SecretSealed = ""
		out = append(out, v)
	}
	api.OK(w, map[string]any{"providers": out, "callbackBase": BaseURL(r) + "/api/v1/auth/sso/"})
	return nil
}

// SSOInput creates or changes a provider.
type SSOInput struct {
	Name           string              `json:"name"`
	Kind           string              `json:"kind"`
	Issuer         string              `json:"issuer"`
	ClientID       string              `json:"clientId"`
	ClientSecret   string              `json:"clientSecret,omitempty"` // empty keeps the current one
	Scopes         []string            `json:"scopes"`
	GroupsClaim    string              `json:"groupsClaim"`
	AllowedDomains []string            `json:"allowedDomains"`
	AllowedGroups  []string            `json:"allowedGroups"`
	AutoCreate     bool                `json:"autoCreate"`
	RoleMap        map[string][]string `json:"roleMap"`
	Enabled        bool                `json:"enabled"`
}

var ssoIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func cleanList(l []string, lower bool) []string {
	var out []string
	for _, s := range l {
		s = strings.TrimSpace(s)
		if lower {
			s = strings.ToLower(s)
		}
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func (m *Module) handleSSOSave(w http.ResponseWriter, r *http.Request) error {
	id := chi.URLParam(r, "provider")
	if !ssoIDRe.MatchString(id) || id == "links" || id == "providers" {
		return api.BadRequest("the id is a short name in lowercase letters, digits and '-', like google or keycloak")
	}
	var in SSOInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	p, exists, _ := m.ssoProviders().Get(id)
	now := m.now().UTC()
	if !exists {
		p = SSOProvider{ID: id, CreatedAt: now}
	}
	old := p
	switch in.Kind {
	case SSOKindOIDC, SSOKindGitHub:
		p.Kind = in.Kind
	default:
		return api.BadRequest("kind must be oidc or github")
	}
	p.Name = strings.TrimSpace(in.Name)
	if p.Name == "" {
		p.Name = id
	}
	p.Issuer = strings.TrimRight(strings.TrimSpace(in.Issuer), "/")
	if p.Kind == SSOKindGitHub && p.Issuer == "" {
		p.Issuer = "https://github.com"
	}
	if u, err := url.Parse(p.Issuer); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return api.BadRequest("enter the provider's address, starting with https://")
	}
	p.ClientID = strings.TrimSpace(in.ClientID)
	if p.ClientID == "" {
		return api.BadRequest("enter the client id from the provider")
	}
	if in.ClientSecret != "" {
		sealed, err := m.c.Keys.Seal([]byte(in.ClientSecret), []byte("sso:"+id))
		if err != nil {
			return err
		}
		p.SecretSealed = sealed
	}
	if p.SecretSealed == "" {
		return api.BadRequest("enter the client secret from the provider")
	}
	p.Scopes, p.GroupsClaim = cleanList(in.Scopes, false), strings.TrimSpace(in.GroupsClaim)
	p.AllowedDomains, p.AllowedGroups = cleanList(in.AllowedDomains, true), cleanList(in.AllowedGroups, false)
	p.AutoCreate, p.Enabled = in.AutoCreate, in.Enabled
	p.RoleMap = map[string][]string{}
	pr := authz.From(r.Context())
	for g, roles := range in.RoleMap {
		if g = strings.TrimSpace(g); g == "" {
			continue
		}
		// Mapping roles hands them out: only roles the admin could grant.
		if err := m.checkRoleDelegation(pr, roles); err != nil {
			return err
		}
		p.RoleMap[g] = cleanList(roles, false)
	}
	if p.Kind == SSOKindOIDC && p.Enabled {
		if _, err := discover(r.Context(), p.Issuer); err != nil {
			return api.BadRequest("could not find an OpenID Connect provider at %s: %v", p.Issuer, err)
		}
	}
	p.UpdatedAt = now
	// Accounts are linked by the subject alone, and a subject only means
	// something at the provider that issued it. Pointing the provider at
	// another identity service would let whoever runs that service sign in
	// as the linked accounts (skipping their 2FA), so links do not survive
	// a change of who issues the identities. A new provider drops leftovers
	// from a deleted one with the same id.
	unlinked := 0
	if !exists || old.Kind != p.Kind || old.Issuer != p.Issuer || old.ClientID != p.ClientID {
		n, err := m.unlinkSSO(p.ID)
		if err != nil {
			return err
		}
		unlinked = n
	}
	if err := m.ssoProviders().Put(p.ID, p); err != nil {
		return err
	}
	m.Audit(r, "auth.sso_provider_save", p.ID, map[string]any{"kind": p.Kind, "enabled": p.Enabled, "autoCreate": p.AutoCreate, "unlinked": unlinked})
	v := SSOProviderView{SSOProvider: p, HasSecret: true, CallbackURL: BaseURL(r) + "/api/v1/auth/sso/" + p.ID + "/callback"}
	v.SecretSealed = ""
	api.OK(w, map[string]any{"provider": v})
	return nil
}

func (m *Module) handleSSODelete(w http.ResponseWriter, r *http.Request) error {
	id := chi.URLParam(r, "provider")
	if _, ok, _ := m.ssoProviders().Get(id); !ok {
		return api.ErrNotFound
	}
	if err := m.ssoProviders().Delete(id); err != nil {
		return err
	}
	n, err := m.unlinkSSO(id)
	if err != nil {
		return err
	}
	m.Audit(r, "auth.sso_provider_delete", id, map[string]any{"unlinked": n})
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// unlinkSSO removes every account's link to a provider.
func (m *Module) unlinkSSO(provider string) (int, error) {
	users, err := m.users.List()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, u := range users {
		if _, ok := u.SSO[provider]; !ok {
			continue
		}
		links := map[string]string{}
		for k, v := range u.SSO {
			if k != provider {
				links[k] = v
			}
		}
		if err := m.users.Patch(u.ID, map[string]any{"sso": links}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// handleSSOUnlink removes one of the caller's sign-in links, unless it is
// their only way in.
func (m *Module) handleSSOUnlink(w http.ResponseWriter, r *http.Request) error {
	u, err := m.currentUser(r)
	if err != nil {
		return err
	}
	id := chi.URLParam(r, "provider")
	if _, ok := u.SSO[id]; !ok {
		return api.ErrNotFound
	}
	if u.PasswordHash == "" && len(u.SSO) == 1 && !m.hasPasskeys(u.ID) {
		return api.BadRequest("this is your only way to sign in: set a password first")
	}
	links := map[string]string{}
	for k, v := range u.SSO {
		if k != id {
			links[k] = v
		}
	}
	if err := m.users.Patch(u.ID, map[string]any{"sso": links}); err != nil {
		return err
	}
	m.Audit(r, "auth.sso_unlink", u.Username, map[string]any{"provider": id})
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// ssoSession reports whether a session token came from a single sign-on.
func ssoSession(t signedToken) bool {
	var d struct {
		SSO bool `json:"sso"`
	}
	return len(t.Data) > 0 && json.Unmarshal(t.Data, &d) == nil && d.SSO
}
