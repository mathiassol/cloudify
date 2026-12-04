package catalog

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/store"
)

// ActManage allows adding and removing community catalogs.
const ActManage = "settings.manage"

// RefreshEvery is how often community catalogs are fetched again.
const RefreshEvery = 24 * time.Hour

// Source is a community catalog: a Git repository with an apps/ folder.
type Source struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	URL      string    `json:"url"`
	Ref      string    `json:"ref,omitempty"` // branch or tag; default branch when empty
	AddedAt  time.Time `json:"addedAt"`
	AddedBy  string    `json:"addedBy,omitempty"`
	SyncedAt time.Time `json:"syncedAt,omitzero"`
	Commit   string    `json:"commit,omitempty"`
	Apps     int       `json:"apps"`
	Error    string    `json:"error,omitempty"`
}

// stored is a community app, replicated so every server lists it.
type stored struct {
	Key string `json:"key"`
	App App    `json:"app"`
}

// Module implements core.Module.
type Module struct {
	c       *core.Core
	log     *slog.Logger
	sources store.Collection[Source]
	apps    store.Collection[stored]
	builtin []App

	syncMu sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// fetch clones a catalog; replaced in tests.
	fetch func(ctx context.Context, url, ref string) (fs.FS, string, func(), error)
}

// New returns the module.
func New() *Module { return &Module{fetch: gitFetch} }

func (m *Module) Name() string { return "catalog" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "catalog")
	m.sources = store.NewCollection[Source](c.Store, "catalog_sources")
	m.apps = store.NewCollection[stored](c.Store, "catalog_apps")
	m.builtin = BuiltinApps()
	for _, a := range m.builtin {
		if a.Error != "" {
			m.log.Error("built-in app is invalid", "app", a.ID, "err", a.Error)
		}
	}
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				all, _ := m.sources.List()
				for _, s := range all {
					// Every server may do this; the result is the same.
					if time.Since(s.SyncedAt) > RefreshEvery+time.Duration(len(m.c.NodeID)%30)*time.Minute {
						_, _ = m.Sync(ctx, s.ID)
					}
				}
			}
		}
	}()
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	m.wg.Wait()
	return nil
}

// Apps lists every app: built-in first, then community catalogs.
func (m *Module) Apps() []App {
	out := append([]App(nil), m.builtin...)
	all, _ := m.apps.List()
	var comm []App
	for _, s := range all {
		comm = append(comm, s.App)
	}
	sort.Slice(comm, func(i, j int) bool { return comm[i].Name < comm[j].Name })
	return append(out, comm...)
}

// App finds one app by source and id.
func (m *Module) App(source, id string) (App, bool) {
	if source == Builtin {
		for _, a := range m.builtin {
			if a.ID == id {
				return a, true
			}
		}
		return App{}, false
	}
	s, ok, _ := m.apps.Get(source + "/" + id)
	return s.App, ok
}

