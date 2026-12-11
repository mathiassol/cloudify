package pods

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Replicas: a pod with Replicas > 1 runs extra copies, each a pod of its
// own (<name>-r2, <name>-r3, ...) with ReplicaOf pointing at the original.
// Every copy has its own volumes; copies answer to the original's name in
// the project network, and endpoints spread requests over the running,
// healthy ones.
//
// One server (the online server with the lowest id) manages the copies:
//   - creates missing ones, spread over servers (fewest copies first, then
//     most free memory), and removes extra ones;
//   - brings changes to the original over to the copies one at a time,
//     waiting for each to run (and pass its health check) before the next,
//     so a change never takes every copy down at once;
//   - starts copies elsewhere when their server has been gone a minute.

// replicaGone is how long a server must be offline before its copies (and,
// for pods with copies, the original) start elsewhere.
var replicaGone = time.Minute

// ReplicaName names the i-th copy (i >= 2) of a pod.
func ReplicaName(pod string, i int) string {
	name := pod + "-r" + strconv.Itoa(i)
	if len(name) > 63 {
		name = pod[:63-len(name)+len(pod)] + "-r" + strconv.Itoa(i)
	}
	return name
}

// Instances returns a pod and its copies (the original first).
func (m *Module) Instances(name string) []Pod {
	var out []Pod
	for _, p := range m.List() {
		if p.Name == name || p.ReplicaOf == name {
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ReplicaOf == "" && out[j].ReplicaOf != "" })
	return out
}

// replicaLeader reports whether this server manages copies: the online
// server with the lowest id.
func (m *Module) replicaLeader(now time.Time) bool {
	lowest := ""
	for _, n := range m.nodes.List() {
		if n.Removed || !(n.ID == m.c.NodeID || n.Online(now)) || (n.ID != m.c.NodeID && !n.Has(nodes.FeatureReplicas)) {
			continue // servers on an older version do not manage copies
		}
		if lowest == "" || n.ID < lowest {
			lowest = n.ID
		}
	}
	return lowest == m.c.NodeID
}

func (m *Module) replicaLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	leading := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		lead := m.replicaLeader(now)
		if lead != leading {
			leading = lead
			if lead {
				m.log.Info("this server now manages pod copies")
			}
		}
		if lead {
			m.reconcileReplicas(now)
		}
	}
}

// replicaSpec is the part of a pod its copies share: everything that
// affects what runs.
type replicaSpec struct {
	Isolation, Image, User, WorkingDir, Restart string
	Command, Entrypoint, Args                   []string
	Files                                       any
	ShmMB, MemoryMB, DiskGB                     int
	CPU                                         float64
	Advanced, Volumes, Ports, Secrets, Health   any
	Env, Labels                                 map[string]string
	Project, Environment, Template              string
}

func sharedSpec(p Pod) string {
	b, _ := json.Marshal(replicaSpec{
		Isolation: p.Isolation, Image: p.Image, User: p.User, WorkingDir: p.WorkingDir, Restart: p.Restart,
		Command: p.Command, Entrypoint: p.Entrypoint, Args: p.Args, Files: p.Files, ShmMB: p.ShmMB,
		MemoryMB: p.MemoryMB, DiskGB: p.DiskGB, CPU: p.CPU, Advanced: p.Advanced, Volumes: p.Volumes, Ports: p.Ports,
		Secrets: p.Secrets, Health: p.HealthCheck, Env: p.Env, Labels: p.Labels,
		Project: p.Project, Environment: p.Environment, Template: p.Template,
	})
	return string(b)
}

// copyOf makes (or updates) a copy from the original.
func copyOf(orig Pod, name string, prev *Pod) Pod {
	c := orig
	c.ID, c.Name = name, name
	c.ReplicaOf, c.Replicas = orig.Name, 0
	c.Surge, c.Pending, c.SurgeAt = false, nil, 0
	c.Snapshots = nil // copies are interchangeable; the original keeps the policy
	c.Template, c.TemplateParams = orig.Template, orig.TemplateParams
	aliases := append([]string{orig.Name}, orig.Aliases...)
	c.Aliases = aliases
	c.Description = "copy of " + orig.Name
	c.Health = nil
	if prev != nil {
		c.Node, c.Status, c.CreatedAt, c.CreatedBy, c.Health = prev.Node, prev.Status, prev.CreatedAt, prev.CreatedBy, prev.Health
	} else {
		c.Status = Status{Phase: PhasePending, UpdatedAt: time.Now().UTC()}
		c.CreatedAt = time.Now().UTC()
	}
	c.UpdatedAt = time.Now().UTC()
	return c
}

