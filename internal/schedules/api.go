package schedules

import (
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/pods"
)

// View is a task with when it runs next.
type View struct {
	Task
	Next        *time.Time `json:"next,omitempty"`
	ActionLabel string     `json:"actionLabel"`
}

func (m *Module) view(t Task) View {
	v := View{Task: t, ActionLabel: actions[t.Action]}
	if n := m.Next(t); !n.IsZero() {
		v.Next = &n
	}
	return v
}

func res(pod string) string { return "pod:" + pod }

// canWrite checks the grants a change to t needs: managing the pod, and for
// commands also a terminal in it (a command task runs as the pod's user).
func canWrite(pr *authz.Principal, t Task) bool {
	if !pr.Can(pods.ActManage, res(t.Pod)) {
		return false
	}
	if t.Action == ActionConsole || t.Warn != "" {
		return pr.Can(pods.ActConsole, res(t.Pod))
	}
	return t.Action != ActionCommand || pr.Can(pods.ActTerminal, res(t.Pod))
}

func (m *Module) Routes(r chi.Router) {
	r.Route("/schedules", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleList))
		r.Post("/", api.Handler(m.handleCreate))
		r.Get("/{id}", api.Handler(m.handleGet))
		r.Patch("/{id}", api.Handler(m.handleUpdate))
		r.Delete("/{id}", api.Handler(m.handleDelete))
		r.Post("/{id}/run", api.Handler(m.handleRun))
		r.Get("/{id}/runs", api.Handler(m.handleRuns))
	})
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) error {
	pr := authz.From(r.Context())
	pod := r.URL.Query().Get("pod")
	all, err := m.tasks.List()
	if err != nil {
		return err
	}
	out := []View{}
	for _, t := range all {
		if (pod != "" && t.Pod != pod) || !pr.Can(pods.ActView, res(t.Pod)) {
			continue
		}
		out = append(out, m.view(t))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pod != out[j].Pod {
			return out[i].Pod < out[j].Pod
		}
		return out[i].Name < out[j].Name
	})
	api.JSON(w, http.StatusOK, map[string]any{"schedules": out})
	return nil
}

func (m *Module) get(r *http.Request, write bool) (Task, error) {
	t, ok, err := m.tasks.Get(chi.URLParam(r, "id"))
	if err != nil {
		return Task{}, err
	}
	pr := authz.From(r.Context())
	if !ok || !pr.Can(pods.ActView, res(t.Pod)) {
		return Task{}, api.ErrNotFound
	}
	if write && !canWrite(pr, t) {
		return Task{}, api.ErrForbidden
	}
	return t, nil
}

func (m *Module) handleGet(w http.ResponseWriter, r *http.Request) error {
	t, err := m.get(r, false)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusOK, map[string]any{"schedule": m.view(t)})
	return nil
}

func (m *Module) handleCreate(w http.ResponseWriter, r *http.Request) error {
	var in Input
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	pr := authz.From(r.Context())
	now := m.now().UTC()
	t := Task{ID: ids.New(), Enabled: true, CreatedAt: now, CreatedBy: pr.UserID, UpdatedAt: now, UpdatedBy: pr.UserID}
	if err := m.apply(&t, in); err != nil {
		return err
	}
	if !canWrite(pr, t) {
		return api.ErrForbidden
	}
	if err := m.tasks.Put(t.ID, t); err != nil {
		return err
	}
	m.c.Audit(r, "schedule.create", t.Pod, map[string]any{"name": t.Name, "cron": t.Cron, "action": t.Action})
	api.JSON(w, http.StatusCreated, map[string]any{"schedule": m.view(t)})
	return nil
}

func (m *Module) handleUpdate(w http.ResponseWriter, r *http.Request) error {
	t, err := m.get(r, true)
	if err != nil {
		return err
	}
	var in Input
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if in.Pod != nil && *in.Pod != t.Pod {
		return api.BadRequest("a task cannot move to another pod; create a new one")
	}
	if err := m.apply(&t, in); err != nil {
		return err
	}
	pr := authz.From(r.Context())
	if !canWrite(pr, t) {
		return api.ErrForbidden
	}
	t.UpdatedAt, t.UpdatedBy = m.now().UTC(), pr.UserID
	if err := m.tasks.Put(t.ID, t); err != nil {
		return err
	}
	m.c.Audit(r, "schedule.update", t.Pod, map[string]any{"name": t.Name, "cron": t.Cron, "action": t.Action, "enabled": t.Enabled})
	api.JSON(w, http.StatusOK, map[string]any{"schedule": m.view(t)})
	return nil
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) error {
	t, err := m.get(r, true)
	if err != nil {
		return err
	}
	if err := m.tasks.Delete(t.ID); err != nil {
		return err
	}
	m.c.Audit(r, "schedule.delete", t.Pod, map[string]any{"name": t.Name})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// forward sends the request to the server that runs the task's pod. It
// reports true when the request was handled there.
func (m *Module) forward(w http.ResponseWriter, r *http.Request, t Task) (bool, error) {
	p, ok := m.pods.Get(t.Pod)
	if !ok {
		return false, api.ErrNotFound
	}
	if p.Node == m.c.NodeID {
		return false, nil
	}
	if m.pm == nil || m.pm.Forwarder == nil {
		return false, api.E(http.StatusServiceUnavailable, "node_unreachable", "the pod runs on a server that is not reachable")
	}
	m.pm.Forwarder.Forward(w, r, p.Node)
	return true, nil
}

func (m *Module) handleRun(w http.ResponseWriter, r *http.Request) error {
	t, err := m.get(r, true)
	if err != nil {
		return err
	}
	if done, err := m.forward(w, r, t); done || err != nil {
		return err
	}
	run, err := m.Trigger(t, "manual", authz.From(r.Context()).UserID)
	if err != nil {
		return err
	}
	m.c.Audit(r, "schedule.run", t.Pod, map[string]any{"name": t.Name})
	api.JSON(w, http.StatusAccepted, map[string]any{"run": run})
	return nil
}

func (m *Module) handleRuns(w http.ResponseWriter, r *http.Request) error {
	t, err := m.get(r, false)
	if err != nil {
		return err
	}
	if !authz.From(r.Context()).Can(pods.ActLogs, res(t.Pod)) {
		return api.ErrForbidden
	}
	if done, err := m.forward(w, r, t); done || err != nil {
		return err
	}
	runs, err := m.Runs(t.ID)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusOK, map[string]any{"runs": runs})
	return nil
}
