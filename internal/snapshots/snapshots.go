// Package snapshots takes scheduled or manual snapshots of pod volumes (and
// VM disks), copies them to peer nodes, and restores a pod onto any node that
// holds a copy — which is how a pod survives the loss of its server.
package snapshots

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/klauspost/compress/zstd"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/store"
)

// Snapshot is the replicated snapshot record.
type Snapshot struct {
	ID        string            `json:"id"`
	Pod       string            `json:"pod"`
	Node      string            `json:"node"`
	CreatedAt time.Time         `json:"createdAt"`
	Size      int64             `json:"size"`
	SHA256    string            `json:"sha256"`
	Locations []string          `json:"locations"`
	Spec      json.RawMessage   `json:"spec"`
	Secrets   []json.RawMessage `json:"secrets,omitempty"` // sealed pod secrets (opaque)
	Reason    string            `json:"reason"`
	Isolation string            `json:"isolation"`
}

// Module implements core.Module.
type Module struct {
	c        *core.Core
	log      *slog.Logger
	col      store.Collection[Snapshot]
	moves    store.Collection[Move]
	drains   store.Collection[Drain]
	replicas store.Collection[Replica]
	pods     *pods.Module
	nodes    *nodes.Module
	cluster  *cluster.Module
	dir      string
	podDir   string
	repDir   string
	// prefetched: images pulled for replicas held here (image -> time).
	prefetched sync.Map
	repFails   sync.Map // pod -> failed replication cycles in a row
	repFailing sync.Map // pods alerted as failing
	mu         sync.Map // pod -> *sync.Mutex
	cancel     context.CancelFunc
}

// New returns the module.
func New() *Module { return &Module{} }

func (m *Module) Name() string { return "snapshots" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "snapshots")
	m.col = store.NewCollection[Snapshot](c.Store, "snapshots")
	m.moves = store.NewCollection[Move](c.Store, "moves")
	m.drains = store.NewCollection[Drain](c.Store, "drains")
	m.replicas = store.NewCollection[Replica](c.Store, "replicas")
	m.pods, _ = c.Module("pods").(*pods.Module)
	m.nodes, _ = c.Module("nodes").(*nodes.Module)
	m.cluster, _ = c.Module("cluster").(*cluster.Module)
	if m.pods == nil || m.nodes == nil {
		return errors.New("snapshots: pods and nodes modules required")
	}
	m.pods.DataCopier = m
	m.dir = c.Cfg.DataPath("snapshots")
	m.podDir = c.Cfg.DataPath("pods")
	m.repDir = c.Cfg.DataPath("replication")
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	go m.loop(ctx)
	go m.replicaLoop(ctx)
	go m.failoverLoop(ctx)
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	return nil
}

