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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/klauspost/compress/zstd"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Replica is the replicated record of a pod's continuous replication: the
// policy (set by people) and the state of the last cycle (set by the pod's
// server). Fields are patched separately so the two never overwrite each
// other.
type Replica struct {
	Pod          string `json:"pod"`
	Enabled      bool   `json:"enabled"`
	Target       string `json:"target,omitempty"` // server chosen by the user; "" picks one
	EveryMinutes int    `json:"everyMinutes,omitempty"`
	// Failover: restart the pod from its replica when its server is gone (4.4).
	Failover bool `json:"failover,omitempty"`

	Holder   string    `json:"holder,omitempty"` // server holding the copy
	Source   string    `json:"source,omitempty"` // server it was copied from
	Gen      int64     `json:"gen,omitempty"`
	SyncedAt time.Time `json:"syncedAt,omitzero"` // the moment the copy shows
	Size     int64     `json:"size,omitempty"`
	Sent     int64     `json:"sent,omitempty"`
	TookMs   int64     `json:"tookMs,omitempty"`
	PauseMs  int64     `json:"pauseMs,omitempty"`
	Error    string    `json:"error,omitempty"`
	ErrorAt  time.Time `json:"errorAt,omitzero"`
}

// DefaultReplicaMinutes is the default time between replication cycles.
const DefaultReplicaMinutes = 5

func (r Replica) every() time.Duration {
	if r.EveryMinutes > 0 {
		return time.Duration(r.EveryMinutes) * time.Minute
	}
	return DefaultReplicaMinutes * time.Minute
}

// replicaTick is how often servers look for replication work (shortened in tests).
var replicaTick = 20 * time.Second

func (m *Module) replicaLoop(ctx context.Context) {
	m.recoverHeld()
	running := sync.Map{}
	t := time.NewTicker(replicaTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		recs, _ := m.replicas.List()
		for _, r := range recs {
			p, ok := m.pods.Get(r.Pod)
			if !ok {
				_ = m.replicas.Delete(r.Pod)
				continue
			}
			if !r.Enabled || p.Node != m.c.NodeID || !m.due(r) {
				continue
			}
			if _, busy := running.LoadOrStore(r.Pod, true); busy {
				continue
			}
			go func(p pods.Pod, r Replica) {
				defer running.Delete(p.Name)
				_ = m.SyncReplica(ctx, p.Name)
			}(p, r)
		}
		m.gcHeld(recs)
	}
}

func (m *Module) due(r Replica) bool {
	now := time.Now()
	if !r.ErrorAt.IsZero() && r.ErrorAt.After(r.SyncedAt) && now.Sub(r.ErrorAt) < time.Minute {
		return false // back off a minute after a failure
	}
	return now.Sub(r.SyncedAt) >= r.every()
}

// gcHeld drops held copies nobody needs: the pod is gone, replication is off,
// the pod runs here now, or another server holds a newer copy.
func (m *Module) gcHeld(recs []Replica) {
	byPod := map[string]Replica{}
	for _, r := range recs {
		byPod[r.Pod] = r
	}
	ents, _ := os.ReadDir(filepath.Join(m.repDir, "held"))
	for _, e := range ents {
		name := e.Name()
		r, ok := byPod[name]
		p, exists := m.pods.Get(name)
		meta, _ := m.heldMeta(name)
		drop := !ok || !r.Enabled || !exists || (p.Node == m.c.NodeID && m.reachable(p.Node))
		if !drop && r.Holder != m.c.NodeID && r.SyncedAt.After(meta.TakenAt.Add(time.Minute)) {
			drop = true
		}
		if drop {
			if fi, err := os.Stat(filepath.Join(m.repDir, "held", name)); err == nil && time.Since(fi.ModTime()) < 10*time.Minute && ok && r.Enabled {
				continue // just written: the record may lag behind
			}
			m.log.Info("dropping replica", "pod", name)
			_ = m.dropReplica(name)
		}
	}
	// Source manifests of pods that no longer replicate from here.
	srcs, _ := os.ReadDir(filepath.Join(m.repDir, "src"))
	for _, e := range srcs {
		name := strings.TrimSuffix(e.Name(), ".gob")
		r, ok := byPod[name]
		p, exists := m.pods.Get(name)
		if !ok || !r.Enabled || !exists || p.Node != m.c.NodeID {
			_ = os.Remove(filepath.Join(m.repDir, "src", e.Name()))
		}
	}
}

