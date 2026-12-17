package builds

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
)

// Account is a Git host account connected once: a GitHub App Cloudify
// registered, or a GitLab, Gitea or Forgejo access token. Repositories are
// then picked from its list; it clones them, sets up their webhooks, reports
// commit statuses and comments the preview's address on pull requests.
type Account struct {
	ID       string `json:"id"`
	Provider string `json:"provider"` // github | gitlab | gitea | forgejo
	URL      string `json:"url"`      // the host's web address
	APIBase  string `json:"apiBase"`
	Login    string `json:"login,omitempty"` // the token's user, or the app's owner
	Org      string `json:"org,omitempty"`   // GitHub: the organization the app was created in
	// HookBase is the address the Git host reaches Cloudify at for webhooks
	// (default: the console's public address).
	HookBase string `json:"hookBase,omitempty"`
	// Sealed is the access token, or the GitHub App's credentials (JSON).
	Sealed string `json:"sealed,omitempty"`

	// GitHub App.
	AppID         int64          `json:"appId,omitempty"`
	AppSlug       string         `json:"appSlug,omitempty"`
	ClientID      string         `json:"clientId,omitempty"`
	Installations []Installation `json:"installations,omitempty"`
	// Pending: the app is being created on GitHub; StateHash proves the return.
	Pending   bool   `json:"pending,omitempty"`
	StateHash string `json:"stateHash,omitempty"`

	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Installation is where a GitHub App is installed (a user or organization).
type Installation struct {
	ID      int64  `json:"id"`
	Account string `json:"account"`
}

func accountAD(id string) []byte { return []byte("git-account:" + id) }

// AccountView is an account without its secrets.
type AccountView struct {
	Account
	Sealed     string `json:"sealed,omitempty"`
	StateHash  string `json:"stateHash,omitempty"`
	Name       string `json:"name"`                 // e.g. "GitHub · acme"
	Repos      int    `json:"repos"`                // repositories added from it
	Hooks      bool   `json:"hooks"`                // the host can deliver webhooks
	HookNote   string `json:"hookNote,omitempty"`   // why not
	InstallURL string `json:"installUrl,omitempty"` // GitHub: where to install the app on more repositories
	AppURL     string `json:"appUrl,omitempty"`     // GitHub: the app's settings page
}

var providerName = map[string]string{ProviderGitHub: "GitHub", ProviderGitLab: "GitLab", ProviderGitea: "Gitea", ProviderForgejo: "Forgejo"}

func (m *Module) accountView(a Account) AccountView {
	v := AccountView{Account: a, Name: providerName[a.Provider]}
	if a.Login != "" {
		v.Name += " · " + a.Login
	}
	if all, err := m.repos.FindBy("account", a.ID); err == nil {
		v.Repos = len(all)
	}
	v.Hooks = m.hookBase(a) != ""
	switch {
	case v.Hooks:
	case a.Provider == ProviderGitHub:
		v.HookNote = "GitHub cannot reach this cluster: it had no public console address when the app was created, so pushes and pull requests do not deploy by themselves. Deploys work by hand. Once the console has a public address, connect GitHub again."
	default:
		v.HookNote = "Pushes and pull requests need a public console address (Settings), or a webhook address on the account. Deploys work by hand."
	}
	if a.Provider == ProviderGitHub && a.AppSlug != "" {
		v.InstallURL = strings.TrimRight(a.URL, "/") + appsPath(a.URL) + a.AppSlug + "/installations/new"
		if a.Org != "" {
			v.AppURL = strings.TrimRight(a.URL, "/") + "/organizations/" + a.Org + "/settings/apps/" + a.AppSlug
		} else {
			v.AppURL = strings.TrimRight(a.URL, "/") + "/settings/apps/" + a.AppSlug
		}
	}
	return v
}

// hookBase is where the Git host sends webhooks ("" when it cannot).
func (m *Module) hookBase(a Account) string {
	if a.HookBase != "" || a.Provider == ProviderGitHub {
		// GitHub's hook is part of the app, set when it was created (active
		// only with a public console address then).
		return a.HookBase
	}
	return m.consoleBase()
}

// slugRe is owner/name, or group/subgroup/project on GitLab.
var slugRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$`)

// validSlug checks a repository name before it goes into API paths.
func validSlug(s string) bool {
	if len(s) > 255 || !slugRe.MatchString(s) {
		return false
	}
	for _, seg := range strings.Split(s, "/") {
		if strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return true
}

// ghNameRe is a GitHub user or organization name.
var ghNameRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// featureBlocker says why accounts cannot be connected yet ("" = they can):
// servers on an older version would not route the new webhooks.
func (m *Module) featureBlocker() string {
	if m.nodes == nil {
		return ""
	}
	var old []string
	for _, n := range m.nodes.List() {
		if !n.Removed && n.ID != m.c.NodeID && !n.Has(nodes.FeatureGitAccounts) {
			old = append(old, n.Name)
		}
	}
	if len(old) == 0 {
		return ""
	}
	sort.Strings(old)
	return "update every server first: " + strings.Join(old, ", ") + " run a Cloudify version without Git accounts"
}

// gitFeature reports whether a server routes accounts' webhooks and builds
// approved fork pull requests (FeatureGitAccounts).
func (m *Module) gitFeature(node string) bool {
	if m.nodes == nil || node == m.c.NodeID {
		return true
	}
	n, ok := m.nodes.Get(node)
	return ok && n.Has(nodes.FeatureGitAccounts)
}

// forkBlocker says why fork pull requests of a repo cannot wait for approval
// ("" = they can): an older server would fail or mis-build them.
func (m *Module) forkBlocker(repo Repo) string {
	if b := m.featureBlocker(); b != "" {
		return b
	}
	if !m.gitFeature(repo.Node) {
		return "the server that builds " + repo.ID + " runs a Cloudify version without fork approvals; update it first"
	}
	return ""
}

// cleanBase validates the browser's origin (an address GitHub sends the
// browser back to; Cloudify never calls it).
func cleanBase(raw, what string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", api.BadRequest("%s must be an https:// address", what)
	}
	return raw, nil
}

func (m *Module) accountRoutes(r chi.Router) {
	// The GitHub App's webhook: no login, the app's secret proves GitHub.
	r.Post("/hooks/github/{id}", api.Handler(m.handleGitHubApp))
	r.Route("/git-accounts", func(r chi.Router) {
		r.Use(authz.Authenticated)
		// Accounts reach every repository they can: the "*" scope of the
		// permission that adds repositories.
		r.Use(authz.Require(pods.ActCreate, authz.Any))
		r.Get("/", api.Handler(m.handleAccounts))
		r.Post("/", api.Handler(m.handleAccountAdd))
		r.Post("/github", api.Handler(m.handleGitHubStart))
		r.Get("/{id}", api.Handler(m.handleAccountGet))
		r.Delete("/{id}", api.Handler(m.handleAccountRemove))
		r.Post("/{id}/github/finish", api.Handler(m.handleGitHubFinish))
		r.Post("/{id}/sync", api.Handler(m.handleAccountSync))
		r.Get("/{id}/repos", api.Handler(m.handleAccountRepos))
	})
}

func (m *Module) account(id string) (Account, error) {
	a, ok, err := m.accounts.Get(id)
	if err != nil {
		return a, err
	}
	if !ok {
		return a, api.ErrNotFound
	}
	return a, nil
}

func (m *Module) handleAccounts(w http.ResponseWriter, _ *http.Request) error {
	all, err := m.accounts.List()
	if err != nil {
		return err
	}
	out := make([]AccountView, 0, len(all))
	for _, a := range all {
		if a.Pending {
			if time.Since(a.CreatedAt) > manifestTTL {
				_ = m.accounts.Delete(a.ID) // a GitHub connection never finished
			}
			continue
		}
		out = append(out, m.accountView(a))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	api.JSON(w, http.StatusOK, map[string]any{"accounts": out, "blocker": m.featureBlocker(), "publicConsole": m.consoleBase() != ""})
	return nil
}

func (m *Module) handleAccountGet(w http.ResponseWriter, r *http.Request) error {
	a, err := m.account(chi.URLParam(r, "id"))
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusOK, map[string]any{"account": m.accountView(a)})
	return nil
}

// AccountInput adds a GitLab, Gitea or Forgejo account.
type AccountInput struct {
	Provider string `json:"provider"`
	URL      string `json:"url"`
	Token    string `json:"token"`
	HookBase string `json:"hookBase,omitempty"`
}

func (m *Module) handleAccountAdd(w http.ResponseWriter, r *http.Request) error {
	var in AccountInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	a, err := m.AddAccount(r.Context(), in, authz.From(r.Context()).UserID)
	if err != nil {
		return err
	}
	m.c.Audit(r, "git-account.add", a.ID, map[string]any{"provider": a.Provider, "url": a.URL, "login": a.Login})
	api.JSON(w, http.StatusCreated, map[string]any{"account": m.accountView(a)})
	return nil
}

// AddAccount checks a token against the host and stores it sealed.
func (m *Module) AddAccount(ctx context.Context, in AccountInput, by string) (Account, error) {
	if b := m.featureBlocker(); b != "" {
		return Account{}, api.Conflict("%s", b)
	}
	a := Account{ID: ids.New(), Provider: strings.ToLower(strings.TrimSpace(in.Provider)), CreatedBy: by}
	var err error
	switch a.Provider {
	case ProviderGitLab, ProviderGitea, ProviderForgejo:
	case ProviderGitHub:
		return a, api.BadRequest("GitHub accounts connect through a GitHub App: use Connect GitHub in the console")
	default:
		return a, api.BadRequest("provider must be gitlab, gitea or forgejo")
	}
	if in.URL == "" && a.Provider == ProviderGitLab {
		in.URL = "https://gitlab.com"
	}
	if a.URL, err = m.checkBase(ctx, in.URL, "the host's address"); err != nil {
		return a, err
	}
	if in.HookBase != "" {
		if a.HookBase, err = m.checkBase(ctx, in.HookBase, "the webhook address"); err != nil {
			return a, err
		}
	}
	in.Token = strings.TrimSpace(in.Token)
	if in.Token == "" {
		return a, api.BadRequest("an access token is required")
	}
	a.APIBase = a.URL + "/api/v1"
	if a.Provider == ProviderGitLab {
		a.APIBase = a.URL + "/api/v4"
	}
	h := &hostAPI{prov: a.Provider, base: a.APIBase, token: in.Token, hc: m.httpc}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if a.Login, err = h.user(cctx); err != nil || a.Login == "" {
		// Say what went wrong, never what the other side answered: the
		// address is the caller's choice.
		var he *hostError
		switch {
		case errors.As(err, &he) && (he.Status == http.StatusUnauthorized || he.Status == http.StatusForbidden):
			return a, api.BadRequest("%s refused the token", a.URL)
		case errors.As(err, &he) || err == nil:
			return a, api.BadRequest("%s did not answer like a %s server", a.URL, providerName[a.Provider])
		}
		return a, api.BadRequest("could not reach %s", a.URL)
	}
	if a.Sealed, err = m.c.Keys.Seal([]byte(in.Token), accountAD(a.ID)); err != nil {
		return a, err
	}
	now := time.Now().UTC()
	a.CreatedAt, a.UpdatedAt = now, now
	return a, m.accounts.Put(a.ID, a)
}

// GitHubStart begins the manifest flow.
type GitHubStart struct {
	Org    string `json:"org,omitempty"`  // create the app in this organization
	URL    string `json:"url,omitempty"`  // GitHub Enterprise Server address (default github.com)
	Origin string `json:"origin"`         // the console's address in the browser (GitHub sends the browser back there)
	Name   string `json:"name,omitempty"` // the app's name (GitHub names are unique)
}

func (m *Module) handleGitHubStart(w http.ResponseWriter, r *http.Request) error {
	if b := m.featureBlocker(); b != "" {
		return api.Conflict("%s", b)
	}
	var in GitHubStart
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	origin, err := cleanBase(in.Origin, "origin")
	if err != nil {
		return err
	}
	web := "https://github.com"
	if in.URL != "" {
		if web, err = m.checkBase(r.Context(), in.URL, "the GitHub Enterprise address"); err != nil {
			return err
		}
	}
	org := strings.TrimSpace(in.Org)
	if org != "" && !ghNameRe.MatchString(org) {
		return api.BadRequest("organization %q is not a GitHub name", org)
	}
	state := ids.Random(20)
	sum := sha256.Sum256([]byte(state))
	now := time.Now().UTC()
	a := Account{ID: ids.New(), Provider: ProviderGitHub, URL: web, APIBase: githubAPIBase(web), Org: org, Login: org,
		Pending: true, StateHash: hex.EncodeToString(sum[:]), CreatedAt: now, UpdatedAt: now, CreatedBy: authz.From(r.Context()).UserID}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = "Cloudify " + a.ID[:6]
	}
	if len(name) > 34 {
		name = name[:34]
	}
	base := m.consoleBase()
	hookURL := origin + "/api/v1/hooks/github/" + a.ID
	if base != "" {
		hookURL = base + "/api/v1/hooks/github/" + a.ID
	}
	homepage := origin
	if base != "" {
		homepage = base
		a.HookBase = base
	}
	manifest := githubManifest(name, homepage, hookURL, base != "",
		origin+"/repos/github/created/"+a.ID, origin+"/repos/github/installed/"+a.ID)
	mb, _ := json.Marshal(manifest)
	action := web + "/settings/apps/new?state=" + url.QueryEscape(state)
	if org != "" {
		action = web + "/organizations/" + url.PathEscape(org) + "/settings/apps/new?state=" + url.QueryEscape(state)
	}
	if err := m.accounts.Put(a.ID, a); err != nil {
		return err
	}
	m.c.Audit(r, "git-account.github.start", a.ID, map[string]any{"org": org, "url": web, "hooks": base != ""})
	api.JSON(w, http.StatusCreated, map[string]any{"account": m.accountView(a), "action": action, "manifest": string(mb), "hooks": base != ""})
	return nil
}

func (m *Module) handleGitHubFinish(w http.ResponseWriter, r *http.Request) error {
	a, err := m.account(chi.URLParam(r, "id"))
	if err != nil {
		return err
	}
	var in struct {
		Code  string `json:"code"`
		State string `json:"state"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(in.State))
	who := authz.From(r.Context()).UserID
	if !a.Pending || a.Provider != ProviderGitHub || in.State == "" ||
		subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(a.StateHash)) != 1 || a.CreatedBy != who {
		return api.BadRequest("this GitHub connection was not started here or is finished already; connect again")
	}
	if time.Since(a.CreatedAt) > manifestTTL {
		_ = m.accounts.Delete(a.ID)
		return api.BadRequest("the GitHub connection took longer than an hour; connect again")
	}
	if in.Code == "" || len(in.Code) > 200 {
		return api.BadRequest("GitHub sent no code")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	conv, err := m.convertManifest(ctx, a.APIBase, in.Code)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(appSecrets{PEM: conv.PEM, WebhookSecret: conv.WebhookSecret, ClientSecret: conv.ClientSecret})
	sealed, err := m.c.Keys.Seal(b, accountAD(a.ID))
	if err != nil {
		return err
	}
	a.Pending, a.StateHash, a.Sealed = false, "", sealed
	a.AppID, a.AppSlug, a.ClientID, a.Login = conv.ID, conv.Slug, conv.ClientID, conv.Owner.Login
	a.UpdatedAt = time.Now().UTC()
	if err := m.accounts.Put(a.ID, a); err != nil {
		return err
	}
	m.c.Audit(r, "git-account.connect", a.ID, map[string]any{"provider": a.Provider, "app": a.AppSlug, "owner": a.Login})
	api.JSON(w, http.StatusOK, map[string]any{"account": m.accountView(a)})
	return nil
}

