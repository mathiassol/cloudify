package snapshots

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
)

// Automatic failover (opt-in per pod). When a server stops answering, the
// pods on it that have failover on start elsewhere: a pod with volumes from
// its replica (on the server holding the copy), a pod without volumes on the
// server with the most free memory.
//
// Split-brain protection: a server that is merely cut off must not be
// replaced while it keeps running. So:
//   - With three or more servers, a majority must agree the server is gone
//     (each is asked whether it can reach it).
//   - With two, Cloudflare is the witness: the other server's relay tunnel
//     must be down too. Without Cloudflare there is no automatic failover
//     between two servers (start the pod from its copy by hand instead).
//   - A server that loses the majority (or, with two servers, both the other
//     server and Cloudflare) stops its failover pods first (fencing), sooner
//     than anyone acts on its absence.

var (
	failoverTick  = 5 * time.Second
	failoverAfter = 30 * time.Second // unreachable this long before acting
	fenceAfter    = 10 * time.Second // cut off this long before fencing (fenced pods stop within 5 s)
	probeTimeout  = 3 * time.Second
)

// tunnelWitness is implemented by the edge module (Cloudflare).
type tunnelWitness interface {
	NodeTunnelHealthy(ctx context.Context, nodeID string) (bool, error)
}

type failState struct {
	mu            sync.Mutex
	downSince     map[string]time.Time
	isolatedSince time.Time
	fenced        map[string]bool
	alerted       map[string]bool
}

// failoverPods returns the pods with failover on.
func (m *Module) failoverPods() []pods.Pod {
	recs, _ := m.replicas.List()
	var out []pods.Pod
	for _, r := range recs {
		if !r.Failover {
			continue
		}
		if p, ok := m.pods.Get(r.Pod); ok {
			out = append(out, p)
		}
	}
	return out
}

func (m *Module) voters() []nodes.Node {
	var out []nodes.Node
	for _, n := range m.nodes.List() {
		if !n.Removed {
			out = append(out, n)
		}
	}
	return out
}

// probe reports whether a server answers on the peer API.
func (m *Module) probe(ctx context.Context, id string) bool {
	if id == m.c.NodeID {
		return true
	}
	if m.cluster == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	resp, err := m.cluster.PeerDo(ctx, id, http.MethodGet, "/peer/failover/ping", nil)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true // any answer, even from an older server without the route
}

func (m *Module) witness() tunnelWitness {
	w, _ := m.c.Module("edge").(tunnelWitness)
	return w
}

func (m *Module) failoverLoop(ctx context.Context) {
	st := &failState{downSince: map[string]time.Time{}, fenced: map[string]bool{}, alerted: map[string]bool{}}
	t := time.NewTicker(failoverTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.failoverRound(ctx, st)
	}
}

func (m *Module) failoverRound(ctx context.Context, st *failState) {
	fo := m.failoverPods()
	if len(fo) == 0 {
		// Nothing to protect: no probing at all (and nothing stays fenced).
		for name := range st.fenced {
			m.pods.SetFenced(name, false)
		}
		st.fenced, st.downSince, st.isolatedSince = map[string]bool{}, map[string]time.Time{}, time.Time{}
		return
	}
	voters := m.voters()
	now := time.Now()
	reach := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, n := range voters {
		if n.ID == m.c.NodeID {
			continue
		}
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			ok := m.probe(ctx, id)
			mu.Lock()
			reach[id] = ok
			mu.Unlock()
		}(n.ID)
	}
	wg.Wait()
	reachable := 0
	for id, ok := range reach {
		if ok {
			reachable++
			delete(st.downSince, id)
		} else if _, seen := st.downSince[id]; !seen {
			st.downSince[id] = now
		}
	}

	// Fencing: am I the one cut off?
	isolated := false
	if len(voters) >= 3 {
		isolated = 1+reachable < len(voters)/2+1
	} else if len(voters) == 2 && reachable == 0 {
		if w := m.witness(); w != nil {
			if _, err := w.NodeTunnelHealthy(ctx, m.c.NodeID); err == nil {
				isolated = false // Cloudflare answers: the other server is the one gone
			} else {
				isolated = cloudflareConfigured(err)
			}
		}
	}
	if isolated {
		if st.isolatedSince.IsZero() {
			st.isolatedSince = now
		}
	} else {
		st.isolatedSince = time.Time{}
	}
	fence := isolated && now.Sub(st.isolatedSince) >= fenceAfter
	local := map[string]bool{}
	for _, p := range fo {
		if p.Node != m.c.NodeID {
			continue
		}
		local[p.Name] = true
		if fence && !st.fenced[p.Name] {
			st.fenced[p.Name] = true
			m.pods.SetFenced(p.Name, true)
			m.c.RaiseAlert(core.Alert{Kind: "pod.fenced", Severity: core.SeverityCritical, Key: "fenced:" + p.Name, Resource: "pod:" + p.Name,
				Title: fmt.Sprintf("%s stopped: its server lost contact with the cluster", p.Name), Link: "/pods/" + p.Name,
				Message: "Another server may start it from its copy. It starts here again if this server rejoins before that."})
		} else if !fence && st.fenced[p.Name] {
			delete(st.fenced, p.Name)
			m.pods.SetFenced(p.Name, false)
		}
	}
	for name := range st.fenced {
		if !local[name] {
			delete(st.fenced, name)
			m.pods.SetFenced(name, false)
		}
	}
	if isolated {
		return // never take over while cut off ourselves
	}

	// Takeover: pods whose server has been gone long enough.
	for _, p := range fo {
		since, down := st.downSince[p.Node]
		if p.Node == m.c.NodeID || !down || now.Sub(since) < failoverAfter || p.Pinned() {
			delete(st.alerted, p.Name)
			continue
		}
		if !m.confirmDown(ctx, p.Node, voters) {
			continue
		}
		m.takeOver(ctx, p, reach)
	}
}

