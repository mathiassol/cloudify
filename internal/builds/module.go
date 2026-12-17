package builds

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/compose"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/projectconf"
	"github.com/mathiassol/cloudify/internal/store"
)

// Pinned build tools (released at least two weeks before they were pinned).
const (
	BuildKitImage   = "docker.io/moby/buildkit:v0.26.3"
	RailpackVersion = "v0.43.1"
	RailpackFront   = "ghcr.io/railwayapp/railpack-frontend:" + RailpackVersion
	// BuildTimeout stops a build that hangs.
	BuildTimeout = 45 * time.Minute
	// KeepImages is how many successful deploys keep their images (for
	// rollbacks).
	KeepImages = 5
)

// Module implements core.Module.
type Module struct {
	c        *core.Core
	log      *slog.Logger
	repos    store.Collection[Repo]
	deploys  store.Collection[Deploy]
	accounts store.Collection[Account]
	httpc    *http.Client // calls to Git hosts (guarded, see netguard.go)
	// allowLoopback lets tests reach httptest servers on 127.0.0.1.
	allowLoopback bool

	tokMu  sync.Mutex
	tokens map[string]cachedToken // GitHub installation tokens: account/installation
	// approveMu serializes approvals with this server's cancellations.
	approveMu sync.Mutex
	// commentMu: one comment update at a time per repo and pull request.
	commentMu  sync.Mutex
	commentFor map[string]*sync.Mutex
	// deliveries are recent webhook delivery ids (replays are ignored).
	deliveryMu sync.Mutex
	deliveries map[string]time.Time

	pm      *pods.Module
	compose *compose.Module
	cluster *cluster.Module
	nodes   *nodes.Module
	edge    *edge.Module
	config  *projectconf.Module
	users   interface {
		PrincipalForUser(id string) (*authz.Principal, bool)
	}
	dir string

	kick    chan struct{}
	mu      sync.Mutex
	cancels map[string]context.CancelFunc // deploy id -> cancel of the running build
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// New returns the module.
func New() *Module {
	m := &Module{kick: make(chan struct{}, 1), cancels: map[string]context.CancelFunc{}, tokens: map[string]cachedToken{},
		commentFor: map[string]*sync.Mutex{}, deliveries: map[string]time.Time{}}
	m.httpc = m.newHostClient()
	return m
}

func (m *Module) Name() string { return "builds" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "builds")
	m.repos = store.NewCollection[Repo](c.Store, "repos")
	m.deploys = store.NewCollection[Deploy](c.Store, "repo_deploys")
	m.accounts = store.NewCollection[Account](c.Store, "git_accounts")
	m.dir = c.Cfg.DataPath("builds")
	m.pm, _ = c.Module("pods").(*pods.Module)
	m.compose, _ = c.Module("compose").(*compose.Module)
	m.cluster, _ = c.Module("cluster").(*cluster.Module)
	m.nodes, _ = c.Module("nodes").(*nodes.Module)
	m.edge, _ = c.Module("edge").(*edge.Module)
	m.config, _ = c.Module("projectconf").(*projectconf.Module)
	if u, ok := c.Module("auth").(interface {
		PrincipalForUser(id string) (*authz.Principal, bool)
	}); ok {
		m.users = u
	}
	if m.pm != nil {
		m.pm.LocalImages = m
	}
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	_ = os.MkdirAll(filepath.Join(m.dir, "logs"), 0o755)
	// Builds cut off by a restart failed.
	if all, err := m.deploys.List(); err == nil {
		for _, d := range all {
			if d.Node == m.c.NodeID && !d.Done() && d.State != StateQueued && d.State != StateAwaiting {
				m.finish(d, StateFailed, "interrupted: the server restarted during the build")
			}
		}
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		lastSweep := time.Now().Add(-50 * time.Minute) // first sweep ten minutes after start
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-m.kick:
			}
			m.work(ctx)
			if time.Since(lastSweep) > time.Hour {
				lastSweep = time.Now()
				m.sweep(ctx)
			}
		}
	}()
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	m.mu.Lock()
	for _, c := range m.cancels {
		c()
	}
	m.mu.Unlock()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
	}
	return nil
}

