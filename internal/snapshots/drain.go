package snapshots

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
)

// Draining a server: it is cordoned (no new pods), then every pod on it
// moves, group by group, to the server with the most free memory that can
// run it. The server keeps running; it is then safe to update, resize or
// remove it.

// Drain is the replicated record of a server being emptied.
type Drain struct {
	Node       string    `json:"node"` // id (the record key)
	State      string    `json:"state"`
	Current    string    `json:"current,omitempty"`
	Moved      []string  `json:"moved,omitempty"`
	Failed     []string  `json:"failed,omitempty"` // "pod: reason"
	By         string    `json:"by,omitempty"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
}

// DrainStep is one group of a drain plan.
type DrainStep struct {
	Pods   []string `json:"pods"`
	To     string   `json:"to,omitempty"`
	ToName string   `json:"toName,omitempty"`
	Bytes  int64    `json:"bytes"`
	Error  string   `json:"error,omitempty"`
}

// drainPlan picks a server for each pod group here, counting the memory of
// groups already placed by the plan.
func (m *Module) drainPlan() []DrainStep {
	all := m.nodes.List()
	reserved := map[string]int{}
	for _, p := range m.pods.List() {
		reserved[p.Node] += p.MemoryMB
	}
	var others []nodes.Node
	outdated := 0
	for _, n := range all {
		if n.ID == m.c.NodeID || n.Removed || !m.reachable(n.ID) {
			continue
		}
		if !n.Has(nodes.FeatureMoves) {
			outdated++
			continue
		}
		others = append(others, n)
	}
	noTarget := "no other server can run it"
	if len(others) == 0 && outdated > 0 {
		noTarget = "the other servers run an older Cloudify; update them first"
	}
	seen := map[string]bool{}
	var steps []DrainStep
	for _, p := range m.pods.List() {
		if p.Node != m.c.NodeID || seen[p.Name] {
			continue
		}
		var st DrainStep
		mem := 0
		for _, g := range m.group(p.Name) {
			seen[g.Name] = true
			st.Pods = append(st.Pods, g.Name)
			mem += g.MemoryMB
		}
		if p.Pinned() {
			st.Error = "pinned to this server"
			steps = append(steps, st)
			continue
		}
		to, err := pods.Pick(pods.Spec{Isolation: p.Isolation, Placement: p.Placement}, others, reserved, time.Now())
		if err != nil {
			st.Error = noTarget
			steps = append(steps, st)
			continue
		}
		plan, err := m.Plan(p.Name, to)
		if err != nil {
			st.Error = err.Error()
			steps = append(steps, st)
			continue
		}
		st.To, st.ToName, st.Bytes = plan.To, plan.ToName, plan.Bytes
		reserved[to] += mem
		steps = append(steps, st)
	}
	return steps
}

// StartDrain cordons this server and moves its pods away in the background.
func (m *Module) StartDrain(by string) (*Drain, error) {
	if d, ok, _ := m.drains.Get(m.c.NodeID); ok && d.State == MoveRunning {
		return nil, api.E(http.StatusConflict, "busy", "this server is already being drained")
	}
	if err := m.nodes.SetCordoned(m.c.NodeID, true); err != nil {
		return nil, err
	}
	d := Drain{Node: m.c.NodeID, State: MoveRunning, By: by, StartedAt: time.Now().UTC()}
	if err := m.drains.Put(d.Node, d); err != nil {
		return nil, err
	}
	go m.runDrain(d)
	return &d, nil
}

func (m *Module) runDrain(d Drain) {
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
	defer cancel()
	tried := map[string]bool{}
	for ctx.Err() == nil {
		var step *DrainStep
		for _, st := range m.drainPlan() {
			if !tried[st.Pods[0]] {
				step = &st
				break
			}
		}
		if step == nil {
			break
		}
		for _, p := range step.Pods {
			tried[p] = true
		}
		if step.Error != "" {
			d.Failed = append(d.Failed, fmt.Sprintf("%s: %s", step.Pods[0], step.Error))
			_ = m.drains.Put(d.Node, d)
			continue
		}
		d.Current = step.Pods[0] + " → " + step.ToName
		_ = m.drains.Put(d.Node, d)
		mv, err := m.StartMove(step.Pods[0], step.To, d.By, "drain")
		if err != nil {
			d.Failed = append(d.Failed, fmt.Sprintf("%s: %v", step.Pods[0], err))
			continue
		}
		res := m.waitMove(ctx, mv.ID)
		if res.State == MoveDone {
			d.Moved = append(d.Moved, step.Pods...)
		} else {
			d.Failed = append(d.Failed, fmt.Sprintf("%s: %s", step.Pods[0], res.Error))
		}
	}
	d.State, d.Current, d.FinishedAt = MoveDone, "", time.Now().UTC()
	if len(d.Failed) > 0 {
		d.State = MoveFailed
	}
	_ = m.drains.Put(d.Node, d)
	m.log.Info("server drained", "moved", len(d.Moved), "failed", len(d.Failed))
}

// waitMove waits for a move to finish.
func (m *Module) waitMove(ctx context.Context, id string) Move {
	for {
		mv, ok := m.GetMove(id)
		if !ok || mv.State != MoveRunning {
			return mv
		}
		select {
		case <-ctx.Done():
			mv.Error = ctx.Err().Error()
			return mv
		case <-time.After(2 * time.Second):
		}
	}
}

// ---- API ----

func (m *Module) drainRoutes(r chi.Router) {
	r.With(authz.Authenticated, authz.Require(nodes.ActNodesManage, authz.Any)).Post("/nodes/{id}/drain", api.Handler(m.handleDrain))
	r.With(authz.Authenticated, authz.Require(nodes.ActNodesView, authz.Any)).Get("/nodes/{id}/drain", api.Handler(m.handleDrainStatus))
}

func (m *Module) handleDrain(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		DryRun bool `json:"dryRun"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	n, ok := m.resolveNode(chi.URLParam(r, "id"))
	if !ok || n.Removed {
		return api.ErrNotFound
	}
	if n.ID != m.c.NodeID {
		if !m.reachable(n.ID) {
			return api.E(http.StatusConflict, "node_offline", "%s is offline; its pods can be restored elsewhere from snapshots", n.Name)
		}
		if m.pods.Forwarder == nil {
			return api.E(http.StatusServiceUnavailable, "node_unreachable", "server unreachable")
		}
		m.pods.Forwarder.Forward(w, r, n.ID)
		return nil
	}
	if in.DryRun {
		api.OK(w, map[string]any{"plan": m.drainPlan()})
		return nil
	}
	d, err := m.StartDrain(authz.From(r.Context()).Username)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusAccepted, map[string]any{"drain": d})
	return nil
}

func (m *Module) handleDrainStatus(w http.ResponseWriter, r *http.Request) error {
	n, ok := m.resolveNode(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	d, ok, _ := m.drains.Get(n.ID)
	if !ok {
		api.OK(w, map[string]any{"drain": nil})
		return nil
	}
	api.OK(w, map[string]any{"drain": d})
	return nil
}