// ready reports whether an instance serves: running, its health check (if
// any) passing, on an online server.
func (m *Module) ready(p Pod, now time.Time) bool {
	if p.Status.Phase != PhaseRunning || p.Status.ObservedGeneration != p.Generation {
		return false
	}
	if p.HealthCheck != nil && (p.Health == nil || p.Health.Status != HealthHealthy) {
		return false
	}
	return m.nodeUp(p.Node, now)
}

func (m *Module) nodeUp(id string, now time.Time) bool {
	if id == m.c.NodeID {
		return true
	}
	n, ok := m.nodes.Get(id)
	return ok && !n.Removed && n.Online(now)
}

func (m *Module) nodeGone(id string, now time.Time) bool {
	if id == m.c.NodeID {
		return false
	}
	n, ok := m.nodes.Get(id)
	return !ok || n.Removed || now.Sub(n.LastSeen) > nodes.OfflineAfter+replicaGone
}

func (m *Module) reconcileReplicas(now time.Time) {
	all := m.List()
	byName := map[string]Pod{}
	for _, p := range all {
		byName[p.Name] = p
	}
	copies := map[string][]Pod{}
	for _, p := range all {
		if p.ReplicaOf == "" {
			continue
		}
		if orig, ok := byName[p.ReplicaOf]; !ok || orig.Replicas <= 1 {
			_ = m.pods.Delete(p.Name) // the original is gone or runs single again
			continue
		}
		copies[p.ReplicaOf] = append(copies[p.ReplicaOf], p)
	}
	changed := false
	for _, orig := range all {
		if orig.ReplicaOf != "" || orig.Replicas <= 1 {
			continue
		}
		if m.reconcileOne(orig, copies[orig.Name], byName, now) {
			changed = true
		}
		if orig.Surge && m.advanceSurge(orig, copies[orig.Name], now) {
			changed = true
		}
	}
	if changed {
		m.Kick()
	}
}

func (m *Module) reconcileOne(orig Pod, have []Pod, byName map[string]Pod, now time.Time) bool {
	changed := false
	want := map[string]bool{}
	for i := 2; i <= orig.Replicas; i++ {
		want[ReplicaName(orig.Name, i)] = true
	}
	// Extra copies go (scaled down).
	cur := map[string]Pod{}
	for _, c := range have {
		if !want[c.Name] {
			_ = m.pods.Delete(c.Name)
			changed = true
			continue
		}
		cur[c.Name] = c
	}
	// The original's server gone: start it elsewhere (it has copies, so it
	// is meant to run anywhere).
	if m.nodeGone(orig.Node, now) && !orig.Pinned() {
		if node := m.placeReplica(orig, append(have, orig), now); node != "" {
			orig.Node = node
			orig.Generation = int64(m.c.Store.Clock().Now())
			orig.Status = Status{Phase: PhasePending, UpdatedAt: time.Now().UTC(), Message: "started here because its server is gone"}
			_ = m.pods.Put(orig.Name, orig)
			changed = true
		}
	}
	// Missing copies are created, spread over servers.
	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	insts := append([]Pod{orig}, have...)
	for _, name := range names {
		if _, ok := cur[name]; ok {
			continue
		}
		if other, taken := byName[name]; taken && other.ReplicaOf != orig.Name {
			m.log.Warn("cannot create copy: a pod with its name exists", "pod", orig.Name, "copy", name)
			continue
		}
		node := m.placeReplica(orig, insts, now)
		if node == "" {
			continue
		}
		c := copyOf(orig, name, nil)
		c.Node = node
		c.Generation = int64(m.c.Store.Clock().Now())
		if err := m.pods.Put(name, c); err == nil {
			insts = append(insts, c)
			changed = true
			m.log.Info("copy created", "pod", orig.Name, "copy", name, "node", node)
		}
	}
	// Copies on servers gone a minute start elsewhere.
	for _, c := range cur {
		if !m.nodeGone(c.Node, now) {
			continue
		}
		if node := m.placeReplica(orig, insts, now); node != "" {
			c.Node = node
			c.Generation = int64(m.c.Store.Clock().Now())
			c.Status = Status{Phase: PhasePending, UpdatedAt: time.Now().UTC(), Message: "started here because its server is gone"}
			_ = m.pods.Put(c.Name, c)
			changed = true
		}
	}
	// Bring changes over: desired state at once, everything else one copy
	// at a time, and only while every other instance serves.
	spec := sharedSpec(orig)
	var stale []Pod
	for _, c := range cur {
		if c.Desired != orig.Desired && orig.Desired == DesiredStopped {
			_, _ = m.pods.PatchLive(c.Name, map[string]any{"desired": DesiredStopped, "updatedAt": time.Now().UTC()})
			changed = true
			continue
		}
		if sharedSpec(c) != spec || c.Desired != orig.Desired || strings.Join(c.Aliases, ",") != strings.Join(append([]string{orig.Name}, orig.Aliases...), ",") {
			stale = append(stale, c)
		}
	}
	for _, in := range append([]Pod{orig}, have...) {
		if !m.ready(in, now) && m.nodeUp(in.Node, now) && in.Desired == DesiredRunning {
			return changed // one is (re)starting: wait for it
		}
	}
	if len(stale) == 0 {
		// Everything serves and is current: spread copies out again after
		// servers came back (or joined), one copy per round.
		if m.rebalance(orig, have, now) {
			changed = true
		}
		return changed
	}
	sort.Slice(stale, func(i, j int) bool { return stale[i].Name < stale[j].Name })
	c := stale[0]
	next := copyOf(orig, c.Name, &c)
	next.Generation = int64(m.c.Store.Clock().Now())
	if err := m.pods.Put(c.Name, next); err == nil {
		m.log.Info("copy updated", "pod", orig.Name, "copy", c.Name)
		changed = true
	}
	return changed
}