func (m *Module) lock(pod string) *sync.Mutex {
	v, _ := m.mu.LoadOrStore(pod, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// path is where a snapshot archive is kept. Pod and id also arrive from
// peers and from records, so both must be names (as every pod and snapshot
// id is): nothing else may lead the path out of the snapshot folder.
func (m *Module) path(pod, id string) (string, error) {
	if !api.ValidName(pod) || !api.ValidName(id) {
		return "", errBadSnapshot
	}
	return filepath.Join(m.dir, pod, id+".tar.zst"), nil
}

var errBadSnapshot = errors.New("invalid pod name or snapshot id")

// podPath is a pod's folder on this server, for a pod name only.
func (m *Module) podPath(pod string) (string, error) {
	if !api.ValidName(pod) {
		return "", errBadSnapshot
	}
	return filepath.Join(m.podDir, pod), nil
}

// List returns a pod's snapshots, newest first.
func (m *Module) List(pod string) []Snapshot {
	l, _ := m.col.FindBy("pod", pod)
	sort.Slice(l, func(i, j int) bool { return l[i].CreatedAt.After(l[j].CreatedAt) })
	return l
}

// ---- taking snapshots ----

type manifest struct {
	Pod       string    `json:"pod"`
	CreatedAt time.Time `json:"createdAt"`
	Isolation string    `json:"isolation"`
}

// Take snapshots a local pod and replicates it per policy.
func (m *Module) Take(ctx context.Context, podName, reason string) (*Snapshot, error) {
	return m.take(ctx, podName, reason, true, false)
}

// TakeLocal takes a snapshot that stays on this server (moves and copies
// fetch it themselves). With pause, a running container is frozen while its
// volumes are read, so the copy is consistent (like a power cut, which
// databases recover from).
func (m *Module) TakeLocal(ctx context.Context, podName, reason string, pause bool) (*Snapshot, error) {
	return m.take(ctx, podName, reason, false, pause)
}

func (m *Module) take(ctx context.Context, podName, reason string, replicate, pause bool) (*Snapshot, error) {
	if !api.ValidName(podName) {
		return nil, api.ErrNotFound // no pod has such a name
	}
	p, ok := m.pods.Get(podName)
	if !ok {
		return nil, api.ErrNotFound
	}
	if p.Node != m.c.NodeID {
		return nil, api.E(http.StatusMisdirectedRequest, "wrong_node", "snapshots are taken on the pod's node")
	}
	lk := m.lock(podName)
	lk.Lock()
	defer lk.Unlock()
	id := ids.Sortable()
	dst, err := m.path(podName, id)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return nil, err
	}
	f, err := os.Create(dst + ".part")
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	zw, _ := zstd.NewWriter(io.MultiWriter(f, h), zstd.WithEncoderLevel(zstd.SpeedDefault))
	tw := tar.NewWriter(zw)
	fail := func(err error) (*Snapshot, error) {
		tw.Close()
		zw.Close()
		f.Close()
		os.Remove(dst + ".part")
		return nil, err
	}
	mb, _ := json.Marshal(manifest{Pod: podName, CreatedAt: time.Now().UTC(), Isolation: p.Isolation})
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(mb)), ModTime: time.Now()}); err != nil {
		return fail(err)
	}
	_, _ = tw.Write(mb)
	base, err := m.podPath(podName)
	if err != nil {
		return fail(err)
	}
	if pause && p.Isolation != rt.IsolationVM && p.Status.Phase == pods.PhaseRunning {
		if pr, ok := m.pods.Pauser(p.Isolation); ok {
			if err := pr.Pause(ctx, podName); err == nil {
				defer func() { _ = pr.Resume(context.Background(), podName) }()
			}
		}
	}
	for _, v := range p.Volumes {
		if v.From != "" {
			continue // a shared volume belongs to the pod that owns it
		}
		if err := addTree(tw, filepath.Join(base, "volumes", v.Name), "volumes/"+v.Name); err != nil {
			return fail(fmt.Errorf("volume %s: %w", v.Name, err))
		}
	}
	if p.Isolation == rt.IsolationVM {
		resume := m.pauseVM(podName)
		err := addFile(tw, filepath.Join(base, "vm", "disk.qcow2"), "vm/disk.qcow2")
		resume()
		if err != nil {
			return fail(fmt.Errorf("vm disk: %w", err))
		}
	}
	if err := tw.Close(); err != nil {
		return fail(err)
	}
	if err := zw.Close(); err != nil {
		return fail(err)
	}
	st, _ := f.Stat()
	f.Close()
	if err := os.Rename(dst+".part", dst); err != nil {
		return nil, err
	}
	spec := p
	spec.Status = pods.Status{}
	sb, _ := json.Marshal(spec)
	snap := Snapshot{ID: id, Pod: podName, Node: m.c.NodeID, CreatedAt: time.Now().UTC(), Size: st.Size(), SHA256: hex.EncodeToString(h.Sum(nil)),
		Locations: []string{m.c.NodeID}, Spec: sb, Reason: reason, Isolation: p.Isolation}
	if l, err := m.c.Store.FindBy("local.secrets", "target", podName); err == nil {
		for _, d := range l {
			snap.Secrets = append(snap.Secrets, d.JSON)
		}
	}
	if err := m.col.Put(id, snap); err != nil {
		return nil, err
	}
	m.log.Info("snapshot taken", "pod", podName, "id", id, "size", st.Size())
	if replicate {
		m.replicate(ctx, &snap, policy(p).Copies)
		m.prune(ctx, podName, policy(p).Keep)
	}
	return &snap, nil
}

func policy(p pods.Pod) pods.SnapshotPolicy {
	pol := pods.SnapshotPolicy{IntervalHours: 24, Keep: 7, Copies: 1}
	if p.Snapshots != nil {
		pol.Enabled = p.Snapshots.Enabled
		if p.Snapshots.IntervalHours > 0 {
			pol.IntervalHours = p.Snapshots.IntervalHours
		}
		if p.Snapshots.Keep > 0 {
			pol.Keep = p.Snapshots.Keep
		}
		if p.Snapshots.Copies > 0 {
			pol.Copies = p.Snapshots.Copies
		}
	}
	return pol
}