// Kick wakes the build loop.
func (m *Module) Kick() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// work runs the oldest queued deploy for this server (one at a time).
func (m *Module) work(ctx context.Context) {
	all, err := m.deploys.List()
	if err != nil {
		return
	}
	var next *Deploy
	for i, d := range all {
		if d.Node == m.c.NodeID && d.State == StateQueued && (next == nil || d.CreatedAt.Before(next.CreatedAt)) {
			next = &all[i]
		}
	}
	if next == nil {
		return
	}
	d := *next
	bctx, cancel := context.WithTimeout(ctx, BuildTimeout)
	m.mu.Lock()
	m.cancels[d.ID] = cancel
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		delete(m.cancels, d.ID)
		m.mu.Unlock()
	}()
	if err := m.run(bctx, &d); err != nil {
		state := StateFailed
		msg := err.Error()
		if cur, ok, _ := m.deploys.Get(d.ID); ok && cur.State == StateCancelled {
			state, msg = StateCancelled, "cancelled"
		} else if bctx.Err() == context.DeadlineExceeded {
			msg = fmt.Sprintf("the build took longer than %s and was stopped", BuildTimeout)
		}
		m.logf(d.ID, "\n✗ %s\n", msg)
		m.finish(d, state, msg)
		m.notifyFailure(d, msg)
		if cur, ok, _ := m.deploys.Get(d.ID); ok && cur.Commit != "" {
			if repo, ok, _ := m.repos.Get(d.Repo); ok {
				go m.reportStatus(repo, cur, "failure", truncate(msg, 130))
			}
		}
	}
}

// logPath is where a deploy's log lives (on the building server).
func (m *Module) logPath(id string) string { return filepath.Join(m.dir, "logs", id+".log") }

// logf appends a line to a deploy's log.
func (m *Module) logf(id, format string, a ...any) {
	f, err := os.OpenFile(m.logPath(id), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, format, a...)
}

func (m *Module) step(d *Deploy, state, step string) {
	d.State, d.Step = state, step
	_, _ = m.deploys.PatchLive(d.ID, map[string]any{"state": state, "step": step})
	m.logf(d.ID, "\n▸ %s\n", step)
}

// finish records a deploy's end and the repo's summary.
func (m *Module) finish(d Deploy, state, msg string) {
	f := map[string]any{"state": state, "step": "", "finishedAt": time.Now().UTC()}
	if msg != "" {
		f["error"] = msg
	}
	_, _ = m.deploys.PatchLive(d.ID, f)
	_, _ = m.repos.PatchLive(d.Repo, map[string]any{"last": Summary{ID: d.ID, State: state, Commit: d.Commit, At: time.Now().UTC()}})
}