// placeReplica picks a server for a copy: one that can run it, preferring
// servers with fewer instances of the pod, then the most free memory.
func (m *Module) placeReplica(orig Pod, insts []Pod, now time.Time) string {
	count := map[string]int{}
	for _, in := range insts {
		count[in.Node]++
	}
	reserved := map[string]int{}
	for _, p := range m.List() {
		reserved[p.Node] += p.MemoryMB
	}
	var cands []nodes.Node
	for _, n := range m.nodes.List() {
		if n.Removed || n.Cordoned || !m.nodeUp(n.ID, now) {
			continue
		}
		if n.ID == m.c.NodeID {
			n.LastSeen = now
		}
		cands = append(cands, n)
	}
	sort.SliceStable(cands, func(i, j int) bool { return count[cands[i].ID] < count[cands[j].ID] })
	if len(cands) == 0 {
		return ""
	}
	fewest := count[cands[0].ID]
	var best []nodes.Node
	for _, n := range cands {
		if count[n.ID] == fewest {
			best = append(best, n)
		}
	}
	id, err := Pick(Spec{Isolation: orig.Isolation, Placement: orig.Placement}, best, reserved, now)
	if err != nil {
		id, err = Pick(Spec{Isolation: orig.Isolation, Placement: orig.Placement}, cands, reserved, now)
		if err != nil {
			return ""
		}
	}
	return id
}

// replicaGuard refuses direct changes to a managed copy.
func replicaGuard(p Pod) error {
	if p.ReplicaOf != "" {
		return fmt.Errorf("%s is a copy of %s; change %s instead (its copies follow)", p.Name, p.ReplicaOf, p.ReplicaOf)
	}
	return nil
}

// Serving reports whether an instance of a pod should get traffic: running
// its current spec, passing its health check, on an online server.
func (m *Module) Serving(p Pod) bool { return m.ready(p, time.Now()) }

// surgeTimeout bounds how long an update waits for its temporary copy; after
// it the pod restarts in place (with a short gap) rather than never.
var surgeTimeout = 5 * time.Minute

// surgeable reports whether a pod can be updated with a temporary copy: one
// copy, running, without volumes of its own or borrowed (a copy would not
// see the data), not on the server's network.
func surgeable(p Pod) bool {
	if p.ReplicaOf != "" || p.Replicas > 1 || p.Surge || p.Desired != DesiredRunning || p.Status.Phase != PhaseRunning ||
		p.Isolation == rt.IsolationVM || (p.Advanced != nil && p.Advanced.HostNetwork) {
		return false
	}
	return len(p.Volumes) == 0
}