// addTree adds a volume to the archive. The pod may change its volume while
// it is read (swap a folder for a link to / mid-walk), so the walk and every
// open go through an os.Root of the volume: nothing outside it is read.
func addTree(tw *tar.Writer, dir, prefix string) error {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.FromSlash(p)
		name := prefix
		if p != "." {
			name = prefix + "/" + p
		}
		fi, err := root.Lstat(rel)
		if err != nil {
			return err
		}
		var f *os.File
		if fi.Mode().IsRegular() {
			if f, err = root.Open(rel); err != nil {
				return err
			}
			defer f.Close()
			// Describe what was opened (it may have changed since the walk).
			if fi, err = f.Stat(); err != nil {
				return err
			}
			if !fi.Mode().IsRegular() {
				return nil
			}
		}
		link := ""
		if fi.Mode()&os.ModeSymlink != 0 {
			link, _ = root.Readlink(rel)
		}
		hdr, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return err
		}
		hdr.Name = name
		if fi.IsDir() {
			hdr.Name += "/"
		}
		setOwner(hdr, fi)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if f != nil {
			// Exactly the size in the header, even if the file grows meanwhile.
			n, err := io.CopyN(tw, f, hdr.Size)
			if errors.Is(err, io.EOF) {
				_, err = io.CopyN(tw, zeros{}, hdr.Size-n) // it shrank: pad
			}
			return err
		}
		return nil
	})
}

// zeros reads as an endless run of zero bytes.
type zeros struct{}

func (zeros) Read(b []byte) (int, error) {
	clear(b)
	return len(b), nil
}