// run clones, builds and deploys one commit.
func (m *Module) run(ctx context.Context, d *Deploy) error {
	repo, ok, _ := m.repos.Get(d.Repo)
	if !ok {
		return fmt.Errorf("the repository was removed")
	}
	jobs, ok := m.pm.JobRuntime()
	if !ok && repo.Kind != KindConfig {
		return fmt.Errorf("this server cannot build images (no container runtime)")
	}
	work := filepath.Join(m.dir, "work", d.ID)
	_ = os.RemoveAll(work)
	defer os.RemoveAll(work)
	src := filepath.Join(work, "src")
	_, _ = m.deploys.PatchLive(d.ID, map[string]any{"startedAt": time.Now().UTC()})
	if d.RollbackOf != "" {
		return m.rollback(ctx, d, repo)
	}

	// 1. Clone.
	what := branchNote(d.Branch)
	if d.Ref != "" {
		what = " (" + d.Ref + " at " + short(d.Commit) + ", from " + d.Fork + ")"
	}
	m.step(d, StateCloning, "Cloning "+repo.URL+what)
	opts := cloneOpts{URL: repo.URL, Branch: d.Branch, Auth: repo.Auth, Username: repo.Username, HostKey: repo.HostKey, Ref: d.Ref, Commit: d.Commit}
	if repo.Sealed != "" {
		b, err := m.c.Keys.Open(repo.Sealed, []byte("repo:"+repo.ID))
		if err != nil {
			return fmt.Errorf("could not open the stored credentials: %w", err)
		}
		opts.Secret = string(b)
	}
	if repo.Auth == AuthAccount {
		user, pass, err := m.cloneLogin(ctx, repo)
		if err != nil {
			return fmt.Errorf("the account cannot clone this repository: %w", err)
		}
		opts.Auth, opts.Username, opts.Secret = AuthToken, user, pass
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	commit, hostKey, err := clone(cctx, src, opts)
	cancel()
	if err != nil {
		return err
	}
	if repo.Auth == AuthSSH && repo.HostKey == "" && hostKey != "" {
		_, _ = m.repos.PatchLive(repo.ID, map[string]any{"hostKey": hostKey})
	}
	d.Commit, d.Message, d.Author = commit.Hash, commit.Message, commit.Author
	if d.Branch == "" {
		d.Branch = commit.Branch
	}
	_, _ = m.deploys.PatchLive(d.ID, map[string]any{"commit": d.Commit, "message": d.Message, "author": d.Author, "branch": d.Branch})
	m.logf(d.ID, "%s %s (%s)\n", short(commit.Hash), commit.Message, commit.Author)
	go m.reportStatus(repo, *d, "pending", "Cloudify is building and deploying")

	if repo.Kind == KindConfig {
		return m.applyConfig(ctx, d, repo, src)
	}

	// 2. What to build.
	kind, file, err := detect(src, repo)
	if err != nil {
		return err
	}
	d.Kind = kind
	_, _ = m.deploys.PatchLive(d.ID, map[string]any{"kind": kind})
	m.logf(d.ID, "Build: %s%s\n", kind, map[bool]string{true: " (" + file + ")", false: ""}[file != ""])

	// 3. Build.
	m.step(d, StateBuilding, "Building")
	images := map[string]string{}
	var source *compose.Source
	switch kind {
	case KindDockerfile, KindRailpack:
		ref := imageRef(repo.ID, "app", d.ID)
		if err := m.build(ctx, jobs, d, buildSpec{kind: kind, src: src, context: repo.Context, dockerfile: file, args: repo.BuildArgs, ref: ref}); err != nil {
			return err
		}
		images["app"] = ref
	case KindCompose:
		cs, builds, err := loadCompose(ctx, src, file, repo)
		if err != nil {
			return err
		}
		for _, svc := range sortedKeys(builds) {
			b := builds[svc]
			ref := imageRef(repo.ID, svc, d.ID)
			m.logf(d.ID, "\n▸ Building service %s\n", svc)
			b.ref = ref
			if err := m.build(ctx, jobs, d, b); err != nil {
				return fmt.Errorf("service %s: %w", svc, err)
			}
			images[svc] = ref
		}
		cs.Images = images
		source = &cs
		if b, err := json.Marshal(cs); err == nil {
			if sealed, err := m.c.Keys.Seal(b, []byte("deploy-src:"+d.ID)); err == nil {
				_, _ = m.deploys.PatchLive(d.ID, map[string]any{"source": sealed})
			}
		}
	}
	d.Images = images
	_, _ = m.deploys.PatchLive(d.ID, map[string]any{"images": images})

	// 4. Deploy.
	m.step(d, StateDeploying, "Deploying")
	if err := m.rollout(ctx, d, repo, source); err != nil {
		return err
	}
	// 5. Copy the images to the other servers and drop old ones (background).
	go m.distribute(repo.ID, d.ID, images)
	return nil
}

func branchNote(b string) string {
	if b == "" {
		return ""
	}
	return " (" + b + ")"
}

func short(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}

// imageRef names a built image: cloudify.local/<repo>/<service>:<deploy>.
func imageRef(repo, svc, deploy string) string {
	return rt.LocalImagePrefix + repo + "/" + strings.ToLower(svc) + ":" + deploy
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// detect decides how to build: the repo's choice, or (auto) a Dockerfile,
// then a compose file, then Railpack.
func detect(src string, r Repo) (kind, file string, err error) {
	exists := func(rel string) bool {
		st, err := os.Stat(filepath.Join(src, filepath.FromSlash(rel)))
		return err == nil && !st.IsDir()
	}
	ctxDir := r.Context
	dockerfile := r.Path
	if dockerfile == "" {
		dockerfile = filepath.ToSlash(filepath.Join(ctxDir, "Dockerfile"))
	}
	composeFile := r.Path
	if composeFile == "" {
		for _, c := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
			if exists(filepath.ToSlash(filepath.Join(ctxDir, c))) {
				composeFile = filepath.ToSlash(filepath.Join(ctxDir, c))
				break
			}
		}
	}
	switch r.Kind {
	case KindDockerfile:
		if !exists(dockerfile) {
			return "", "", fmt.Errorf("no Dockerfile at %s", dockerfile)
		}
		return KindDockerfile, dockerfile, nil
	case KindCompose:
		if composeFile == "" || !exists(composeFile) {
			return "", "", fmt.Errorf("no compose file found (set the path)")
		}
		return KindCompose, composeFile, nil
	case KindRailpack:
		return KindRailpack, "", nil
	}
	if r.Path == "" || strings.Contains(strings.ToLower(r.Path), "dockerfile") {
		if exists(dockerfile) {
			return KindDockerfile, dockerfile, nil
		}
	}
	if composeFile != "" && exists(composeFile) {
		return KindCompose, composeFile, nil
	}
	return KindRailpack, "", nil
}

// walkFiles collects small text files below dir (relative to dir) for compose:
// env files, configs and folders mounted into services.
func walkFiles(dir string) map[string]string {
	out := map[string]string{}
	total := 0
	skip := map[string]bool{".git": true, "node_modules": true, "vendor": true, ".venv": true, "target": true, "dist": true, "build": true, "__pycache__": true}
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if e.IsDir() {
			if skip[e.Name()] && p != dir {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 || total+int(info.Size()) > 1<<20 {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil || strings.ContainsRune(string(b), 0) {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)
		total += len(b)
		return nil
	})
	return out
}

// newDeploy queues a deploy of a repo.
func (m *Module) newDeploy(repo Repo, branch, trigger, by string) (Deploy, error) {
	if branch == "" {
		branch = repo.Branch
	}
	d := Deploy{ID: ids.New(), Repo: repo.ID, Node: repo.Node, Branch: branch, Trigger: trigger, By: by, State: StateQueued, CreatedAt: time.Now().UTC()}
	if err := m.deploys.Put(d.ID, d); err != nil {
		return d, err
	}
	_, _ = m.repos.PatchLive(repo.ID, map[string]any{"last": Summary{ID: d.ID, State: StateQueued, At: d.CreatedAt}})
	if repo.Node == m.c.NodeID {
		m.Kick()
	}
	return d, nil
}

func (m *Module) notifyFailure(d Deploy, msg string) {
	m.c.RaiseAlert(core.Alert{Kind: "deploy.failed", Severity: core.SeverityWarning, Key: "deploy:" + d.Repo, Resource: "pod:" + d.Repo,
		Title: "Deploy of " + d.Repo + " failed", Message: msg, Link: "/repos/" + d.Repo})
}

// cctx is a background context for cleanups.
func (m *Module) cctx() context.Context { return context.Background() }

// rollback runs an earlier deploy's images again (no clone, no build).
func (m *Module) rollback(ctx context.Context, d *Deploy, repo Repo) error {
	m.step(d, StateDeploying, "Rolling back to "+short(d.Commit)+" ("+d.RollbackOf+")")
	for _, ref := range d.Images {
		if err := m.Fetch(ctx, ref); err != nil {
			return fmt.Errorf("the image %s is gone (only the last %d good deploys keep theirs); deploy that commit again instead", ref, KeepImages)
		}
	}
	var source *compose.Source
	if d.Source != "" {
		b, err := m.c.Keys.Open(d.Source, []byte("deploy-src:"+d.RollbackOf))
		if err != nil {
			return fmt.Errorf("could not open the earlier compose file: %w", err)
		}
		var cs compose.Source
		if err := json.Unmarshal(b, &cs); err != nil {
			return err
		}
		source = &cs
	}
	if err := m.rollout(ctx, d, repo, source); err != nil {
		return err
	}
	go m.gc(context.Background(), repo.ID)
	return nil
}
