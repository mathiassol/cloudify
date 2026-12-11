package snapshots

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Moving a pod to another server: the pod (and every pod sharing a volume
// with it, which must stay together) stops, its volumes are packed into a
// snapshot that stays on this server, the new server fetches and unpacks it
// together with the pod's logs and metrics history, and the pods are then
// assigned to the new server, which starts them. The old server removes its
// copy once the pods are no longer assigned to it. If anything fails before
// the switch, the pods start again where they were.

// Move states.
const (
	MoveRunning = "running"
	MoveDone    = "done"
	MoveFailed  = "failed"
)

// Move is the replicated record of a pod move.
type Move struct {
	ID         string    `json:"id"`
	Pods       []string  `json:"pods"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	State      string    `json:"state"`
	Step       string    `json:"step,omitempty"`
	Error      string    `json:"error,omitempty"`
	Bytes      int64     `json:"bytes,omitempty"`
	By         string    `json:"by,omitempty"`
	Reason     string    `json:"reason,omitempty"` // "drain" for a server being emptied
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
}

// MovePlan is what a move would do (a dry run).
type MovePlan struct {
	Pods     []string `json:"pods"`
	From     string   `json:"from"`
	FromName string   `json:"fromName"`
	To       string   `json:"to"`
	ToName   string   `json:"toName"`
	Bytes    int64    `json:"bytes"`
	MemoryMB int      `json:"memoryMB"`
	Warnings []string `json:"warnings,omitempty"`
}

// group returns the pod and every pod linked to it by shared volumes,
// volume owners first.
func (m *Module) group(name string) []pods.Pod {
	all := m.pods.List()
	in := map[string]bool{name: true}
	for changed := true; changed; {
		changed = false
		for _, p := range all {
			for _, v := range p.Volumes {
				if v.From == "" {
					continue
				}
				if in[p.Name] != in[v.From] {
					in[p.Name], in[v.From], changed = true, true, true
				}
			}
		}
	}
	var out []pods.Pod
	for _, p := range all {
		if in[p.Name] {
			out = append(out, p)
		}
	}
	borrows := func(p pods.Pod) bool {
		for _, v := range p.Volumes {
			if v.From != "" {
				return true
			}
		}
		return false
	}
	sort.SliceStable(out, func(i, j int) bool { return !borrows(out[i]) && borrows(out[j]) })
	return out
}

// dataSize is the size of a pod's own volumes (and VM disk) here.
func (m *Module) dataSize(p pods.Pod) int64 {
	base := filepath.Join(m.podDir, p.Name)
	var n int64
	walk := func(dir string) {
		_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if fi, err := d.Info(); err == nil {
					n += fi.Size()
				}
			}
			return nil
		})
	}
	for _, v := range p.Volumes {
		if v.From == "" {
			walk(filepath.Join(base, "volumes", v.Name))
		}
	}
	if p.Isolation == rt.IsolationVM {
		walk(filepath.Join(base, "vm"))
	}
	return n
}

// resolveNode turns a server name or id into a node.
func (m *Module) resolveNode(ref string) (nodes.Node, bool) {
	if n, ok := m.nodes.Get(ref); ok {
		return n, true
	}
	for _, n := range m.nodes.List() {
		if strings.EqualFold(n.Name, ref) {
			return n, true
		}
	}
	return nodes.Node{}, false
}

func (m *Module) reachable(id string) bool {
	if id == m.c.NodeID {
		return true
	}
	n, ok := m.nodes.Get(id)
	return ok && !n.Removed && (n.Online(time.Now()) || (m.cluster != nil && m.cluster.Connected(id)))
}

// Plan checks a move of pod to the server target (runs on the pod's server).
func (m *Module) Plan(podName, target string) (*MovePlan, error) {
	p, ok := m.pods.Get(podName)
	if !ok {
		return nil, api.ErrNotFound
	}
	to, ok := m.resolveNode(target)
	if !ok || to.Removed {
		return nil, api.BadRequest("unknown server %q", target)
	}
	if to.ID == p.Node {
		return nil, api.BadRequest("%s already runs on %s", podName, to.Name)
	}
	if !m.reachable(to.ID) {
		return nil, api.E(http.StatusConflict, "node_offline", "%s is offline", to.Name)
	}
	if to.Cordoned {
		return nil, api.E(http.StatusConflict, "node_cordoned", "%s takes no new pods (it is cordoned)", to.Name)
	}
	if !to.Has(nodes.FeatureMoves) {
		return nil, api.E(http.StatusConflict, "node_outdated", "%s runs an older Cloudify (%s) that cannot receive pods; update it first", to.Name, to.Version)
	}
	plan := &MovePlan{From: p.Node, To: to.ID, ToName: to.Name}
	if from, ok := m.nodes.Get(p.Node); ok {
		plan.FromName = from.Name
	}
	for _, g := range m.group(podName) {
		if g.Node != p.Node {
			return nil, api.E(http.StatusConflict, "split_group", "%s shares volumes with %s, which runs on another server", podName, g.Name)
		}
		if _, err := pods.Pick(pods.Spec{Node: to.ID, Isolation: g.Isolation, Placement: g.Placement}, []nodes.Node{to}, nil, time.Now()); err != nil {
			return nil, err
		}
		plan.Pods = append(plan.Pods, g.Name)
		plan.Bytes += m.dataSize(g)
		plan.MemoryMB += g.MemoryMB
	}
	if len(plan.Pods) > 1 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s share volumes and move together", strings.Join(plan.Pods, ", ")))
	}
	reserved := 0
	for _, q := range m.pods.List() {
		if q.Node == to.ID {
			reserved += q.MemoryMB
		}
	}
	if to.Hardware.MemoryMB > 0 && plan.MemoryMB > 0 && reserved+plan.MemoryMB > to.Hardware.MemoryMB {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s would have %d MB of memory limits on %d MB", to.Name, reserved+plan.MemoryMB, to.Hardware.MemoryMB))
	}
	if free, ok := freeGB(to, m.podDir); ok && float64(plan.Bytes)*2 > free*(1<<30) {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s has %.1f GB free; the move needs about twice the data while unpacking", to.Name, free))
	}
	return plan, nil
}

// freeGB is the free space of the disk holding dir on a server (the disk
// with the longest mount prefix).
func freeGB(n nodes.Node, dir string) (float64, bool) {
	best, free := -1, 0.0
	for _, d := range n.Hardware.Disks {
		if strings.HasPrefix(dir, d.Mount) && len(d.Mount) > best {
			best, free = len(d.Mount), d.FreeGB
		}
	}
	return free, best >= 0
}

// StartMove begins moving pod (and its volume group) to target. It runs on
// the pod's current server and continues in the background.
func (m *Module) StartMove(podName, target, by, reason string) (*Move, error) {
	plan, err := m.Plan(podName, target)
	if err != nil {
		return nil, err
	}
	if plan.From != m.c.NodeID {
		return nil, errors.New("a move runs on the pod's server")
	}
	for _, mv := range m.ListMoves() {
		if mv.State == MoveRunning {
			for _, a := range mv.Pods {
				for _, b := range plan.Pods {
					if a == b {
						return nil, api.E(http.StatusConflict, "busy", "%s is already moving", a)
					}
				}
			}
		}
	}
	mv := Move{ID: "mv-" + ids.New(), Pods: plan.Pods, From: plan.From, To: plan.To, State: MoveRunning, Step: "stopping", By: by, Reason: reason, StartedAt: time.Now().UTC()}
	if err := m.moves.Put(mv.ID, mv); err != nil {
		return nil, err
	}
	go m.runMove(mv)
	return &mv, nil
}

// ListMoves returns moves, newest first.
func (m *Module) ListMoves() []Move {
	l, _ := m.moves.List()
	sort.Slice(l, func(i, j int) bool { return l[i].StartedAt.After(l[j].StartedAt) })
	return l
}

// GetMove returns one move.
func (m *Module) GetMove(id string) (Move, bool) {
	mv, ok, _ := m.moves.Get(id)
	return mv, ok
}

func (m *Module) moveStep(mv *Move, step string) {
	mv.Step = step
	_ = m.moves.Patch(mv.ID, map[string]any{"step": step})
}

// runMove does the move. Up to the switch, a failure starts the pods again
// here; after it, they belong to the new server.
func (m *Module) runMove(mv Move) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	defer cancel()
	toName := mv.To
	if n, ok := m.nodes.Get(mv.To); ok {
		toName = n.Name
	}
	m.log.Info("moving pods", "pods", mv.Pods, "to", toName)
	desired := map[string]string{}
	var snaps []Snapshot
	fail := func(err error) {
		m.log.Warn("move failed", "pods", mv.Pods, "to", toName, "err", err)
		for name, d := range desired {
			if p, ok := m.pods.Get(name); ok && p.Node == m.c.NodeID && d != pods.DesiredStopped {
				_ = m.pods.SetDesired(name, d)
			}
		}
		for _, s := range snaps {
			s.Locations = []string{m.c.NodeID, mv.To}
			m.deleteSnapshot(context.Background(), s)
		}
		_ = m.moves.Patch(mv.ID, map[string]any{"state": MoveFailed, "error": err.Error(), "finishedAt": time.Now().UTC()})
	}
	for _, name := range mv.Pods {
		p, ok := m.pods.Get(name)
		if !ok {
			fail(fmt.Errorf("%s was deleted", name))
			return
		}
		desired[name] = p.Desired
		if p.Desired != pods.DesiredStopped {
			if err := m.pods.SetDesired(name, pods.DesiredStopped); err != nil {
				fail(err)
				return
			}
		}
	}
	for _, name := range mv.Pods {
		m.pods.WaitStopped(ctx, name, 2*time.Minute)
	}
	m.moveStep(&mv, "packing volumes")
	for _, name := range mv.Pods {
		s, err := m.TakeLocal(ctx, name, "move to "+toName, false)
		if err != nil {
			fail(fmt.Errorf("pack %s: %w", name, err))
			return
		}
		snaps = append(snaps, *s)
		mv.Bytes += s.Size
	}
	_ = m.moves.Patch(mv.ID, map[string]any{"bytes": mv.Bytes})
	m.moveStep(&mv, "copying to "+toName)
	body, _ := json.Marshal(receiveReq{Move: mv.ID, From: m.c.NodeID, Snapshots: snaps, Desired: desired})
	resp, err := m.cluster.PeerDo(ctx, mv.To, http.MethodPost, "/peer/moves/receive", bytes.NewReader(body))
	if err != nil {
		// The connection broke; the new server may still have finished.
		if m.switched(mv, 45*time.Second) {
			m.finishMove(mv, snaps)
			return
		}
		fail(err)
		return
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		fail(fmt.Errorf("%s runs an older Cloudify without moves; update it first", toName))
		return
	default:
		fail(fmt.Errorf("%s: %s", toName, strings.TrimSpace(string(msg))))
		return
	}
	m.finishMove(mv, snaps)
}

// switched waits for the new server's takeover to reach this server.
func (m *Module) switched(mv Move, wait time.Duration) bool {
	for deadline := time.Now().Add(wait); ; {
		all := true
		for _, name := range mv.Pods {
			if p, ok := m.pods.Get(name); !ok || p.Node != mv.To {
				all = false
			}
		}
		if all || time.Now().After(deadline) {
			return all
		}
		time.Sleep(2 * time.Second)
	}
}

// finishMove records a completed move. The pods now belong to the new
// server; this server removes its copy when it sees that.
func (m *Module) finishMove(mv Move, snaps []Snapshot) {
	for _, s := range snaps {
		s.Locations = []string{m.c.NodeID, mv.To}
		m.deleteSnapshot(context.Background(), s)
	}
	_ = m.moves.Patch(mv.ID, map[string]any{"state": MoveDone, "step": "", "finishedAt": time.Now().UTC()})
	m.pods.Kick()
	m.log.Info("pods moved", "pods", mv.Pods, "to", mv.To, "bytes", mv.Bytes)
}

type receiveReq struct {
	Move      string            `json:"move"`
	From      string            `json:"from"`
	Snapshots []Snapshot        `json:"snapshots"`
	Desired   map[string]string `json:"desired"`
}

// receive takes over moved pods on this (the new) server.
func (m *Module) receive(ctx context.Context, in receiveReq) error {
	specs := make([]pods.Pod, 0, len(in.Snapshots))
	// Check every entry before acting on any: a failure below discards all
	// of them, and the names lead into this server's folders.
	for _, s := range in.Snapshots {
		if !api.ValidName(s.Pod) || !api.ValidName(s.ID) {
			return errors.New("bad snapshot")
		}
	}
	for _, s := range in.Snapshots {
		cur, ok := m.pods.Get(s.Pod)
		if !ok || cur.Node != in.From {
			return fmt.Errorf("%s is not on the sending server any more", s.Pod)
		}
		s.Locations = []string{in.From}
		_ = m.col.Put(s.ID, s)
		spec, err := m.prepare(ctx, s)
		if err != nil {
			m.discard(in.Snapshots)
			return fmt.Errorf("unpack %s: %w", s.Pod, err)
		}
		specs = append(specs, spec)
	}
	for _, s := range specs {
		m.pullHistory(ctx, s.Name, in.From)
	}
	fromName := in.From
	if n, ok := m.nodes.Get(in.From); ok {
		fromName = n.Name
	}
	for i := range specs {
		d := in.Desired[specs[i].Name]
		if d == "" {
			d = pods.DesiredRunning
		}
		if err := m.activate(&specs[i], d, "moved from "+fromName); err != nil {
			return err
		}
	}
	for _, s := range in.Snapshots {
		if p, err := m.path(s.Pod, s.ID); err == nil {
			_ = os.Remove(p)
		}
	}
	return nil
}

// discard removes what a failed receive unpacked (the pods stay on the
// sending server, whose cleanup does not reach this one).
func (m *Module) discard(snaps []Snapshot) {
	for _, s := range snaps {
		if !api.ValidName(s.Pod) || !api.ValidName(s.ID) {
			continue // never unpacked; and the name could lead anywhere
		}
		if p, err := m.path(s.Pod, s.ID); err == nil {
			_ = os.Remove(p)
		}
		if p, ok := m.pods.Get(s.Pod); !ok || p.Node != m.c.NodeID {
			_ = os.RemoveAll(filepath.Join(m.podDir, s.Pod))
		}
	}
}

// ---- API ----

func (m *Module) moveRoutes(r chi.Router) {
	r.With(authz.Authenticated, authz.Require(pods.ActManage, podRes)).Post("/pods/{id}/move", api.Handler(m.handleMove))
	r.With(authz.Authenticated).Get("/moves", api.Handler(m.handleMoves))
	r.With(authz.Authenticated).Get("/moves/{move}", api.Handler(m.handleGetMove))
}

func (m *Module) handleMove(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Node   string `json:"node"`
		DryRun bool   `json:"dryRun"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if in.Node == "" {
		return api.BadRequest("node is required")
	}
	name := chi.URLParam(r, "id")
	p, ok := m.pods.Get(name)
	if !ok {
		return api.ErrNotFound
	}
	if p.Node != m.c.NodeID {
		if !m.reachable(p.Node) {
			return api.E(http.StatusConflict, "node_offline", "the server running %s is offline; restore it from a snapshot instead", name)
		}
		if m.pods.Forwarder == nil {
			return api.E(http.StatusServiceUnavailable, "node_unreachable", "pod's server unreachable")
		}
		m.pods.Forwarder.Forward(w, r, p.Node)
		return nil
	}
	plan, err := m.Plan(name, in.Node)
	if err != nil {
		return err
	}
	pr := authz.From(r.Context())
	for _, g := range plan.Pods {
		if !pr.Can(pods.ActManage, "pod:"+g) {
			return api.E(http.StatusForbidden, "forbidden", "%s moves along (shared volumes), and you may not manage it", g)
		}
	}
	if in.DryRun {
		api.OK(w, map[string]any{"plan": plan})
		return nil
	}
	mv, err := m.StartMove(name, in.Node, pr.Username, "")
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusAccepted, map[string]any{"move": mv, "plan": plan})
	return nil
}