func addFile(tw *tar.Writer, src, name string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, _ := f.Stat()
	hdr, _ := tar.FileInfoHeader(fi, "")
	hdr.Name = name
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

// pauseVM freezes a running VM via QMP for a consistent disk copy.
func (m *Module) pauseVM(pod string) func() {
	sock := filepath.Join(m.podDir, pod, "vm", "qmp.sock")
	if qmp(sock, "stop") != nil {
		return func() {}
	}
	return func() { _ = qmp(sock, "cont") }
}

// replicate pushes the archive to up to n connected peers.
func (m *Module) replicate(ctx context.Context, s *Snapshot, n int) {
	if m.cluster == nil || n <= 0 {
		return
	}
	pushed := 0
	for _, node := range m.nodes.List() {
		if pushed >= n {
			break
		}
		if node.ID == m.c.NodeID || node.Removed || !m.cluster.Connected(node.ID) {
			continue
		}
		p, err := m.path(s.Pod, s.ID)
		if err != nil {
			return
		}
		f, err := os.Open(p)
		if err != nil {
			return
		}
		resp, err := m.cluster.PeerDo(ctx, node.ID, http.MethodPut, "/peer/snapshots/"+s.ID+"?pod="+s.Pod+"&sha256="+s.SHA256, f)
		f.Close()
		if err != nil {
			m.log.Warn("snapshot copy failed", "peer", node.Name, "err", err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			m.log.Warn("snapshot copy refused", "peer", node.Name, "status", resp.StatusCode)
			continue
		}
		s.Locations = append(s.Locations, node.ID)
		pushed++
	}
	_ = m.col.Patch(s.ID, map[string]any{"locations": s.Locations})
}

// prune keeps the newest keep snapshots of a pod.
func (m *Module) prune(ctx context.Context, pod string, keep int) {
	l := m.List(pod)
	for i, s := range l {
		if i < keep {
			continue
		}
		m.deleteSnapshot(ctx, s)
	}
}

func (m *Module) deleteSnapshot(ctx context.Context, s Snapshot) {
	for _, loc := range s.Locations {
		if loc == m.c.NodeID {
			if p, err := m.path(s.Pod, s.ID); err == nil {
				_ = os.Remove(p)
			}
		} else if m.cluster != nil {
			if resp, err := m.cluster.PeerDo(ctx, loc, http.MethodDelete, "/peer/snapshots/"+s.ID+"?pod="+s.Pod, nil); err == nil {
				resp.Body.Close()
			}
		}
	}
	_ = m.col.Delete(s.ID)
}

// loop runs scheduled snapshots for local pods.
func (m *Module) loop(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for _, p := range m.pods.List() {
			if p.Node != m.c.NodeID {
				continue
			}
			pol := policy(p)
			if !pol.Enabled {
				continue
			}
			last := time.Time{}
			if l := m.List(p.Name); len(l) > 0 {
				last = l[0].CreatedAt
			}
			if time.Since(last) >= time.Duration(pol.IntervalHours)*time.Hour {
				if _, err := m.Take(ctx, p.Name, "scheduled"); err != nil {
					m.log.Warn("scheduled snapshot failed", "pod", p.Name, "err", err)
				}
			}
		}
	}
}

// ---- restore ----

// Restore recreates pod from snapshot on this node.
func (m *Module) Restore(ctx context.Context, snapID string) (*pods.Pod, error) {
	s, ok, _ := m.col.Get(snapID)
	if !ok {
		return nil, api.ErrNotFound
	}
	spec, err := m.prepare(ctx, s)
	if err != nil {
		return nil, err
	}
	// Restoring a pod that lived on another server: bring its history along
	// when that server still answers.
	if cur, ok := m.pods.Get(s.Pod); ok && cur.Node != "" && cur.Node != m.c.NodeID {
		hctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		m.pullHistory(hctx, s.Pod, cur.Node)
		cancel()
	}
	if err := m.activate(&spec, pods.DesiredRunning, "restored from snapshot "+s.ID); err != nil {
		return nil, err
	}
	// Running pods that borrow this pod's volumes still mount the replaced
	// directories; restart them so they see the restored data.
	for _, p := range m.pods.List() {
		if p.Node != m.c.NodeID || p.Desired != pods.DesiredRunning {
			continue
		}
		for _, v := range p.Volumes {
			if v.From == s.Pod {
				_ = m.pods.Act(p.Name, "restart")
				break
			}
		}
	}
	m.log.Info("pod restored", "pod", s.Pod, "snapshot", s.ID)
	return &spec, nil
}

// prepare fetches a snapshot and unpacks it into the pod's directory here,
// stopping the pod first when it runs here (an in-place restore).
func (m *Module) prepare(ctx context.Context, s Snapshot) (pods.Pod, error) {
	var spec pods.Pod
	// The record may come from the server a pod moves from: its names lead
	// into this server's folders, so they must be names.
	if !api.ValidName(s.Pod) || !api.ValidName(s.ID) {
		return spec, errBadSnapshot
	}
	if err := json.Unmarshal(s.Spec, &spec); err != nil {
		return spec, err
	}
	if spec.Name != s.Pod {
		return spec, fmt.Errorf("snapshot %s holds the spec of %q, not of %s", s.ID, spec.Name, s.Pod)
	}
	for _, v := range spec.Volumes {
		if v.From == "" && !api.ValidName(v.Name) {
			return spec, fmt.Errorf("snapshot %s: invalid volume name %q", s.ID, v.Name)
		}
	}
	lk := m.lock(s.Pod)
	lk.Lock()
	defer lk.Unlock()
	if err := m.ensureLocal(ctx, &s); err != nil {
		return spec, err
	}
	cur, exists := m.pods.Get(s.Pod)
	if exists && cur.Node == m.c.NodeID {
		if err := m.pods.SetDesired(s.Pod, pods.DesiredStopped); err != nil {
			return spec, err
		}
		m.pods.WaitStopped(ctx, s.Pod, 90*time.Second)
	}
	base, err := m.podPath(s.Pod)
	if err != nil {
		return spec, err
	}
	for _, v := range spec.Volumes {
		if v.From == "" && api.ValidName(v.Name) { // checked above; kept next to the removal
			_ = os.RemoveAll(filepath.Join(base, "volumes", v.Name))
		}
	}
	if s.Isolation == rt.IsolationVM {
		_ = os.Remove(filepath.Join(base, "vm", "disk.qcow2"))
	}
	archive, err := m.path(s.Pod, s.ID)
	if err != nil {
		return spec, err
	}
	if err := extract(archive, base); err != nil {
		return spec, fmt.Errorf("extract: %w", err)
	}
	for _, raw := range s.Secrets {
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			if id, _ := doc["id"].(string); id != "" {
				_ = m.c.Store.Put("local.secrets", id, doc)
			}
		}
	}
	return spec, nil
}

// activate assigns a prepared pod to this server.
func (m *Module) activate(spec *pods.Pod, desired, message string) error {
	spec.Node = m.c.NodeID
	spec.Desired = desired
	spec.Generation = int64(m.c.Store.Clock().Now())
	spec.Status = pods.Status{Phase: pods.PhasePending, UpdatedAt: time.Now().UTC(), Message: message}
	spec.UpdatedAt = time.Now().UTC()
	return m.pods.Restore(*spec)
}