// pickHolder chooses the server to copy to: the user's choice, else the
// current holder, else the online server with the most free disk.
func (m *Module) pickHolder(p pods.Pod, r Replica) (string, error) {
	ok := func(id string) bool {
		n, found := m.nodes.Get(id)
		return found && id != p.Node && !n.Removed && n.Has(nodes.FeatureReplication) && m.reachable(id)
	}
	// The chosen server, unless the pod itself now runs there (after a move
	// or a failover): then any other server.
	if n, found := m.resolveNode(r.Target); r.Target != "" && found && n.ID != p.Node {
		if !ok(n.ID) {
			return "", fmt.Errorf("%s is offline", n.Name)
		}
		return n.ID, nil
	} else if r.Target != "" && !found {
		return "", fmt.Errorf("unknown server %q", r.Target)
	}
	if r.Holder != "" && ok(r.Holder) {
		return r.Holder, nil
	}
	best, bestFree := "", -1.0
	for _, n := range m.nodes.List() {
		if n.Cordoned || !ok(n.ID) {
			continue
		}
		free, _ := freeGB(n, m.podDir)
		if free > bestFree {
			best, bestFree = n.ID, free
		}
	}
	if best == "" {
		return "", errors.New("no other server is online to hold a copy")
	}
	return best, nil
}

// replicaRoots are the pod's own volumes, as stream paths.
func replicaRoots(p pods.Pod) []string {
	var roots []string
	for _, v := range p.Volumes {
		if v.From == "" {
			roots = append(roots, "volumes/"+v.Name)
		}
	}
	return roots
}

// SyncReplica runs one replication cycle for a pod on this server.
func (m *Module) SyncReplica(ctx context.Context, pod string) error {
	lk := m.lock("rep:" + pod)
	if !lk.TryLock() {
		return api.E(http.StatusConflict, "busy", "a copy of %s is already being made", pod)
	}
	defer lk.Unlock()
	p, ok := m.pods.Get(pod)
	if !ok {
		return api.ErrNotFound
	}
	r, _, _ := m.replicas.Get(pod)
	err := m.syncReplica(ctx, p, r)
	_, failing := m.repFailing.Load(pod)
	if err != nil {
		m.log.Warn("replication failed", "pod", pod, "err", err)
		_, _ = m.replicas.PatchLive(pod, map[string]any{"error": err.Error(), "errorAt": time.Now().UTC()})
		// Tell people once it fails twice in a row (a single blip is common).
		fails := 1
		if v, ok := m.repFails.Load(pod); ok {
			fails = v.(int) + 1
		}
		m.repFails.Store(pod, fails)
		if fails >= 2 && !failing {
			m.repFailing.Store(pod, true)
			m.c.RaiseAlert(core.Alert{Kind: "replica.failed", Severity: core.SeverityWarning, Key: "replica:" + pod, Resource: "pod:" + pod, Link: "/pods/" + pod + "?tab=snapshots",
				Title: fmt.Sprintf("%s's volumes are not being copied to another server", pod), Message: err.Error()})
		}
	} else {
		m.repFails.Delete(pod)
		if failing {
			m.repFailing.Delete(pod)
			m.c.RaiseAlert(core.Alert{Kind: "replica.ok", Severity: core.SeverityInfo, Key: "replica:" + pod, Resolved: true, Resource: "pod:" + pod,
				Link: "/pods/" + pod + "?tab=snapshots", Title: fmt.Sprintf("%s's volumes are copied to another server again", pod)})
		}
	}
	return err
}

// errReplicaData marks a failure on the holder's side; the next cycle starts
// over with a full copy.
var errReplicaData = errors.New("replica")

