package pods

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/store"
)

// Quota caps what a user creates ("user:<id>") or what a project holds
// ("project:<id>"). Zero means no cap. Copies count: a pod with three
// copies uses three times its CPU and memory.
type Quota struct {
	ID        string    `json:"id"`
	Pods      int       `json:"pods,omitempty"`
	CPU       float64   `json:"cpu,omitempty"`
	MemoryMB  int       `json:"memoryMB,omitempty"`
	DiskGB    int       `json:"diskGB,omitempty"` // summed disk budgets
	UpdatedAt time.Time `json:"updatedAt"`
}

// Usage is what a set of pods uses against a quota.
type Usage struct {
	Pods     int     `json:"pods"`
	CPU      float64 `json:"cpu"`
	MemoryMB int     `json:"memoryMB"`
	DiskGB   int     `json:"diskGB"`
}

func (m *Module) quotas() store.Collection[Quota] {
	return store.NewCollection[Quota](m.c.Store, "quotas")
}

func copiesOf(p Pod) int {
	if p.Replicas > 1 {
		return p.Replicas
	}
	return 1
}

// usage adds up pods (copies are counted through their original).
func usage(l []Pod) Usage {
	var u Usage
	for _, p := range l {
		if p.ReplicaOf != "" {
			continue
		}
		n := copiesOf(p)
		u.Pods += n
		u.CPU += p.CPU * float64(n)
		u.MemoryMB += p.MemoryMB * n
		u.DiskGB += p.DiskGB * n
	}
	return u
}

func (m *Module) usageOf(id string, except string) Usage {
	kind, key, _ := strings.Cut(id, ":")
	var l []Pod
	for _, p := range m.List() {
		if p.Name == except {
			continue
		}
		if (kind == "user" && p.CreatedBy == key) || (kind == "project" && p.Project == key) {
			l = append(l, p)
		}
	}
	return usage(l)
}

// checkQuotas refuses a create or update that takes a user or project past
// its quota. old is the pod before an update (nil for a create); a change
// that does not add usage always passes.
func (m *Module) checkQuotas(next Pod, old *Pod) error {
	var ids []string
	if next.CreatedBy != "" {
		ids = append(ids, "user:"+next.CreatedBy)
	}
	if next.Project != "" {
		ids = append(ids, "project:"+next.Project)
	}
	add := usage([]Pod{next})
	if old != nil {
		prev := usage([]Pod{*old})
		if add.Pods <= prev.Pods && add.CPU <= prev.CPU && add.MemoryMB <= prev.MemoryMB && add.DiskGB <= prev.DiskGB &&
			(old.Project == next.Project) {
			return nil
		}
	}
	for _, id := range ids {
		q, ok, _ := m.quotas().Get(id)
		if !ok {
			continue
		}
		who := "your"
		if strings.HasPrefix(id, "project:") {
			who = "project " + next.Project + "'s"
		}
		if q.CPU > 0 && next.CPU <= 0 {
			return api.E(http.StatusForbidden, "quota", "%s quota caps CPU: give the pod a CPU limit", who)
		}
		if q.MemoryMB > 0 && next.MemoryMB <= 0 {
			return api.E(http.StatusForbidden, "quota", "%s quota caps memory: give the pod a memory limit", who)
		}
		if q.DiskGB > 0 && next.DiskGB <= 0 && len(next.Volumes) > 0 {
			return api.E(http.StatusForbidden, "quota", "%s quota caps disk: give the pod a disk budget", who)
		}
		u := m.usageOf(id, next.Name)
		u.Pods += add.Pods
		u.CPU += add.CPU
		u.MemoryMB += add.MemoryMB
		u.DiskGB += add.DiskGB
		switch {
		case q.Pods > 0 && u.Pods > q.Pods:
			return api.E(http.StatusForbidden, "quota", "%s quota allows %d pods (copies count); this would make %d", who, q.Pods, u.Pods)
		case q.CPU > 0 && u.CPU > q.CPU+1e-9:
			return api.E(http.StatusForbidden, "quota", "%s quota allows %g CPU cores; this would make %g", who, q.CPU, u.CPU)
		case q.MemoryMB > 0 && u.MemoryMB > q.MemoryMB:
			return api.E(http.StatusForbidden, "quota", "%s quota allows %d MB of memory; this would make %d", who, q.MemoryMB, u.MemoryMB)
		case q.DiskGB > 0 && u.DiskGB > q.DiskGB:
			return api.E(http.StatusForbidden, "quota", "%s quota allows %d GB of disk; this would make %d", who, q.DiskGB, u.DiskGB)
		}
	}
	return nil
}