// HistoryPuller is a module that keeps per-pod history on the pod's server
// (logs, metrics) and can copy it from another server.
type HistoryPuller interface {
	PullPodHistory(ctx context.Context, pod, from string) error
}

// pullHistory copies a pod's logs and metrics from another server; failures
// only cost history, so they are logged.
func (m *Module) pullHistory(ctx context.Context, pod, from string) {
	for _, mod := range m.c.Modules() {
		if hp, ok := mod.(HistoryPuller); ok {
			if err := hp.PullPodHistory(ctx, pod, from); err != nil {
				m.log.Warn("copy pod history", "pod", pod, "from", from, "module", mod.Name(), "err", err)
			}
		}
	}
}

// ensureLocal fetches the archive from a peer if this node lacks a copy.
func (m *Module) ensureLocal(ctx context.Context, s *Snapshot) error {
	p, err := m.path(s.Pod, s.ID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	if m.cluster == nil {
		return errors.New("snapshot not available on this node")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	var lastErr error = errors.New("no reachable node holds this snapshot")
	for _, loc := range s.Locations {
		if loc == m.c.NodeID {
			continue
		}
		resp, err := m.cluster.PeerDo(ctx, loc, http.MethodGet, "/peer/snapshots/"+s.ID+"?pod="+s.Pod, nil)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			lastErr = fmt.Errorf("peer returned %d", resp.StatusCode)
			continue
		}
		err = writeVerified(p, resp.Body, s.SHA256)
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		s.Locations = append(s.Locations, m.c.NodeID)
		_ = m.col.Patch(s.ID, map[string]any{"locations": s.Locations})
		return nil
	}
	return lastErr
}

func writeVerified(dst string, r io.Reader, want string) error {
	f, err := os.Create(dst + ".part")
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), r); err != nil {
		f.Close()
		os.Remove(dst + ".part")
		return err
	}
	f.Close()
	if want != "" && hex.EncodeToString(h.Sum(nil)) != want {
		os.Remove(dst + ".part")
		return errors.New("snapshot checksum mismatch")
	}
	return os.Rename(dst+".part", dst)
}

func extract(archive, base string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return err
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return err
	}
	// The archive holds the pod's links: writes go through a root so no
	// entry can be written through one of them to outside the pod's folder.
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Name == "manifest.json" {
			continue
		}
		name := filepath.FromSlash(strings.TrimSuffix(hdr.Name, "/"))
		if !filepath.IsLocal(name) {
			return fmt.Errorf("unsafe path in archive: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, os.FileMode(hdr.Mode)&0o7777|0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				return err
			}
			if fi, err := root.Lstat(name); err == nil && !fi.IsDir() {
				_ = root.Remove(name) // replace, never write through a link
			}
			out, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0o7777)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			out.Close()
		case tar.TypeSymlink:
			_ = root.MkdirAll(filepath.Dir(name), 0o755)
			_ = root.Symlink(hdr.Linkname, name)
		default:
			continue
		}
		lchown(root, name, hdr.Uid, hdr.Gid)
	}
}

// ---- API ----

func podRes(r *http.Request) string { return "pod:" + chi.URLParam(r, "id") }

func (m *Module) Routes(r chi.Router) {
	r.Route("/pods/{id}/snapshots", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.With(authz.Require(pods.ActView, podRes)).Get("/", api.Handler(m.handleList))
		r.With(authz.Require(pods.ActManage, podRes)).Post("/", api.Handler(m.handleTake))
	})
	r.With(authz.Authenticated, authz.Require(pods.ActManage, podRes)).Post("/pods/{id}/restore", api.Handler(m.handleRestore))
	r.With(authz.Authenticated).Delete("/snapshots/{snap}", api.Handler(m.handleDelete))
	m.moveRoutes(r)
	m.drainRoutes(r)
	m.replicaRoutes(r)
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	out := m.List(pod)
	if out == nil {
		out = []Snapshot{}
	}
	type view struct {
		Snapshot
		Spec    any `json:"spec,omitempty"`
		Secrets any `json:"secrets,omitempty"`
	}
	vs := make([]view, 0, len(out))
	for _, s := range out {
		vs = append(vs, view{Snapshot: s})
	}
	var pol any
	if p, ok := m.pods.Get(pod); ok {
		pol = policy(p)
	}
	api.OK(w, map[string]any{"snapshots": vs, "policy": pol})
	return nil
}