func (m *Module) syncReplica(ctx context.Context, p pods.Pod, r Replica) error {
	if p.Node != m.c.NodeID {
		return errors.New("the pod is on another server")
	}
	if p.Isolation == rt.IsolationVM {
		return errors.New("VM pods cannot be replicated continuously yet; use snapshots")
	}
	holder, err := m.pickHolder(p, r)
	if err != nil {
		return err
	}
	started := time.Now()
	man := m.loadManifest(p.Name)
	if man.Holder != holder {
		man = &repManifest{Holder: holder, Files: map[string]*repEntry{}}
	}
	resp, err := m.cluster.PeerDo(ctx, holder, http.MethodPost, "/peer/replicas/"+p.Name+"/begin?gen="+strconv.FormatInt(man.Gen, 10), nil)
	if err != nil {
		return err
	}
	var begin struct {
		Fresh bool `json:"fresh"`
	}
	err = decodePeer(resp, &begin)
	if err != nil {
		return err
	}
	if begin.Fresh {
		man = &repManifest{Holder: holder, Files: map[string]*repEntry{}}
	}
	pending := man.clone()
	base := filepath.Join(m.podDir, p.Name)
	roots := replicaRoots(p)
	var sent int64
	// Live passes while the pod runs copy the bulk; repeat (up to three) until
	// little changes between passes, so the paused pass is short.
	for i := 0; i < 3; i++ {
		n, err := m.sendPass(ctx, holder, p.Name, base, roots, pending)
		sent += n
		if err != nil {
			m.resetIfData(p.Name, err)
			return err
		}
		if n < 8<<20 {
			break
		}
	}
	// Pass 2 with the pod paused: what changed meanwhile, for a consistent copy.
	var pauseMs int64
	takenAt := time.Now().UTC()
	if p.Status.Phase == pods.PhaseRunning {
		if pr, ok := m.pods.Pauser(p.Isolation); ok {
			if err := pr.Pause(ctx, p.Name); err == nil {
				ps := time.Now()
				n, err := m.sendPass(ctx, holder, p.Name, base, roots, pending)
				_ = pr.Resume(context.Background(), p.Name)
				pauseMs = time.Since(ps).Milliseconds()
				takenAt = ps.UTC()
				sent += n
				if err != nil {
					m.resetIfData(p.Name, err)
					return err
				}
			}
		}
	}
	var size int64
	for _, e := range pending.Files {
		size += e.Size
	}
	spec, _ := json.Marshal(p)
	meta := ReplicaMeta{Pod: p.Name, Source: m.c.NodeID, Gen: pending.Gen + 1, TakenAt: takenAt, Spec: spec, Bytes: size}
	if l, err := m.c.Store.FindBy("local.secrets", "target", p.Name); err == nil {
		for _, d := range l {
			meta.Secrets = append(meta.Secrets, d.JSON)
		}
	}
	body, _ := json.Marshal(meta)
	resp, err = m.cluster.PeerDo(ctx, holder, http.MethodPost, "/peer/replicas/"+p.Name+"/commit", bytes.NewReader(body))
	if err != nil {
		return err
	}
	if err := decodePeer(resp, nil); err != nil {
		m.resetIfData(p.Name, err)
		return err
	}
	pending.Gen = meta.Gen
	if err := m.saveManifest(p.Name, pending); err != nil {
		return err
	}
	_, _ = m.replicas.PatchLive(p.Name, map[string]any{
		"holder": holder, "source": m.c.NodeID, "gen": meta.Gen, "syncedAt": takenAt, "size": size, "sent": sent,
		"tookMs": time.Since(started).Milliseconds(), "pauseMs": pauseMs, "error": "",
	})
	m.log.Debug("replica synced", "pod", p.Name, "holder", holder, "gen", meta.Gen, "sent", sent, "pauseMs", pauseMs)
	return nil
}

func (m *Module) resetIfData(pod string, err error) {
	if errors.Is(err, errReplicaData) {
		_ = os.Remove(m.manifestPath(pod))
	}
}