// ---- API ----

func (m *Module) quotaRoutes(r chi.Router) {
	r.Route("/quotas", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleQuotas))
		r.With(authz.Require("settings.manage", authz.Any)).Put("/{id}", api.Handler(m.handlePutQuota))
		r.With(authz.Require("settings.manage", authz.Any)).Delete("/{id}", api.Handler(m.handleDeleteQuota))
	})
}

type quotaView struct {
	Quota
	Used Usage `json:"used"`
}

func (m *Module) handleQuotas(w http.ResponseWriter, r *http.Request) error {
	pr := authz.From(r.Context())
	all := pr.Can("settings.manage", "*") || pr.Owner
	l, _ := m.quotas().List()
	out := []quotaView{}
	for _, q := range l {
		// Everyone sees their own quota and the quotas of projects they see.
		if !all && q.ID != "user:"+pr.UserID && !(strings.HasPrefix(q.ID, "project:") && len(m.visiblePods(r, strings.TrimPrefix(q.ID, "project:"))) > 0) {
			continue
		}
		out = append(out, quotaView{Quota: q, Used: m.usageOf(q.ID, "")})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	api.OK(w, map[string]any{"quotas": out})
	return nil
}

func (m *Module) handlePutQuota(w http.ResponseWriter, r *http.Request) error {
	id := chi.URLParam(r, "id")
	kind, key, ok := strings.Cut(id, ":")
	if !ok || (kind != "user" && kind != "project") || key == "" {
		return api.BadRequest("quota id is user:<id> or project:<id>")
	}
	var in Quota
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if in.Pods < 0 || in.CPU < 0 || in.MemoryMB < 0 || in.DiskGB < 0 {
		return api.BadRequest("quota values cannot be negative")
	}
	in.ID, in.UpdatedAt = id, time.Now().UTC()
	if in.Pods == 0 && in.CPU == 0 && in.MemoryMB == 0 && in.DiskGB == 0 {
		_ = m.quotas().Delete(id)
		api.OK(w, map[string]any{"quota": nil})
		return nil
	}
	if err := m.quotas().Put(id, in); err != nil {
		return err
	}
	m.c.Audit(r, "quota.set", id, map[string]any{"pods": in.Pods, "cpu": in.CPU, "memoryMB": in.MemoryMB, "diskGB": in.DiskGB})
	api.OK(w, map[string]any{"quota": quotaView{Quota: in, Used: m.usageOf(id, "")}})
	return nil
}

func (m *Module) handleDeleteQuota(w http.ResponseWriter, r *http.Request) error {
	id := chi.URLParam(r, "id")
	if err := m.quotas().Delete(id); err != nil {
		return err
	}
	m.c.Audit(r, "quota.delete", id, nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// QuotaSummary describes a quota for messages.
func QuotaSummary(q Quota) string {
	var parts []string
	if q.Pods > 0 {
		parts = append(parts, fmt.Sprintf("%d pods", q.Pods))
	}
	if q.CPU > 0 {
		parts = append(parts, fmt.Sprintf("%g CPU", q.CPU))
	}
	if q.MemoryMB > 0 {
		parts = append(parts, fmt.Sprintf("%d MB memory", q.MemoryMB))
	}
	if q.DiskGB > 0 {
		parts = append(parts, fmt.Sprintf("%d GB disk", q.DiskGB))
	}
	return strings.Join(parts, ", ")
}