func (m *Module) handleAccountSync(w http.ResponseWriter, r *http.Request) error {
	a, err := m.account(chi.URLParam(r, "id"))
	if err != nil {
		return err
	}
	if a.Provider == ProviderGitHub {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if a, err = m.syncInstallations(ctx, a.ID); err != nil {
			return err
		}
		m.c.Audit(r, "git-account.sync", a.ID, map[string]any{"installations": len(a.Installations)})
	}
	api.JSON(w, http.StatusOK, map[string]any{"account": m.accountView(a)})
	return nil
}

func (m *Module) handleAccountRemove(w http.ResponseWriter, r *http.Request) error {
	a, err := m.account(chi.URLParam(r, "id"))
	if err != nil {
		return err
	}
	if used, _ := m.repos.FindBy("account", a.ID); len(used) > 0 {
		names := make([]string, 0, len(used))
		for _, u := range used {
			names = append(names, u.ID)
		}
		sort.Strings(names)
		return api.Conflict("repositories use this account: %s; disconnect them first", strings.Join(names, ", "))
	}
	v := m.accountView(a)
	if err := m.accounts.Delete(a.ID); err != nil {
		return err
	}
	m.tokMu.Lock()
	for k := range m.tokens {
		if strings.HasPrefix(k, a.ID+"/") {
			delete(m.tokens, k)
		}
	}
	m.tokMu.Unlock()
	m.c.Audit(r, "git-account.remove", a.ID, map[string]any{"provider": a.Provider, "login": a.Login})
	out := map[string]any{"ok": true}
	if v.AppURL != "" {
		out["note"] = "Cloudify no longer uses the GitHub App. Delete it on GitHub too: " + v.AppURL
	}
	api.JSON(w, http.StatusOK, out)
	return nil
}

