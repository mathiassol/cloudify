package updater

import (
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/update"
	"github.com/mathiassol/cloudify/internal/version"
)

// ReleaseView is a release as shown to users.
type ReleaseView struct {
	Version        string        `json:"version"`
	PublishedAt    time.Time     `json:"publishedAt"`
	Priority       string        `json:"priority"`
	Security       bool          `json:"security"`
	Summary        string        `json:"summary"`
	Notes          string        `json:"notes,omitempty"`
	MinUpgradeFrom string        `json:"minUpgradeFrom,omitempty"`
	Impact         update.Impact `json:"impact"`
	PageURL        string        `json:"pageUrl,omitempty"`
	Prerelease     bool          `json:"prerelease,omitempty"`
	InstalledOn    []string      `json:"installedOn"`
	Downtime       Downtime      `json:"downtime"`
}

// NodeView is a node's version state.
type NodeView struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Online    bool     `json:"online"`
	Version   string   `json:"version"`
	Previous  string   `json:"previous,omitempty"`
	Installed []string `json:"installed"`
	Managed   bool     `json:"managed"`
	Phase     string   `json:"phase,omitempty"`
}

// PlanView adds per-node progress.
type PlanView struct {
	Plan
	Progress []Progress `json:"progress"`
}

func (m *Module) Routes(r chi.Router) {
	r.Route("/system", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/version", api.Handler(func(w http.ResponseWriter, r *http.Request) error {
			api.OK(w, map[string]any{"version": update.Normalize(version.Version), "commit": version.Commit, "node": m.c.NodeID})
			return nil
		}))
		r.Get("/update", api.Handler(m.handleOverview))
		r.Get("/releases", api.Handler(m.handleReleases))
		r.With(authz.Require(ActManage, authz.Any)).Post("/check", api.Handler(m.handleCheck))
		r.With(authz.Require(ActManage, authz.Any)).Post("/update", api.Handler(m.handleUpdate))
		r.With(authz.Require(ActManage, authz.Any)).Post("/rollback", api.Handler(m.handleRollback))
		r.With(authz.Require(ActManage, authz.Any)).Post("/update/cancel", api.Handler(m.handleCancel))
	})
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		api.OK(w, map[string]any{"ok": true, "version": update.Normalize(version.Version)})
	})
}

func (m *Module) nodeViews() []NodeView {
	infos := m.nodeInfos()
	out := []NodeView{}
	for _, n := range m.nodes.List() {
		i := infos[n.ID]
		v := NodeView{ID: n.ID, Name: n.Name, Online: m.nodes.IsOnline(n.ID), Version: i.Version, Previous: i.Previous,
			Installed: i.Installed, Managed: i.Managed, Phase: i.Phase}
		if v.Version == "" {
			v.Version = update.Normalize(n.Version)
		}
		if v.Installed == nil {
			v.Installed = []string{}
		}
		out = append(out, v)
	}
	return out
}

func (m *Module) view(r update.Release, nodes []NodeView) ReleaseView {
	man := r.Manifest
	v := ReleaseView{Version: man.Version, PublishedAt: man.PublishedAt, Priority: man.Priority, Security: man.Security, Summary: man.Summary,
		Notes: man.Notes, MinUpgradeFrom: man.MinUpgradeFrom, Impact: man.Impact, PageURL: r.PageURL, Prerelease: r.Prerelease,
		InstalledOn: []string{}, Downtime: m.Estimate(man)}
	for _, n := range nodes {
		for _, iv := range n.Installed {
			if iv == man.Version {
				v.InstalledOn = append(v.InstalledOn, n.ID)
			}
		}
	}
	return v
}

func (m *Module) planView(p *Plan) *PlanView {
	if p == nil {
		return nil
	}
	pv := &PlanView{Plan: *p, Progress: []Progress{}}
	for _, id := range p.Order {
		pr := m.prog(p.ID, id)
		if pr.Node == "" {
			pr = Progress{Node: id, State: "pending"}
		}
		pv.Progress = append(pv.Progress, pr)
	}
	return pv
}