// gitFetch clones a repository (shallow) into a temporary folder.
func gitFetch(ctx context.Context, repo, ref string) (fs.FS, string, func(), error) {
	dir, err := os.MkdirTemp("", "cloudify-catalog-")
	if err != nil {
		return nil, "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	opts := &git.CloneOptions{URL: repo, Depth: 1, SingleBranch: true, Tags: git.NoTags}
	if ref != "" {
		opts.ReferenceName = plumbing.NewBranchReferenceName(ref)
	}
	r, err := git.PlainCloneContext(ctx, dir, false, opts)
	if err != nil && ref != "" {
		// Maybe a tag.
		_ = os.RemoveAll(dir)
		_ = os.MkdirAll(dir, 0o700)
		opts.ReferenceName = plumbing.NewTagReferenceName(ref)
		r, err = git.PlainCloneContext(ctx, dir, false, opts)
	}
	if err != nil {
		cleanup()
		return nil, "", nil, err
	}
	head, err := r.Head()
	if err != nil {
		cleanup()
		return nil, "", nil, err
	}
	return os.DirFS(filepath.Clean(dir)), head.Hash().String(), cleanup, nil
}

// Sync fetches a community catalog and replaces its apps.
func (m *Module) Sync(ctx context.Context, id string) (Source, error) {
	m.syncMu.Lock()
	defer m.syncMu.Unlock()
	s, ok, _ := m.sources.Get(id)
	if !ok {
		return Source{}, api.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	fsys, commit, cleanup, err := m.fetch(ctx, s.URL, s.Ref)
	s.SyncedAt = time.Now().UTC()
	if err != nil {
		s.Error = "could not fetch the repository: " + err.Error()
		_ = m.sources.Put(s.ID, s)
		return s, nil
	}
	defer cleanup()
	apps := load(fsys, s.ID)
	if len(apps) == 0 {
		s.Error = "no apps found (expected apps/<id>/app.yaml in the repository)"
		_ = m.sources.Put(s.ID, s)
		return s, nil
	}
	if len(apps) > 1000 {
		apps = apps[:1000]
	}
	keep := map[string]bool{}
	for _, a := range apps {
		keep[a.Key()] = true
		_ = m.apps.Put(a.Key(), stored{Key: a.Key(), App: a})
	}
	if old, err := m.apps.List(); err == nil {
		for _, o := range old {
			if o.App.Source == s.ID && !keep[o.Key] {
				_ = m.apps.Delete(o.Key)
			}
		}
	}
	s.Commit, s.Apps, s.Error = commit, len(apps), ""
	_ = m.sources.Put(s.ID, s)
	m.log.Info("catalog synced", "source", s.Name, "apps", len(apps), "commit", short(commit))
	return s, nil
}

func short(h string) string {
	if len(h) > 10 {
		return h[:10]
	}
	return h
}

// ---- API ----

// AppView is an app without its compose file (the list).
type AppView struct {
	App
	Compose string `json:"-"`
}

func (m *Module) Routes(r chi.Router) {
	r.Route("/catalog", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleList))
		r.Get("/apps/{source}/{id}", api.Handler(m.handleApp))
		r.With(authz.Require(ActManage, authz.Any)).Post("/sources", api.Handler(m.handleAddSource))
		r.With(authz.Require(ActManage, authz.Any)).Post("/sources/{id}/sync", api.Handler(m.handleSync))
		r.With(authz.Require(ActManage, authz.Any)).Delete("/sources/{id}", api.Handler(m.handleDeleteSource))
	})
}

func (m *Module) handleList(w http.ResponseWriter, _ *http.Request) error {
	var apps []AppView
	for _, a := range m.Apps() {
		apps = append(apps, AppView{App: a})
	}
	sources, _ := m.sources.List()
	sort.Slice(sources, func(i, j int) bool { return sources[i].Name < sources[j].Name })
	api.JSON(w, http.StatusOK, map[string]any{"apps": apps, "categories": Categories, "sources": sources})
	return nil
}

func (m *Module) handleApp(w http.ResponseWriter, r *http.Request) error {
	a, ok := m.App(chi.URLParam(r, "source"), chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	api.JSON(w, http.StatusOK, map[string]any{"app": a})
	return nil
}

func (m *Module) handleAddSource(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		URL  string `json:"url"`
		Ref  string `json:"ref"`
		Name string `json:"name"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	u, err := url.Parse(strings.TrimSpace(in.URL))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return api.BadRequest("use the repository's https:// address, e.g. https://github.com/owner/catalog")
	}
	in.Ref = strings.TrimSpace(in.Ref)
	if strings.ContainsAny(in.Ref, " ~^:?*[\\") {
		return api.BadRequest("ref must be a branch or tag name")
	}
	all, _ := m.sources.List()
	for _, s := range all {
		if s.URL == u.String() && s.Ref == in.Ref {
			return api.Conflict("this catalog is already added")
		}
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), ".git")
	}
	s := Source{ID: ids.New(), Name: name, URL: u.String(), Ref: in.Ref, AddedAt: time.Now().UTC(), AddedBy: authz.From(r.Context()).UserID}
	if err := m.sources.Put(s.ID, s); err != nil {
		return err
	}
	s, err = m.Sync(r.Context(), s.ID)
	if err != nil {
		return err
	}
	m.c.Audit(r, "catalog.source_add", s.URL, map[string]any{"apps": s.Apps})
	api.JSON(w, http.StatusCreated, map[string]any{"source": s})
	return nil
}

func (m *Module) handleSync(w http.ResponseWriter, r *http.Request) error {
	s, err := m.Sync(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusOK, map[string]any{"source": s})
	return nil
}

func (m *Module) handleDeleteSource(w http.ResponseWriter, r *http.Request) error {
	id := chi.URLParam(r, "id")
	s, ok, _ := m.sources.Get(id)
	if !ok {
		return api.ErrNotFound
	}
	if old, err := m.apps.List(); err == nil {
		for _, o := range old {
			if o.App.Source == id {
				_ = m.apps.Delete(o.Key)
			}
		}
	}
	if err := m.sources.Delete(id); err != nil {
		return err
	}
	m.c.Audit(r, "catalog.source_remove", s.URL, nil)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
