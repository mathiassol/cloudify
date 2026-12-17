package builds

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
)

// GitHub: Cloudify registers its own GitHub App with the manifest flow (the
// owner clicks through two GitHub pages), then reads repositories and clones
// them with short-lived installation tokens. One app-level webhook reaches
// the cluster for every installed repository.

// appSecrets are a GitHub App's credentials, sealed as one JSON value.
type appSecrets struct {
	PEM           string `json:"pem"`
	WebhookSecret string `json:"webhookSecret"`
	ClientSecret  string `json:"clientSecret,omitempty"`
}

// manifestTTL is how long GitHub accepts a manifest code (and how long a
// started connection waits for it).
const manifestTTL = time.Hour

// githubManifest is the app Cloudify asks GitHub to register.
func githubManifest(name, homepage, hookURL string, hookActive bool, redirect, setup string) map[string]any {
	return map[string]any{
		"name":            name,
		"url":             homepage,
		"description":     "Builds and deploys this account's repositories with Cloudify.",
		"hook_attributes": map[string]any{"url": hookURL, "active": hookActive},
		"redirect_url":    redirect,
		"setup_url":       setup,
		"setup_on_update": true,
		"public":          false,
		"default_permissions": map[string]string{
			"contents":      "read",  // clone
			"metadata":      "read",  // list repositories
			"pull_requests": "write", // the preview's address as a comment
			"statuses":      "write", // commit statuses
		},
		"default_events": []string{"push", "pull_request"},
	}
}

// githubWeb and githubAPI are GitHub's addresses (GitHub Enterprise Server:
// https://host and https://host/api/v3).
func githubAPIBase(web string) string {
	if web == "" || web == "https://github.com" {
		return "https://api.github.com"
	}
	return strings.TrimRight(web, "/") + "/api/v3"
}

// appsPath is where GitHub shows apps: /apps/<slug> (Enterprise Server:
// /github-apps/<slug>).
func appsPath(web string) string {
	if web == "" || web == "https://github.com" {
		return "/apps/"
	}
	return "/github-apps/"
}

// appJWT signs the 10-minute token a GitHub App authenticates with (RS256).
func appJWT(pemKey, issuer string, now time.Time) (string, error) {
	block, _ := pem.Decode([]byte(pemKey))
	if block == nil {
		return "", errors.New("the GitHub App's private key is not PEM")
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		key = k
	} else if k8, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rk, ok := k8.(*rsa.PrivateKey)
		if !ok {
			return "", errors.New("the GitHub App's private key is not an RSA key")
		}
		key = rk
	} else {
		return "", errors.New("the GitHub App's private key cannot be read")
	}
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	// iat a minute in the past against clock drift; exp at most 10 minutes ahead.
	claims, _ := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": issuer})
	signing := head + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// appSecretsOf opens an account's GitHub App credentials.
func (m *Module) appSecretsOf(a Account) (appSecrets, error) {
	var s appSecrets
	if a.Sealed == "" {
		return s, errors.New("the GitHub App is not set up yet")
	}
	b, err := m.c.Keys.Open(a.Sealed, accountAD(a.ID))
	if err != nil {
		return s, fmt.Errorf("could not open the stored credentials: %w", err)
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, err
	}
	return s, nil
}

// appAPI calls GitHub as the app itself (JWT).
func (m *Module) appAPI(a Account) (*hostAPI, error) {
	s, err := m.appSecretsOf(a)
	if err != nil {
		return nil, err
	}
	iss := a.ClientID
	if iss == "" {
		iss = strconv.FormatInt(a.AppID, 10)
	}
	tok, err := appJWT(s.PEM, iss, time.Now())
	if err != nil {
		return nil, err
	}
	return &hostAPI{prov: ProviderGitHub, base: a.APIBase, token: tok, hc: m.httpc}, nil
}

type cachedToken struct {
	token   string
	expires time.Time
}

