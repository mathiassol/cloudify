// Package updater keeps a cluster on the right Cloudify version: it checks for
// signed releases, rolls updates through the nodes one at a time, health-checks
// every switch (probation) and rolls back automatically when a new version is
// clearly broken. Previous versions stay installed for instant downgrades.
package updater

import (
	"context"
	"errors"
	"log/slog"
	"math/rand"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
	"github.com/mathiassol/cloudify/internal/update"
	"github.com/mathiassol/cloudify/internal/version"
)

// ActManage allows starting updates and rollbacks.
const ActManage = "system.update"

// Collections.
const (
	colPlans    = "update_plans"
	colProgress = "update_progress"
	colHistory  = "update_history"
	colNodeInfo = "update_nodes"
)

// Plan is a cluster-wide rolling update (replicated).
type Plan struct {
	ID        string    `json:"id"`
	Target    string    `json:"target,omitempty"` // version, or "" for rollback-to-previous
	Rollback  bool      `json:"rollback,omitempty"`
	Order     []string  `json:"order"` // node ids, updated one at a time
	Status    string    `json:"status"`
	CreatedBy string    `json:"createdBy,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	Message   string    `json:"message,omitempty"`
	Downtime  Downtime  `json:"downtime"`
}

// Plan statuses.
const (
	PlanRunning   = "running"
	PlanDone      = "done"
	PlanFailed    = "failed"
	PlanCancelled = "cancelled"
)

// Progress is one node's state within a plan (replicated, written by that node).
type Progress struct {
	ID        string    `json:"id"` // plan:node
	Plan      string    `json:"plan"`
	Node      string    `json:"node"`
	State     string    `json:"state"` // pending downloading ready switching probation done rolled-back failed skipped
	From      string    `json:"from,omitempty"`
	To        string    `json:"to,omitempty"`
	Message   string    `json:"message,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Progress states that end a node's participation.
func terminal(s string) bool {
	return s == "done" || s == "rolled-back" || s == "failed" || s == "skipped"
}

// NodeInfo is a node's version inventory (replicated, written by that node).
type NodeInfo struct {
	Node      string    `json:"node"`
	Version   string    `json:"version"`
	Previous  string    `json:"previous,omitempty"`
	Installed []string  `json:"installed"`
	Managed   bool      `json:"managed"` // binaries live in the versions layout
	Phase     string    `json:"phase,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// HistoryEntry records a finished update on a node.
type HistoryEntry struct {
	ID       string    `json:"id"`
	Node     string    `json:"node"`
	NodeName string    `json:"nodeName"`
	From     string    `json:"from"`
	To       string    `json:"to"`
	Result   string    `json:"result"` // success | rolled-back | failed
	Reason   string    `json:"reason,omitempty"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"`
	Plan     string    `json:"plan,omitempty"`
}

// Module implements core.Module.
type Module struct {
	c     *core.Core
	log   *slog.Logger
	nodes *nodes.Module
	pods  *pods.Module
	edge  *edge.Module

	plans    store.Collection[Plan]
	progress store.Collection[Progress]
	history  store.Collection[HistoryEntry]
	info     store.Collection[NodeInfo]

	Layout update.Layout
	Source update.Source
	// Systemd reports whether the node runs under systemd (restart/guard support).
	Systemd bool
	// Channel is stable or beta.
	Channel string
	// KeyRotation reports whether the cluster's master key was rotated and
	// describes a rotation in progress (set by the cluster module).
	KeyRotation func() (rotated bool, busy string)

	mu        sync.Mutex
	releases  []update.Release
	checkedAt time.Time
	checkErr  string
	busy      bool
	cancel    context.CancelFunc
}

// New returns the module.
func New() *Module { return &Module{Channel: "stable"} }

func (m *Module) Name() string { return "updater" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "updater")
	m.nodes, _ = c.Module("nodes").(*nodes.Module)
	m.pods, _ = c.Module("pods").(*pods.Module)
	m.edge, _ = c.Module("edge").(*edge.Module)
	if m.nodes == nil {
		return errors.New("updater: nodes module required")
	}
	m.plans = store.NewCollection[Plan](c.Store, colPlans)
	m.progress = store.NewCollection[Progress](c.Store, colProgress)
	m.history = store.NewCollection[HistoryEntry](c.Store, colHistory)
	m.info = store.NewCollection[NodeInfo](c.Store, colNodeInfo)
	if m.Layout.Root == "" {
		m.Layout = update.NewLayout(c.Cfg.DataDir)
	}
	if m.Source == nil {
		if c.Cfg.UpdateURL != "" {
			m.Source = &update.StaticSource{Base: c.Cfg.UpdateURL, ExtraKeys: c.Cfg.UpdateKeys}
		} else {
			m.Source = &update.GitHubSource{Repo: update.DefaultRepo, ExtraKeys: c.Cfg.UpdateKeys}
		}
	}
	if s := c.Cfg.UpdateProbationSeconds; s > 0 {
		ProbationTimeout = time.Duration(s) * time.Second
		GuardDelay = ProbationTimeout + time.Minute
	}
	if c.Cfg.UpdateChannel != "" {
		m.Channel = c.Cfg.UpdateChannel
	}
	_, err := os.Stat("/run/systemd/system")
	m.Systemd = err == nil && !c.Cfg.Dev
	return nil
}