// repoList is what the repository picker shows.
func (m *Module) handleAccountRepos(w http.ResponseWriter, r *http.Request) error {
	a, err := m.account(chi.URLParam(r, "id"))
	if err != nil {
		return err
	}
	if a.Pending {
		return api.BadRequest("the GitHub App is not created yet")
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	list, err := m.accountRepos(ctx, a)
	if err != nil {
		return err
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	out := make([]RemoteRepo, 0, len(list))
	for _, x := range list {
		if q == "" || strings.Contains(strings.ToLower(x.FullName), q) {
			out = append(out, x)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].FullName) < strings.ToLower(out[j].FullName) })
	api.JSON(w, http.StatusOK, map[string]any{"repos": out})
	return nil
}

func (m *Module) accountRepos(ctx context.Context, a Account) ([]RemoteRepo, error) {
	if a.Provider == ProviderGitHub {
		return m.githubRepos(ctx, a)
	}
	h, err := m.tokenAPI(a)
	if err != nil {
		return nil, err
	}
	return h.listRepos(ctx)
}

// accountToken opens a GitLab, Gitea or Forgejo account's token.
func (m *Module) accountToken(a Account) (string, error) {
	b, err := m.c.Keys.Open(a.Sealed, accountAD(a.ID))
	if err != nil {
		return "", fmt.Errorf("could not open the account's stored token: %w", err)
	}
	return string(b), nil
}