// installationToken returns a token for one installation, cached until five
// minutes before it expires (GitHub gives an hour).
func (m *Module) installationToken(ctx context.Context, a Account, inst int64) (string, error) {
	key := a.ID + "/" + strconv.FormatInt(inst, 10)
	m.tokMu.Lock()
	t, ok := m.tokens[key]
	m.tokMu.Unlock()
	if ok && time.Until(t.expires) > 5*time.Minute {
		return t.token, nil
	}
	app, err := m.appAPI(a)
	if err != nil {
		return "", err
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := app.call(ctx, http.MethodPost, "/app/installations/"+strconv.FormatInt(inst, 10)+"/access_tokens", nil, &out); err != nil {
		if isStatus(err, http.StatusNotFound) {
			return "", fmt.Errorf("the GitHub App is no longer installed there (installation %d); install it again", inst)
		}
		return "", err
	}
	if out.Token == "" {
		return "", errors.New("GitHub sent no installation token")
	}
	if out.ExpiresAt.IsZero() {
		out.ExpiresAt = time.Now().Add(time.Hour)
	}
	m.tokMu.Lock()
	m.tokens[key] = cachedToken{token: out.Token, expires: out.ExpiresAt}
	m.tokMu.Unlock()
	return out.Token, nil
}

// installationAPI calls GitHub as one installation.
func (m *Module) installationAPI(ctx context.Context, a Account, inst int64) (*hostAPI, error) {
	tok, err := m.installationToken(ctx, a, inst)
	if err != nil {
		return nil, err
	}
	return &hostAPI{prov: ProviderGitHub, base: a.APIBase, token: tok, hc: m.httpc}, nil
}

// syncInstallations reads where the app is installed (never trusting the
// installation id a browser brings back from GitHub).
func (m *Module) syncInstallations(ctx context.Context, id string) (Account, error) {
	a, ok, err := m.accounts.Get(id)
	if err != nil {
		return a, err
	}
	if !ok || a.Provider != ProviderGitHub || a.Pending {
		return a, api.ErrNotFound
	}
	app, err := m.appAPI(a)
	if err != nil {
		return a, err
	}
	var all []Installation
	for page := 1; page <= maxPages; page++ {
		var list []struct {
			ID      int64 `json:"id"`
			Account struct {
				Login string `json:"login"`
				Type  string `json:"type"`
			} `json:"account"`
		}
		if err := app.call(ctx, http.MethodGet, "/app/installations?per_page=100&page="+strconv.Itoa(page), nil, &list); err != nil {
			return a, err
		}
		for _, in := range list {
			all = append(all, Installation{ID: in.ID, Account: in.Account.Login})
		}
		if len(list) < 100 {
			break
		}
	}
	a.Installations, a.UpdatedAt = all, time.Now().UTC()
	if _, err := m.accounts.PatchLive(a.ID, map[string]any{"installations": all, "updatedAt": a.UpdatedAt}); err != nil {
		return a, err
	}
	return a, nil
}

// githubRepos lists every repository the app's installations reach.
func (m *Module) githubRepos(ctx context.Context, a Account) ([]RemoteRepo, error) {
	var out []RemoteRepo
	for _, inst := range a.Installations {
		h, err := m.installationAPI(ctx, a, inst.ID)
		if err != nil {
			return nil, err
		}
		for page := 1; page <= maxPages; page++ {
			var res struct {
				Repositories []ghRepo `json:"repositories"`
			}
			if err := h.call(ctx, http.MethodGet, "/installation/repositories?per_page=100&page="+strconv.Itoa(page), nil, &res); err != nil {
				return nil, err
			}
			for _, r := range res.Repositories {
				out = append(out, r.remote(inst.ID))
			}
			if len(res.Repositories) < 100 {
				break
			}
		}
	}
	return out, nil
}

// githubFind finds owner/name among the installations: the one for its owner
// first.
func (m *Module) githubFind(ctx context.Context, a Account, slug string) (RemoteRepo, error) {
	owner, _, _ := strings.Cut(slug, "/")
	insts := append([]Installation(nil), a.Installations...)
	for i, in := range insts {
		if strings.EqualFold(in.Account, owner) {
			insts[0], insts[i] = insts[i], insts[0]
			break
		}
	}
	for _, in := range insts {
		h, err := m.installationAPI(ctx, a, in.ID)
		if err != nil {
			return RemoteRepo{}, err
		}
		r, err := h.getRepo(ctx, slug, in.ID)
		if err == nil {
			return r, nil
		}
		if !isStatus(err, http.StatusNotFound) && !isStatus(err, http.StatusForbidden) {
			return RemoteRepo{}, err
		}
	}
	if len(a.Installations) == 0 {
		return RemoteRepo{}, api.BadRequest("the GitHub App is not installed anywhere yet; install it on the repository first")
	}
	return RemoteRepo{}, api.BadRequest("the GitHub App cannot reach %s; add the repository to the app's installation on GitHub", slug)
}

// convertManifest trades the code GitHub sent back for the new app.
func (m *Module) convertManifest(ctx context.Context, apiBase, code string) (appConversion, error) {
	var out appConversion
	h := &hostAPI{prov: ProviderGitHub, base: apiBase, hc: m.httpc}
	err := h.call(ctx, http.MethodPost, "/app-manifests/"+url.PathEscape(code)+"/conversions", nil, &out)
	if err != nil {
		if isStatus(err, http.StatusNotFound) || isStatus(err, http.StatusUnprocessableEntity) {
			return out, api.BadRequest("GitHub did not accept the code (it is valid for an hour and works once); connect again")
		}
		// Not GitHub's words: the Enterprise address is the caller's choice.
		var he *hostError
		if errors.As(err, &he) {
			return out, api.BadRequest("%s did not answer like GitHub", apiBase)
		}
		return out, api.BadRequest("could not reach %s", apiBase)
	}
	if out.ID == 0 || out.PEM == "" || out.Slug == "" {
		return out, errors.New("GitHub's answer has no app")
	}
	return out, nil
}

// appConversion is GitHub's answer to POST /app-manifests/{code}/conversions.
type appConversion struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	WebhookSecret string `json:"webhook_secret"`
	PEM           string `json:"pem"`
	HTMLURL       string `json:"html_url"`
	Owner         struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"owner"`
}

// ghEventRepo is the repository a GitHub App webhook is about.
type ghEventRepo struct {
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// handleGitHubApp receives the app's webhook (no login: the app's webhook
// secret proves it) and hands pushes and pull requests to every repo that
// tracks the repository.
func (m *Module) handleGitHubApp(w http.ResponseWriter, r *http.Request) error {
	a, ok, _ := m.accounts.Get(chi.URLParam(r, "id"))
	body, err := io.ReadAll(io.LimitReader(r.Body, maxHookBody))
	if err != nil {
		return api.BadRequest("could not read the body")
	}
	secret := ""
	if ok && a.Provider == ProviderGitHub && !a.Pending {
		if s, err := m.appSecretsOf(a); err == nil {
			secret = s.WebhookSecret
		}
	}
	if r.Header.Get("X-Hub-Signature-256") == "" || !verify(r, body, secret) {
		return api.E(http.StatusUnauthorized, "bad_signature", "unknown account or wrong webhook secret")
	}
	reply := func(s string) error {
		api.JSON(w, http.StatusAccepted, map[string]any{"result": s})
		return nil
	}
	if m.replayed(r) {
		return reply("ignored: delivered already")
	}
	event := r.Header.Get("X-GitHub-Event")
	switch event {
	case "ping":
		return reply("pong")
	case "installation", "installation_repositories":
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if _, err := m.syncInstallations(ctx, a.ID); err != nil {
				m.log.Warn("github installations", "account", a.ID, "err", err)
			}
		}()
		return reply("installations refreshed")
	case "push", "pull_request":
	default:
		return reply("ignored: event " + event)
	}
	var ev ghEventRepo
	if err := json.Unmarshal(body, &ev); err != nil {
		return api.BadRequest("not a GitHub event")
	}
	repos := m.reposOf(a.ID, ev.Repository.ID, ev.Repository.FullName)
	if len(repos) == 0 {
		return reply("ignored: no app deploys " + ev.Repository.FullName)
	}
	var results []string
	for _, repo := range repos {
		res, err := m.dispatch(repo, ProviderGitHub, event, body)
		if err != nil {
			res = "error: " + err.Error()
		}
		results = append(results, repo.ID+": "+res)
	}
	return reply(strings.Join(results, "; "))
}

// reposOf are the repos added from an account for one host repository.
func (m *Module) reposOf(account string, remoteID int64, fullName string) []Repo {
	all, _ := m.repos.FindBy("account", account)
	var out []Repo
	for _, r := range all {
		// With an id on both sides only the id counts: a renamed or
		// re-created repository must not take over another's deploys.
		if r.RemoteID != 0 && remoteID != 0 {
			if r.RemoteID == remoteID {
				out = append(out, r)
			}
			continue
		}
		if fullName != "" && strings.EqualFold(r.Remote, fullName) {
			out = append(out, r)
		}
	}
	return out
}