func (m *Module) Grants() []authz.Def {
	return []authz.Def{{Action: ActManage, Group: "Cluster", Label: "Update Cloudify", Description: "Install updates, roll back or switch Cloudify versions"}}
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	m.adopt()
	m.resumeJournal(ctx)
	m.publishInfo()
	go m.checkLoop(ctx)
	go m.planLoop(ctx)
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	return nil
}

// managed reports whether this node can switch versions on disk.
func (m *Module) managed() bool {
	return m.Layout.Current() != "" && m.Layout.Current() == update.Normalize(version.Version)
}

// adopt moves an installer-placed binary into the versions layout.
func (m *Module) adopt() {
	if m.c.Cfg.Dev || version.Version == "dev" || !m.Systemd {
		return
	}
	if _, err := update.ParseVersion(version.Version); err != nil {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if err := m.Layout.Adopt(version.Version, exe); err != nil {
		m.log.Warn("could not adopt binary into versions layout; updates disabled", "err", err)
	}
}

// publishInfo writes this node's version inventory.
func (m *Module) publishInfo() {
	j := m.Layout.LoadJournal()
	ni := NodeInfo{Node: m.c.NodeID, Version: update.Normalize(version.Version), Installed: m.Layout.Installed(), Managed: m.managed(), UpdatedAt: time.Now().UTC()}
	if ni.Installed == nil {
		ni.Installed = []string{}
	}
	if j != nil {
		ni.Phase = j.Phase
		if j.Phase == update.PhaseCommitted && j.To == ni.Version {
			ni.Previous = j.From
		}
	}
	if ni.Previous == "" {
		for _, v := range ni.Installed {
			if update.Compare(v, ni.Version) < 0 {
				ni.Previous = v
				break
			}
		}
	}
	_ = m.info.Put(m.c.NodeID, ni)
}

// ---- release checks ----

func (m *Module) checkLoop(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Duration(30+rand.Intn(60)) * time.Second):
	}
	for {
		_, _ = m.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(6*time.Hour + time.Duration(rand.Intn(1800))*time.Second):
		}
	}
}

// Check refreshes the release list.
func (m *Module) Check(ctx context.Context) ([]update.Release, error) {
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	rs, err := m.Source.Releases(cctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checkedAt = time.Now()
	if err != nil {
		m.checkErr = err.Error()
		m.log.Warn("release check failed", "err", err)
		return m.releases, err
	}
	m.checkErr = ""
	var filtered []update.Release
	for _, r := range rs {
		if r.Prerelease && m.Channel != "beta" {
			continue
		}
		filtered = append(filtered, r)
	}
	m.releases = filtered
	return filtered, nil
}

// Releases returns the cached release list. Before the first check it starts
// one in the background instead of blocking the request.
func (m *Module) Releases(ctx context.Context) []update.Release {
	m.mu.Lock()
	rs, at := m.releases, m.checkedAt
	m.mu.Unlock()
	if at.IsZero() {
		go func() { _, _ = m.Check(context.Background()) }()
	}
	return rs
}

// releasesNow returns releases for an explicit action (update, install a
// version): the list is refreshed first unless it was checked moments ago, so
// "update" right after a release is published finds it.
func (m *Module) releasesNow(ctx context.Context) []update.Release {
	m.mu.Lock()
	rs, at := m.releases, m.checkedAt
	m.mu.Unlock()
	if at.IsZero() || len(rs) == 0 || time.Since(at) > 2*time.Minute {
		rs, _ = m.Check(ctx)
	}
	return rs
}

func (m *Module) release(ctx context.Context, v string) (update.Release, bool) {
	for _, r := range m.releasesNow(ctx) {
		if r.Manifest.Version == update.Normalize(v) {
			return r, true
		}
	}
	// Not in the list (it may be cut short): ask for that version directly.
	if one, ok := m.Source.(interface {
		Release(context.Context, string) (*update.Release, error)
	}); ok && v != "" {
		if r, err := one.Release(ctx, v); err == nil {
			return *r, true
		}
	}
	return update.Release{}, false
}

// nodeInfos returns version inventories keyed by node.
func (m *Module) nodeInfos() map[string]NodeInfo {
	l, _ := m.info.List()
	out := map[string]NodeInfo{}
	for _, i := range l {
		out[i.Node] = i
	}
	return out
}

// onlineNodes lists online nodes ordered for rolling updates: nodes running
// the fewest pods first, so the riskiest node is updated after the others
// proved the release healthy.
func (m *Module) onlineNodes() []nodes.Node {
	var out []nodes.Node
	for _, n := range m.nodes.List() {
		if m.nodes.IsOnline(n.ID) {
			out = append(out, n)
		}
	}
	podCount := map[string]int{}
	if m.pods != nil {
		for _, p := range m.pods.List() {
			podCount[p.Node]++
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return podCount[out[i].ID] < podCount[out[j].ID] })
	return out
}