// sendPass streams one pass of changes to the holder.
func (m *Module) sendPass(ctx context.Context, holder, pod, base string, roots []string, man *repManifest) (int64, error) {
	pr, pw := io.Pipe()
	fw := &frameWriter{}
	go func() {
		zw, err := zstd.NewWriter(pw, zstd.WithEncoderLevel(zstd.SpeedFastest))
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		fw.w = zw
		err = diffPass(base, roots, man, fw)
		if cerr := zw.Close(); err == nil {
			err = cerr
		}
		pw.CloseWithError(err)
	}()
	resp, err := m.cluster.PeerDo(ctx, holder, http.MethodPost, "/peer/replicas/"+pod+"/apply", pr)
	if err != nil {
		pr.CloseWithError(err)
		return fw.sent, err
	}
	return fw.sent, decodePeer(resp, nil)
}

// decodePeer reads a peer reply; a 409 means the holder's copy is unusable.
func decodePeer(resp *http.Response, out any) error {
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errors.New("that server runs an older Cloudify without replication; update it first")
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		msg := strings.TrimSpace(string(b))
		if resp.StatusCode == http.StatusConflict {
			return fmt.Errorf("%w: %s", errReplicaData, msg)
		}
		return errors.New(msg)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// Promote starts a pod from the copy this server holds (its server is gone).
// With force it does so even when the pod's server still answers.
func (m *Module) Promote(ctx context.Context, pod, reason string, force bool) (*pods.Pod, error) {
	if !api.ValidName(pod) {
		return nil, api.E(http.StatusConflict, "no_replica", "this server holds no copy of %s", pod)
	}
	lk := m.lock(pod)
	lk.Lock()
	defer lk.Unlock()
	meta, ok := m.heldMeta(pod)
	if !ok {
		return nil, api.E(http.StatusConflict, "no_replica", "this server holds no copy of %s", pod)
	}
	cur, exists := m.pods.Get(pod)
	if exists && cur.Node == m.c.NodeID {
		return nil, api.E(http.StatusConflict, "already_here", "%s already runs on this server", pod)
	}
	if exists && !force && m.reachable(cur.Node) {
		return nil, api.E(http.StatusConflict, "source_online", "the server running %s is online; move the pod instead", pod)
	}
	var spec pods.Pod
	if exists {
		spec = cur
	} else if err := json.Unmarshal(meta.Spec, &spec); err != nil {
		return nil, err
	}
	base := filepath.Join(m.podDir, pod)
	held := filepath.Join(m.heldDir(pod), "current", "volumes")
	if err := os.MkdirAll(filepath.Join(base, "volumes"), 0o700); err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(held)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range ents {
		dst := filepath.Join(base, "volumes", e.Name())
		_ = os.RemoveAll(dst)
		if err := os.Rename(filepath.Join(held, e.Name()), dst); err != nil {
			return nil, err
		}
	}
	for _, raw := range meta.Secrets {
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			if id, _ := doc["id"].(string); id != "" {
				_ = m.c.Store.Put("local.secrets", id, doc)
			}
		}
	}
	desired := pods.DesiredRunning
	if exists && cur.Desired == pods.DesiredStopped {
		desired = pods.DesiredStopped
	}
	msg := fmt.Sprintf("started from its copy of %s (%s)", meta.TakenAt.Format(time.RFC3339), reason)
	if err := m.activate(&spec, desired, msg); err != nil {
		return nil, err
	}
	_ = m.dropReplica(pod)
	_ = os.Remove(m.manifestPath(pod))
	// The copy chain starts over from here (to another server).
	_, _ = m.replicas.PatchLive(pod, map[string]any{"holder": "", "source": m.c.NodeID, "gen": 0, "syncedAt": time.Time{}, "error": ""})
	m.log.Warn("pod started from its replica", "pod", pod, "takenAt", meta.TakenAt, "reason", reason)
	return &spec, nil
}

// ---- API ----

