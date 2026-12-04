package imageupdates

import (
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/schedules"
)

// View is a pod's image state and policy.
type View struct {
	Status
	Policy Policy `json:"policy"`
	// Checkable is false for VMs and digest-pinned images.
	Checkable bool `json:"checkable"`
}

func (m *Module) view(p pods.Pod) View {
	st, ok, _ := m.status.Get(p.Name)
	if !ok || st.Image != p.Image {
		st = Status{Pod: p.Name, Node: p.Node, Image: p.Image, LastUpdate: st.LastUpdate, Previous: st.Previous}
	}
	_, normal := normalise(p.Image)
	return View{Status: st, Policy: m.Policy(p.Name), Checkable: normal && p.Isolation != "vm"}
}

func (m *Module) Routes(r chi.Router) {
	r.Route("/images", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleList))
		r.Get("/{pod}", api.Handler(m.handleGet))
		r.Post("/{pod}/check", api.Handler(m.handleCheck))
		r.Post("/{pod}/update", api.Handler(m.handleUpdate))
		r.Post("/{pod}/rollback", api.Handler(m.handleRollback))
		r.Put("/{pod}/policy", api.Handler(m.handlePolicy))
	})
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) error {
	pr := authz.From(r.Context())
	out := []View{}
	if m.pods != nil {
		for _, p := range m.pods.List() {
			if pr.Can(pods.ActView, p.Resource()) {
				out = append(out, m.view(p))
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pod < out[j].Pod })
	api.JSON(w, http.StatusOK, map[string]any{"images": out})
	return nil
}

// pod loads the pod named in the URL, checking a grant on it.
func (m *Module) pod(r *http.Request, action string) (pods.Pod, error) {
	if m.pods == nil {
		return pods.Pod{}, api.ErrNotFound
	}
	p, ok := m.pods.Get(chi.URLParam(r, "pod"))
	pr := authz.From(r.Context())
	if !ok || !pr.Can(pods.ActView, p.Resource()) {
		return pods.Pod{}, api.ErrNotFound
	}
	if !pr.Can(action, p.Resource()) {
		return pods.Pod{}, api.ErrForbidden
	}
	return p, nil
}

// forward hands the request to the server running the pod; true when done.
func (m *Module) forward(w http.ResponseWriter, r *http.Request, p pods.Pod) (bool, error) {
	if p.Node == m.c.NodeID {
		return false, nil
	}
	if m.pm == nil || m.pm.Forwarder == nil {
		return false, api.E(http.StatusServiceUnavailable, "node_unreachable", "the pod runs on a server that is not reachable")
	}
	m.pm.Forwarder.Forward(w, r, p.Node)
	return true, nil
}

func (m *Module) handleGet(w http.ResponseWriter, r *http.Request) error {
	p, err := m.pod(r, pods.ActView)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusOK, map[string]any{"image": m.view(p)})
	return nil
}

func (m *Module) handleCheck(w http.ResponseWriter, r *http.Request) error {
	p, err := m.pod(r, pods.ActView)
	if err != nil {
		return err
	}
	if done, err := m.forward(w, r, p); done || err != nil {
		return err
	}
	if _, err := m.Check(r.Context(), p.Name); err != nil {
		return api.BadRequest("%v", err)
	}
	api.JSON(w, http.StatusOK, map[string]any{"image": m.view(p)})
	return nil
}

func (m *Module) handleUpdate(w http.ResponseWriter, r *http.Request) error {
	p, err := m.pod(r, pods.ActManage)
	if err != nil {
		return err
	}
	if done, err := m.forward(w, r, p); done || err != nil {
		return err
	}
	if _, _, ok := m.eligible(p); !ok {
		return api.BadRequest("%s cannot be updated: it is a VM or its image is pinned to a digest", p.Name)
	}
	m.mu.Lock()
	busy := m.busy[p.Name]
	m.mu.Unlock()
	if busy {
		return api.Conflict("an update of %s is already running", p.Name)
	}
	by := authz.From(r.Context()).UserID
	m.c.Audit(r, "image.update", p.Name, map[string]any{"image": p.Image})
	// Updates take minutes (pull, restart, health check): run in the background.
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		_, _ = m.Update(m.ctx(), p.Name, "manual", by)
	}()
	api.JSON(w, http.StatusAccepted, map[string]any{"image": m.view(p)})
	return nil
}

func (m *Module) handleRollback(w http.ResponseWriter, r *http.Request) error {
	p, err := m.pod(r, pods.ActManage)
	if err != nil {
		return err
	}
	if done, err := m.forward(w, r, p); done || err != nil {
		return err
	}
	u, err := m.Rollback(r.Context(), p.Name, authz.From(r.Context()).UserID)
	if err != nil {
		return api.BadRequest("%v", err)
	}
	m.c.Audit(r, "image.rollback", p.Name, map[string]any{"to": u.To})
	api.JSON(w, http.StatusOK, map[string]any{"update": u, "image": m.view(p)})
	return nil
}

func (m *Module) handlePolicy(w http.ResponseWriter, r *http.Request) error {
	p, err := m.pod(r, pods.ActManage)
	if err != nil {
		return err
	}
	var in struct {
		Mode   string `json:"mode"`
		Window string `json:"window"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	switch in.Mode {
	case ModeOff, ModeNotify, ModeAuto:
	default:
		return api.BadRequest("mode must be off, notify or auto")
	}
	in.Window = strings.Join(strings.Fields(in.Window), " ")
	if in.Window != "" {
		if _, err := schedules.Parse(in.Window); err != nil {
			return api.BadRequest("window %q: %v", in.Window, err)
		}
	}
	pol := Policy{Pod: p.Name, Mode: in.Mode, Window: in.Window, UpdatedAt: m.now().UTC(), UpdatedBy: authz.From(r.Context()).UserID}
	if err := m.policies.Put(p.Name, pol); err != nil {
		return err
	}
	m.c.Audit(r, "image.policy", p.Name, map[string]any{"mode": pol.Mode, "window": pol.Window})
	api.JSON(w, http.StatusOK, map[string]any{"image": m.view(p)})
	return nil
}