func (m *Module) handleOverview(w http.ResponseWriter, r *http.Request) error {
	nodes := m.nodeViews()
	rels := m.Releases(r.Context())
	oldest := ""
	for _, n := range nodes {
		if _, err := update.ParseVersion(n.Version); err != nil || !n.Online || !n.Managed {
			continue
		}
		if oldest == "" || update.Compare(n.Version, oldest) < 0 {
			oldest = n.Version
		}
	}
	var available []ReleaseView
	var latest *ReleaseView
	for _, rel := range rels {
		rv := m.view(rel, nodes)
		if latest == nil {
			latest = &rv
		}
		if oldest != "" && update.Compare(rel.Manifest.Version, oldest) > 0 {
			available = append(available, rv)
		}
	}
	if available == nil {
		available = []ReleaseView{}
	}
	// Highest urgency among pending releases decides the banner.
	urgency, security := "", false
	rank := map[string]int{update.PriorityLow: 1, update.PriorityNormal: 2, update.PriorityHigh: 3, update.PriorityCritical: 4}
	for _, a := range available {
		if rank[a.Priority] > rank[urgency] {
			urgency = a.Priority
		}
		security = security || a.Security
	}
	plans, _ := m.plans.List()
	sort.Slice(plans, func(i, j int) bool { return plans[i].CreatedAt.After(plans[j].CreatedAt) })
	var active, last *PlanView
	for i := range plans {
		if plans[i].Status == PlanRunning && active == nil {
			active = m.planView(&plans[i])
		} else if last == nil && plans[i].Status != PlanRunning {
			last = m.planView(&plans[i])
		}
	}
	hist, _ := m.history.List()
	sort.Slice(hist, func(i, j int) bool { return hist[i].Finished.After(hist[j].Finished) })
	if len(hist) > 25 {
		hist = hist[:25]
	}
	if hist == nil {
		hist = []HistoryEntry{}
	}
	m.mu.Lock()
	checkedAt, checkErr := m.checkedAt, m.checkErr
	m.mu.Unlock()
	api.OK(w, map[string]any{
		"current": update.Normalize(version.Version), "channel": m.Channel, "checkedAt": checkedAt, "checkError": checkErr,
		"latest": latest, "available": available, "updateAvailable": len(available) > 0,
		"urgency": urgency, "security": security, "nodes": nodes, "plan": active, "lastPlan": last, "history": hist,
		"rollbackEstimate": m.Estimate(nil),
	})
	return nil
}

func (m *Module) handleReleases(w http.ResponseWriter, r *http.Request) error {
	nodes := m.nodeViews()
	out := []ReleaseView{}
	for _, rel := range m.Releases(r.Context()) {
		out = append(out, m.view(rel, nodes))
	}
	api.OK(w, map[string]any{"releases": out})
	return nil
}

func (m *Module) handleCheck(w http.ResponseWriter, r *http.Request) error {
	if _, err := m.Check(r.Context()); err != nil {
		return api.E(http.StatusBadGateway, "check_failed", "could not reach the release server: %v", err)
	}
	return m.handleOverview(w, r)
}

func (m *Module) handleUpdate(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Version string   `json:"version"`
		Nodes   []string `json:"nodes"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if in.Version == "" {
		if rels := m.releasesNow(r.Context()); len(rels) > 0 {
			in.Version = rels[0].Manifest.Version
		} else {
			return api.BadRequest("no releases available")
		}
	}
	p, err := m.CreatePlan(r.Context(), in.Version, false, in.Nodes, authz.From(r.Context()).UserID)
	if err != nil {
		return api.BadRequest("%v", err)
	}
	api.JSON(w, http.StatusCreated, map[string]any{"plan": m.planView(p)})
	return nil
}

func (m *Module) handleRollback(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Nodes []string `json:"nodes"`
	}
	if err := api.Decode(r, &in); err != nil && r.ContentLength > 0 {
		return err
	}
	p, err := m.CreatePlan(r.Context(), "", true, in.Nodes, authz.From(r.Context()).UserID)
	if err != nil {
		return api.BadRequest("%v", err)
	}
	api.JSON(w, http.StatusCreated, map[string]any{"plan": m.planView(p)})
	return nil
}

func (m *Module) handleCancel(w http.ResponseWriter, r *http.Request) error {
	p := m.activePlan()
	if p == nil {
		return api.BadRequest("no update is running")
	}
	if err := m.plans.Patch(p.ID, map[string]any{"status": PlanCancelled, "message": "cancelled; servers that already updated stay on the new version"}); err != nil {
		return err
	}
	for _, id := range p.Order {
		if pr := m.prog(p.ID, id); pr.State == "pending" || pr.State == "ready" || pr.State == "downloading" {
			m.setProg(p.ID, id, map[string]any{"state": "skipped", "message": "cancelled"})
		}
	}
	api.OK(w, map[string]any{"ok": true})
	return nil
}