func cloudflareConfigured(err error) bool {
	return err != nil && err.Error() != "cloudflare is not configured"
}

// confirmDown asks the other servers (majority) or Cloudflare (two servers)
// whether a server is really gone.
func (m *Module) confirmDown(ctx context.Context, id string, voters []nodes.Node) bool {
	if len(voters) >= 3 {
		votes := 1
		for _, n := range voters {
			if n.ID == id || n.ID == m.c.NodeID {
				continue
			}
			if m.peerSeesDown(ctx, n.ID, id) {
				votes++
			}
		}
		return votes >= len(voters)/2+1
	}
	w := m.witness()
	if w == nil {
		return false
	}
	healthy, err := w.NodeTunnelHealthy(ctx, id)
	return err == nil && !healthy
}

func (m *Module) peerSeesDown(ctx context.Context, peer, id string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*probeTimeout)
	defer cancel()
	resp, err := m.cluster.PeerDo(ctx, peer, http.MethodGet, "/peer/failover/sees/"+id, nil)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var out struct {
		Reachable bool `json:"reachable"`
	}
	if resp.StatusCode != http.StatusOK || decodeJSON(resp, &out) != nil {
		return false
	}
	return !out.Reachable
}

// takeOver starts a pod of a gone server here (from its copy) or, for a pod
// without volumes, on the best reachable server.
func (m *Module) takeOver(ctx context.Context, p pods.Pod, reach map[string]bool) {
	fromName := p.Node
	if n, ok := m.nodes.Get(p.Node); ok {
		fromName = n.Name
	}
	rec, _, _ := m.replicas.Get(p.Name)
	if !statelessPod(p) {
		if rec.Holder != m.c.NodeID {
			return // the server holding the copy acts
		}
		if _, err := m.Promote(ctx, p.Name, "failover: "+fromName+" is gone", true); err != nil {
			m.log.Warn("failover", "pod", p.Name, "err", err)
			return
		}
		m.alertFailover(p.Name, fromName, rec)
		return
	}
	// Without volumes: the reachable server with the lowest id decides, so
	// only one acts.
	ids := []string{m.c.NodeID}
	for id, ok := range reach {
		if ok && id != p.Node {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if ids[0] != m.c.NodeID {
		return
	}
	var candidates []nodes.Node
	for _, n := range m.nodes.List() {
		if n.ID != p.Node && (n.ID == m.c.NodeID || reach[n.ID]) {
			n.LastSeen = time.Now() // reachable now, whatever the last heartbeat says
			candidates = append(candidates, n)
		}
	}
	reserved := map[string]int{}
	for _, q := range m.pods.List() {
		reserved[q.Node] += q.MemoryMB
	}
	target, err := pods.Pick(pods.Spec{Isolation: p.Isolation, Placement: p.Placement}, candidates, reserved, time.Now())
	if err != nil {
		m.log.Warn("failover: no server can run the pod", "pod", p.Name, "err", err)
		return
	}
	p.Node = target
	p.Generation = int64(m.c.Store.Clock().Now())
	p.Status = pods.Status{Phase: pods.PhasePending, UpdatedAt: time.Now().UTC(), Message: "started here because " + fromName + " is gone (failover)"}
	p.UpdatedAt = time.Now().UTC()
	if err := m.pods.Restore(p); err != nil {
		m.log.Warn("failover", "pod", p.Name, "err", err)
		return
	}
	m.log.Warn("pod failed over", "pod", p.Name, "from", fromName, "to", target)
	m.alertFailover(p.Name, fromName, rec)
}

func (m *Module) alertFailover(pod, from string, rec Replica) {
	msg := "It had no volumes, so nothing was lost."
	if !rec.SyncedAt.IsZero() {
		msg = fmt.Sprintf("It started from its copy of %s; changes after that were lost.", rec.SyncedAt.Local().Format("15:04:05 MST"))
	}
	m.c.RaiseAlert(core.Alert{Kind: "pod.failover", Severity: core.SeverityCritical, Key: "failover:" + pod, Resource: "pod:" + pod, Link: "/pods/" + pod,
		Title: fmt.Sprintf("%s was started on %s because %s is gone", pod, m.nodeName(m.c.NodeID), from), Message: msg})
}

func (m *Module) nodeName(id string) string {
	if n, ok := m.nodes.Get(id); ok {
		return n.Name
	}
	return id
}

func (m *Module) failoverPeerRoutes(r chi.Router) {
	r.Get("/peer/failover/ping", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	r.Get("/peer/failover/sees/{node}", func(w http.ResponseWriter, r *http.Request) {
		api.OK(w, map[string]any{"reachable": m.probe(r.Context(), chi.URLParam(r, "node"))})
	})
}

func decodeJSON(resp *http.Response, out any) error { return json.NewDecoder(resp.Body).Decode(out) }