func (m *Module) tokenAPI(a Account) (*hostAPI, error) {
	tok, err := m.accountToken(a)
	if err != nil {
		return nil, err
	}
	return &hostAPI{prov: a.Provider, base: a.APIBase, token: tok, hc: m.httpc}, nil
}

// repoAPI calls the host for a repo added from an account.
func (m *Module) repoAPI(ctx context.Context, repo Repo) (*hostAPI, Account, error) {
	a, ok, err := m.accounts.Get(repo.Account)
	if err != nil {
		return nil, a, err
	}
	if !ok || a.Pending {
		return nil, a, fmt.Errorf("the account %s this repository was added from is gone", repo.Account)
	}
	if a.Provider == ProviderGitHub {
		inst := repo.Installation
		if inst == 0 {
			r, err := m.githubFind(ctx, a, repo.Remote)
			if err != nil {
				return nil, a, err
			}
			inst = r.Installation
		}
		h, err := m.installationAPI(ctx, a, inst)
		return h, a, err
	}
	h, err := m.tokenAPI(a)
	return h, a, err
}

// cloneLogin is the username and password a clone of an account's repo uses.
func (m *Module) cloneLogin(ctx context.Context, repo Repo) (user, pass string, err error) {
	h, a, err := m.repoAPI(ctx, repo)
	if err != nil {
		return "", "", err
	}
	switch a.Provider {
	case ProviderGitHub:
		return "x-access-token", h.token, nil
	case ProviderGitLab:
		return "oauth2", h.token, nil
	}
	return a.Login, h.token, nil
}