func (m *Module) handleTake(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	p, ok := m.pods.Get(pod)
	if !ok {
		return api.ErrNotFound
	}
	if p.Node != m.c.NodeID {
		if m.pods.Forwarder == nil {
			return api.E(http.StatusServiceUnavailable, "node_unreachable", "pod's node unreachable")
		}
		m.pods.Forwarder.Forward(w, r, p.Node)
		return nil
	}
	s, err := m.Take(r.Context(), pod, "manual")
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusCreated, map[string]any{"snapshot": s})
	return nil
}

func (m *Module) handleRestore(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Snapshot string `json:"snapshot"`
		Node     string `json:"node"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	pod := chi.URLParam(r, "id")
	if in.Snapshot == "" {
		if l := m.List(pod); len(l) > 0 {
			in.Snapshot = l[0].ID
		} else {
			return api.BadRequest("this pod has no snapshots")
		}
	}
	s, ok, _ := m.col.Get(in.Snapshot)
	if !ok || s.Pod != pod {
		return api.ErrNotFound
	}
	target := in.Node
	if target == "" {
		target = m.pickTarget(s)
	} else if n, ok := m.nodes.Get(target); ok {
		target = n.ID
	} else {
		for _, n := range m.nodes.List() {
			if strings.EqualFold(n.Name, in.Node) {
				target = n.ID
			}
		}
	}
	if target == "" {
		return api.E(http.StatusConflict, "no_target", "no online node can restore this snapshot")
	}
	if target != m.c.NodeID {
		if m.pods.Forwarder == nil {
			return api.E(http.StatusServiceUnavailable, "node_unreachable", "target node unreachable")
		}
		// Re-encode with the chosen node so the target restores locally.
		r.Body = io.NopCloser(strings.NewReader(fmt.Sprintf(`{"snapshot":%q,"node":%q}`, in.Snapshot, target)))
		r.ContentLength = -1
		m.pods.Forwarder.Forward(w, r, target)
		return nil
	}
	p, err := m.Restore(r.Context(), in.Snapshot)
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"pod": m.pods.ViewOf(*p)})
	return nil
}

// pickTarget prefers an online node that already holds a copy, avoiding an
// offline current node; falls back to this node.
func (m *Module) pickTarget(s Snapshot) string {
	cur, _ := m.pods.Get(s.Pod)
	now := time.Now()
	online := func(id string) bool {
		if id == m.c.NodeID {
			return true
		}
		n, ok := m.nodes.Get(id)
		return ok && !n.Removed && (n.Online(now) || (m.cluster != nil && m.cluster.Connected(id)))
	}
	if cur.Node != "" && online(cur.Node) {
		return cur.Node
	}
	for _, loc := range s.Locations {
		if online(loc) {
			return loc
		}
	}
	return m.c.NodeID
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) error {
	s, ok, _ := m.col.Get(chi.URLParam(r, "snap"))
	if !ok {
		return api.ErrNotFound
	}
	if !authz.From(r.Context()).Can(pods.ActManage, "pod:"+s.Pod) {
		return api.ErrForbidden
	}
	m.deleteSnapshot(r.Context(), s)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// PeerRoutes stores/serves archive copies for other nodes.
func (m *Module) PeerRoutes(r chi.Router) {
	m.movePeerRoutes(r)
	m.copyPeerRoutes(r)
	m.replicaPeerRoutes(r)
	m.failoverPeerRoutes(r)
	r.Put("/peer/snapshots/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, err := m.path(r.URL.Query().Get("pod"), chi.URLParam(r, "id"))
		if err != nil {
			http.Error(w, "bad pod", 400)
			return
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if err := writeVerified(p, r.Body, r.URL.Query().Get("sha256")); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	r.Get("/peer/snapshots/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, err := m.path(r.URL.Query().Get("pod"), chi.URLParam(r, "id"))
		if err != nil {
			http.Error(w, "bad pod", 400)
			return
		}
		http.ServeFile(w, r, p)
	})
	r.Delete("/peer/snapshots/{id}", func(w http.ResponseWriter, r *http.Request) {
		// Answers OK either way, as before: the caller only cleans up.
		if p, err := m.path(r.URL.Query().Get("pod"), chi.URLParam(r, "id")); err == nil {
			_ = os.Remove(p)
		}
		w.WriteHeader(http.StatusOK)
	})
}