func (m *Module) replicaRoutes(r chi.Router) {
	r.With(authz.Authenticated).Get("/replication", api.Handler(m.handleListReplicas))
	r.Route("/pods/{id}/replication", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.With(authz.Require(pods.ActView, podRes)).Get("/", api.Handler(m.handleGetReplica))
		r.With(authz.Require(pods.ActManage, podRes)).Put("/", api.Handler(m.handlePutReplica))
		r.With(authz.Require(pods.ActManage, podRes)).Post("/sync", api.Handler(m.handleSyncReplica))
		r.With(authz.Require(pods.ActManage, podRes)).Post("/promote", api.Handler(m.handlePromote))
	})
}

func (m *Module) handleListReplicas(w http.ResponseWriter, r *http.Request) error {
	pr := authz.From(r.Context())
	recs, _ := m.replicas.List()
	out := []Replica{}
	for _, rec := range recs {
		if _, ok := m.pods.Get(rec.Pod); ok && (rec.Enabled || rec.Failover) && pr.Can(pods.ActView, "pod:"+rec.Pod) {
			out = append(out, rec)
		}
	}
	api.OK(w, map[string]any{"replication": out})
	return nil
}

func (m *Module) handleGetReplica(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	if _, ok := m.pods.Get(pod); !ok {
		return api.ErrNotFound
	}
	rec, ok, _ := m.replicas.Get(pod)
	if !ok {
		rec = Replica{Pod: pod}
	}
	api.OK(w, map[string]any{"replication": rec, "defaultEveryMinutes": DefaultReplicaMinutes})
	return nil
}

func (m *Module) handlePutReplica(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Enabled      bool   `json:"enabled"`
		Target       string `json:"target"`
		EveryMinutes int    `json:"everyMinutes"`
		Failover     bool   `json:"failover"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	pod := chi.URLParam(r, "id")
	p, ok := m.pods.Get(pod)
	if !ok {
		return api.ErrNotFound
	}
	if in.Enabled && p.Isolation == rt.IsolationVM {
		return api.BadRequest("VM pods cannot be replicated continuously yet; use snapshots")
	}
	if in.EveryMinutes != 0 && (in.EveryMinutes < 1 || in.EveryMinutes > 24*60) {
		return api.BadRequest("everyMinutes must be 1 to 1440")
	}
	if in.Target != "" {
		n, ok := m.resolveNode(in.Target)
		if !ok || n.Removed {
			return api.BadRequest("unknown server %q", in.Target)
		}
		if n.ID == p.Node {
			return api.BadRequest("%s runs on %s; the copy must be on another server", pod, n.Name)
		}
		in.Target = n.ID
	}
	if statelessPod(p) {
		in.Enabled = false // nothing to copy; failover alone restarts it elsewhere
	} else if in.Failover && !in.Enabled {
		return api.BadRequest("failover of a pod with volumes needs replication")
	}
	if in.Failover && p.Pinned() {
		return api.BadRequest("%s is pinned to its server; unpin it to turn failover on", pod)
	}
	if in.Failover && sharesVolumes(p, m.pods.List()) {
		return api.BadRequest("%s shares volumes with other pods; failover for pods that must stay together is not supported yet", pod)
	}
	f := map[string]any{"pod": pod, "enabled": in.Enabled, "target": in.Target, "everyMinutes": in.EveryMinutes, "failover": in.Failover}
	if err := m.replicas.Patch(pod, f); err != nil {
		return err
	}
	m.c.Audit(r, "pod.replication", "pod:"+pod, f)
	rec, _, _ := m.replicas.Get(pod)
	api.OK(w, map[string]any{"replication": rec})
	return nil
}

// sharesVolumes reports whether a pod borrows volumes or lends them.
func sharesVolumes(p pods.Pod, all []pods.Pod) bool {
	for _, v := range p.Volumes {
		if v.From != "" {
			return true
		}
	}
	for _, q := range all {
		for _, v := range q.Volumes {
			if v.From == p.Name {
				return true
			}
		}
	}
	return false
}

// statelessPod reports whether a pod keeps no data of its own.
func statelessPod(p pods.Pod) bool {
	return p.Isolation != rt.IsolationVM && len(replicaRoots(p)) == 0
}

func (m *Module) handleSyncReplica(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	p, ok := m.pods.Get(pod)
	if !ok {
		return api.ErrNotFound
	}
	if p.Node != m.c.NodeID {
		if !m.reachable(p.Node) || m.pods.Forwarder == nil {
			return api.E(http.StatusConflict, "node_offline", "the server running %s is offline", pod)
		}
		m.pods.Forwarder.Forward(w, r, p.Node)
		return nil
	}
	if rec, ok, _ := m.replicas.Get(pod); !ok || !rec.Enabled {
		return api.BadRequest("replication is off for %s", pod)
	}
	if err := m.SyncReplica(r.Context(), pod); err != nil {
		return err
	}
	rec, _, _ := m.replicas.Get(pod)
	api.OK(w, map[string]any{"replication": rec})
	return nil
}

func (m *Module) handlePromote(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Force bool `json:"force"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	pod := chi.URLParam(r, "id")
	rec, ok, _ := m.replicas.Get(pod)
	if !ok || rec.Holder == "" {
		return api.E(http.StatusConflict, "no_replica", "%s has no copy on another server", pod)
	}
	if rec.Holder != m.c.NodeID {
		if !m.reachable(rec.Holder) || m.pods.Forwarder == nil {
			return api.E(http.StatusConflict, "node_offline", "the server holding the copy is offline")
		}
		m.pods.Forwarder.Forward(w, r, rec.Holder)
		return nil
	}
	p, err := m.Promote(r.Context(), pod, "started by "+authz.From(r.Context()).Username, in.Force)
	if err != nil {
		return err
	}
	m.c.Audit(r, "pod.replica.promote", "pod:"+pod, map[string]any{"force": in.Force})
	api.OK(w, map[string]any{"pod": m.pods.ViewOf(*p)})
	return nil
}