// fromAccount fills a new repo from an account's repository (owner/name).
func (m *Module) fromAccount(ctx context.Context, repo *Repo, accountID, slug string) (Account, error) {
	a, err := m.account(accountID)
	if err != nil {
		if err == api.ErrNotFound {
			return a, api.BadRequest("unknown account %q", accountID)
		}
		return a, err
	}
	if a.Pending {
		return a, api.BadRequest("the GitHub App is not created yet")
	}
	slug = strings.TrimSpace(slug)
	if !validSlug(slug) {
		return a, api.BadRequest("name the repository as owner/name")
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var rr RemoteRepo
	if a.Provider == ProviderGitHub {
		rr, err = m.githubFind(cctx, a, slug)
	} else {
		var h *hostAPI
		if h, err = m.tokenAPI(a); err == nil {
			rr, err = h.getRepo(cctx, slug, 0)
		}
		if isStatus(err, http.StatusNotFound) {
			err = api.BadRequest("%s has no repository %s that the token can read", a.URL, slug)
		}
	}
	if err != nil {
		return a, err
	}
	repo.URL, repo.Auth, repo.Username = rr.CloneURL, AuthAccount, ""
	repo.Account, repo.Remote, repo.RemoteID, repo.Installation = a.ID, rr.FullName, rr.ID, rr.Installation
	repo.Provider = a.Provider
	return a, nil
}

// ensureHook (re)creates the webhook on a GitLab, Gitea or Forgejo repository
// with the repo's current secret. GitHub repos use the app's webhook.
func (m *Module) ensureHook(ctx context.Context, repo *Repo) (string, error) {
	if repo.Account == "" {
		return "", nil
	}
	a, err := m.account(repo.Account)
	if err != nil {
		return "", err
	}
	if a.Provider == ProviderGitHub {
		return "", nil
	}
	base := m.hookBase(a)
	if base == "" {
		return "no webhook: the console has no public address and the account has no webhook address, so pushes do not deploy by themselves", nil
	}
	h, err := m.tokenAPI(a)
	if err != nil {
		return "", err
	}
	// The new webhook first: if that fails, the old one (and the secret it
	// carries, which the caller keeps) still works.
	id, err := h.createHook(ctx, repo.Remote, repo.RemoteID, base+"/api/v1/hooks/repos/"+repo.ID, m.hookSecret(*repo))
	if err != nil {
		return "", fmt.Errorf("could not add the webhook to %s (the token needs permission to manage webhooks): %w", repo.Remote, err)
	}
	old := repo.RemoteHook
	repo.RemoteHook = id
	if _, err := m.repos.PatchLive(repo.ID, map[string]any{"remoteHook": id, "hookSealed": repo.HookSealed}); err != nil {
		_ = h.deleteHook(ctx, repo.Remote, repo.RemoteID, id)
		repo.RemoteHook = old
		return "", err
	}
	if old != 0 && old != id {
		if err := h.deleteHook(ctx, repo.Remote, repo.RemoteID, old); err != nil {
			m.log.Warn("old webhook not removed from the Git host", "repo", repo.ID, "hook", old, "err", err)
		}
	}
	return "", nil
}

// dropHook removes the webhook Cloudify added (best effort).
func (m *Module) dropHook(ctx context.Context, repo Repo) {
	if repo.Account == "" || repo.RemoteHook == 0 {
		return
	}
	a, err := m.account(repo.Account)
	if err != nil || a.Provider == ProviderGitHub {
		return
	}
	h, err := m.tokenAPI(a)
	if err == nil {
		err = h.deleteHook(ctx, repo.Remote, repo.RemoteID, repo.RemoteHook)
	}
	if err != nil {
		m.log.Warn("webhook not removed from the Git host", "repo", repo.ID, "err", err)
	}
}