// UpdateRolling updates a pod like Update, but a single-copy pod without
// volumes keeps serving: a temporary copy with the old settings starts
// first, the pod restarts with the new ones, the copy follows and goes
// away. The replica manager drives it, so it survives restarts. Returns
// whether the pod restarts. by is checked as in Update.
func (m *Module) UpdateRolling(spec Spec, by *authz.Principal) (*Pod, bool, error) {
	cur, ok := m.Get(spec.Name)
	if !ok {
		return nil, false, api.ErrNotFound
	}
	if !surgeable(cur) || spec.Replicas > 1 {
		return m.Update(spec, by)
	}
	check := spec
	if check.Isolation == "" {
		check.Isolation = cur.Isolation
	}
	if err := check.Normalize(); err != nil {
		return nil, false, err
	}
	if err := m.checkProject(&check); err != nil {
		return nil, false, err
	}
	inheritSecretScopes(&cur, &check)
	// Checked now: the pending settings are applied later as Cloudify's own.
	if err := m.checkSpec(by, &cur, &check); err != nil {
		return nil, false, err
	}
	np := cur
	check.apply(&np)
	if !runtimeChanged(&cur, &np) || len(np.Volumes) > 0 {
		return m.Update(spec, by)
	}
	if err := m.checkQuotas(np, &cur); err != nil {
		return nil, false, err
	}
	if _, err := m.pods.PatchLive(cur.Name, map[string]any{"replicas": 2, "surge": true, "pending": check, "surgeAt": time.Now().Unix()}); err != nil {
		return nil, false, err
	}
	m.Kick()
	return &cur, true, nil
}

// advanceSurge moves a zero-downtime update along (leader only). It returns
// true when it changed something.
func (m *Module) advanceSurge(orig Pod, copies []Pod, now time.Time) bool {
	copyName := ReplicaName(orig.Name, 2)
	var cp *Pod
	for i := range copies {
		if copies[i].Name == copyName {
			cp = &copies[i]
		}
	}
	timedOut := now.Unix()-orig.SurgeAt > int64(surgeTimeout/time.Second)
	if orig.Pending != nil {
		// Step 1: a copy with the current settings must serve first.
		if !timedOut && (cp == nil || !m.ready(*cp, now) || sharedSpec(*cp) != sharedSpec(orig)) {
			return false
		}
		// Step 2: the pod takes its new settings (and restarts).
		spec := *orig.Pending
		spec.Replicas = 2
		if _, _, err := m.Update(spec, System); err != nil {
			m.log.Warn("zero-downtime update", "pod", orig.Name, "err", err)
		}
		_, _ = m.pods.PatchLive(orig.Name, map[string]any{"pending": nil})
		return true
	}
	// Step 3 (reconcileOne rolls the copy once the pod serves again), then
	// step 4: back to one copy.
	done := cp == nil || (m.ready(orig, now) && m.ready(*cp, now) && sharedSpec(*cp) == sharedSpec(orig))
	if done || timedOut {
		_, _ = m.pods.PatchLive(orig.Name, map[string]any{"replicas": 0, "surge": false, "surgeAt": 0})
		return true
	}
	return false
}

// rebalance moves one copy (without volumes of its own, whose data would
// stay behind) from the server with the most instances of the pod to one
// with at least two fewer. It returns true when it moved one.
func (m *Module) rebalance(orig Pod, copies []Pod, now time.Time) bool {
	if orig.Desired != DesiredRunning || len(orig.Volumes) > 0 || len(copies) == 0 {
		return false
	}
	insts := append([]Pod{orig}, copies...)
	count := map[string]int{}
	for _, in := range insts {
		count[in.Node]++
	}
	target := m.placeReplica(orig, insts, now)
	if target == "" {
		return false
	}
	var mover *Pod
	for i := range copies {
		c := &copies[i]
		if count[c.Node]-count[target] >= 2 && (mover == nil || count[c.Node] > count[mover.Node]) {
			mover = c
		}
	}
	if mover == nil {
		return false
	}
	from := mover.Node
	mover.Node = target
	mover.Generation = int64(m.c.Store.Clock().Now())
	mover.Status = Status{Phase: PhasePending, UpdatedAt: time.Now().UTC(), Message: "moved to spread the copies"}
	mover.UpdatedAt = time.Now().UTC()
	if err := m.pods.Put(mover.Name, *mover); err != nil {
		return false
	}
	m.log.Info("copy moved to spread out", "pod", orig.Name, "copy", mover.Name, "from", from, "to", target)
	return true
}