func (m *Module) replicaPeerRoutes(r chi.Router) {
	valid := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		pod := chi.URLParam(r, "pod")
		if !api.ValidName(pod) {
			http.Error(w, "bad pod", http.StatusBadRequest)
			return "", false
		}
		return pod, true
	}
	r.Post("/peer/replicas/{pod}/begin", func(w http.ResponseWriter, r *http.Request) {
		pod, ok := valid(w, r)
		if !ok {
			return
		}
		gen, _ := strconv.ParseInt(r.URL.Query().Get("gen"), 10, 64)
		fresh, err := m.beginReplica(pod, gen)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		api.OK(w, map[string]any{"fresh": fresh})
	})
	r.Post("/peer/replicas/{pod}/apply", func(w http.ResponseWriter, r *http.Request) {
		pod, ok := valid(w, r)
		if !ok {
			return
		}
		if err := m.applyReplica(pod, r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	r.Post("/peer/replicas/{pod}/commit", func(w http.ResponseWriter, r *http.Request) {
		pod, ok := valid(w, r)
		if !ok {
			return
		}
		var meta ReplicaMeta
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&meta); err != nil || meta.Pod != pod {
			http.Error(w, "bad meta", http.StatusBadRequest)
			return
		}
		if err := m.commitReplica(pod, meta); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		go m.prefetchImage(meta.Spec)
		w.WriteHeader(http.StatusOK)
	})
}

// prefetchImage pulls a replicated pod's image on the server holding its
// copy, so a failover does not wait for a download. Images built in the
// cluster are copied to every server by the builds module already.
func (m *Module) prefetchImage(spec json.RawMessage) {
	var p pods.Pod
	if json.Unmarshal(spec, &p) != nil || p.Image == "" || strings.HasPrefix(p.Image, rt.LocalImagePrefix) {
		return
	}
	if t, ok := m.prefetched.Load(p.Image); ok && time.Since(t.(time.Time)) < time.Hour {
		return
	}
	m.prefetched.Store(p.Image, time.Now())
	im, ok := m.pods.ImageRuntime(p.Isolation)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	if d, err := im.ImageDigest(ctx, p.Image); err == nil && d != "" {
		return
	}
	if _, err := im.PullImage(ctx, p.Image, m.pods.Registries); err != nil {
		m.log.Warn("prefetch image for a replica", "pod", p.Name, "image", p.Image, "err", err)
	}
}