func (m *Module) handleMoves(w http.ResponseWriter, r *http.Request) error {
	pr := authz.From(r.Context())
	pod := r.URL.Query().Get("pod")
	out := []Move{}
	for _, mv := range m.ListMoves() {
		visible, match := false, pod == ""
		for _, p := range mv.Pods {
			if pr.Can(pods.ActView, "pod:"+p) {
				visible = true
			}
			if p == pod {
				match = true
			}
		}
		if visible && match {
			out = append(out, mv)
		}
	}
	api.OK(w, map[string]any{"moves": out})
	return nil
}

func (m *Module) handleGetMove(w http.ResponseWriter, r *http.Request) error {
	mv, ok := m.GetMove(chi.URLParam(r, "move"))
	if !ok || len(mv.Pods) == 0 || !authz.From(r.Context()).Can(pods.ActView, "pod:"+mv.Pods[0]) {
		return api.ErrNotFound
	}
	api.OK(w, map[string]any{"move": mv})
	return nil
}

func (m *Module) movePeerRoutes(r chi.Router) {
	r.Post("/peer/moves/receive", func(w http.ResponseWriter, r *http.Request) {
		var in receiveReq
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := m.receive(r.Context(), in); err != nil {
			m.log.Warn("receive moved pods", "from", in.From, "err", err)
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}
