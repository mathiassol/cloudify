package pods

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/podnet"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/store"
	"golang.org/x/crypto/ssh"
)

// Grant actions.
const (
	ActView     = "pods.view"
	ActCreate   = "pods.create"
	ActManage   = "pods.manage"
	ActDelete   = "pods.delete"
	ActLogs     = "pods.logs"
	ActTerminal = "pods.terminal"
	// ActAdvanced allows options that weaken isolation (privileged, host
	// network, devices, capabilities); cluster-wide only.
	ActAdvanced   = "pods.advanced"
	ActFilesRead  = "pods.files.read"
	ActFilesWrite = "pods.files.write"
)

const colPods = "pods"

// localState records what this node materialised, for cleanup after deletes.
type localState struct {
	Name      string `json:"name"`
	Isolation string `json:"isolation"`
	IP        string `json:"ip"`
}

// SecretResolver resolves a pod's secret references (secrets module).
type SecretResolver interface {
	Resolve(ctx context.Context, pod string, refs []SecretRef) (env map[string]string, files map[string][]byte, err error)
}

// DataCopier fills pod dst's own volumes with a consistent copy of src's.
type DataCopier interface {
	CopyData(ctx context.Context, src, dst string) error
}

// Forwarder proxies an API request to the node that owns a pod (cluster module).
type Forwarder interface {
	Forward(w http.ResponseWriter, r *http.Request, nodeID string)
}

// Module implements core.Module.
type Module struct {
	c     *core.Core
	log   *slog.Logger
	pods  store.Collection[Pod]
	local store.Collection[localState]
	ipam  store.Collection[ipLease]
	nodes *nodes.Module

	runtimes map[string]rt.Runtime
	net      *podnet.Network
	netErr   error
	dnsUp    atomic.Bool // the pod name service is listening

	Secrets   SecretResolver
	Forwarder Forwarder
	// RemoteDial reaches a pod port on another server (cluster module).
	RemoteDial func(ctx context.Context, nodeID, network, addr string) (net.Conn, error)
	// DataCopier copies a pod's volume data into another pod on the same
	// server (snapshots module); used to copy environments with data.
	DataCopier DataCopier
	fenced     sync.Map        // pod -> true while fenced (see SetFenced)
	Registries rt.RegistryAuth // registry logins (registries module)
	// LocalImages fetches images built in the cluster from other servers
	// (builds module).
	LocalImages interface {
		Fetch(ctx context.Context, ref string) error
	}
	// AuthorizedKey is injected into VM guests for exec/files.
	AuthorizedKey string

	podDir string
	locks  sync.Map // pod name -> *podLock
	cancel context.CancelFunc
	kick   chan struct{}
	wg     sync.WaitGroup
}

type podLock struct {
	sync.Mutex
	busy     bool
	backoff  time.Time
	failures int
}

// New returns the module.
func New() *Module { return &Module{kick: make(chan struct{}, 1)} }

func (m *Module) Name() string { return "pods" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "pods")
	m.pods = store.NewCollection[Pod](c.Store, colPods)
	m.local = store.NewCollection[localState](c.Store, "local.pods")
	m.ipam = store.NewCollection[ipLease](c.Store, "local.ipam")
	authz.SetParents(m.parents)
	nm, ok := c.Module("nodes").(*nodes.Module)
	if !ok {
		return errors.New("pods: nodes module required")
	}
	m.nodes = nm
	m.podDir = c.Cfg.DataPath("pods")
	m.runtimes = defaultRuntimes(c.Cfg)
	signer, err := loadOrCreateKey(c.Cfg.DataPath("keys", "pod-access.key"))
	if err != nil {
		return fmt.Errorf("pod access key: %w", err)
	}
	m.AuthorizedKey = string(ssh.MarshalAuthorizedKey(signer.PublicKey()))
	if vm, ok := m.runtimes[rt.IsolationVM].(interface{ SetSigner(ssh.Signer) }); ok {
		vm.SetSigner(signer)
	}
	return nil
}

func (m *Module) Grants() []authz.Def {
	return []authz.Def{
		{Action: ActView, Group: "Pods", Label: "View pods", Description: "See pods, status and stats", Kind: "pod"},
		{Action: ActCreate, Group: "Pods", Label: "Create pods", Description: "Create and deploy new pods"},
		{Action: ActManage, Group: "Pods", Label: "Manage pods", Description: "Edit, start, stop and restart pods", Kind: "pod"},
		{Action: ActDelete, Group: "Pods", Label: "Delete pods", Description: "Delete pods and their data", Kind: "pod"},
		{Action: ActLogs, Group: "Pods", Label: "Read logs", Description: "Read pod console output", Kind: "pod"},
		{Action: ActPower, Group: "Pods", Label: "Start and stop", Description: "Start, stop and restart pods (without changing their settings)", Kind: "pod"},
		{Action: ActConsole, Group: "Pods", Label: "Console commands", Description: "Type commands into a game server console (not a shell)", Kind: "pod"},
		{Action: ActTerminal, Group: "Pods", Label: "Terminal & exec", Description: "Open a shell / run commands inside pods (includes SSH)", Kind: "pod"},
		{Action: ActFilesRead, Group: "Pods", Label: "Read files", Description: "Browse and download pod files", Kind: "pod"},
		{Action: ActFilesWrite, Group: "Pods", Label: "Write files", Description: "Upload, edit and delete pod files", Kind: "pod"},
		{Action: ActAdvanced, Group: "Pods", Label: "Advanced container options", Description: "Privileged mode, host network, devices, GPUs and extra capabilities. These reach into the server; give this only to administrators"},
	}
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	m.clearStaleSessions()
	if err := os.MkdirAll(m.podDir, 0o711); err != nil {
		return err
	}
	self, err := m.nodes.Self()
	if err != nil {
		return err
	}
	m.net, err = podnet.New("cfy0", self.Subnet(), "10.89.0.0/16")
	if err != nil {
		return err
	}
	if err := m.net.Ensure(); err != nil {
		m.netErr = err
		m.log.Warn("pod network unavailable; pods will not start on this node", "err", err)
	}
	if m.netErr == nil {
		m.startDNS(ctx)
	}
	m.wg.Add(1)
	go m.loop(ctx)
	go m.healthLoop(ctx)
	go m.replicaLoop(ctx)
	go m.playersLoop(ctx)
	rt.ClusterDial = m.dialService
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	m.wg.Wait()
	return nil
}

// Kick schedules an immediate reconcile pass.
func (m *Module) Kick() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

func (m *Module) loop(ctx context.Context) {
	defer m.wg.Done()
	ch, cancel := m.c.Store.Subscribe()
	defer cancel()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	m.reconcileAll(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-ch:
			if c.Col == colPods {
				m.reconcileAll(ctx)
			}
		case <-m.kick:
			m.reconcileAll(ctx)
		case <-t.C:
			m.reconcileAll(ctx)
		}
	}
}

func (m *Module) lock(name string) *podLock {
	v, _ := m.locks.LoadOrStore(name, &podLock{})
	return v.(*podLock)
}

func (m *Module) reconcileAll(ctx context.Context) {
	all, err := m.pods.List()
	if err != nil {
		m.log.Warn("list pods", "err", err)
		return
	}
	m.syncPeers(all)
	live := map[string]bool{}
	for i := range all {
		p := all[i]
		if p.Node != m.c.NodeID {
			continue
		}
		live[p.Name] = true
		pl := m.lock(p.Name)
		pl.Lock()
		if pl.busy || time.Now().Before(pl.backoff) {
			pl.Unlock()
			continue
		}
		pl.busy = true
		pl.Unlock()
		go func() {
			defer func() { pl.Lock(); pl.busy = false; pl.Unlock() }()
			m.reconcile(ctx, &p, pl)
		}()
	}
	// Clean up pods deleted (or moved) since we materialised them.
	locals, _ := m.local.List()
	for _, ls := range locals {
		if !live[ls.Name] {
			pl := m.lock(ls.Name)
			pl.Lock()
			if pl.busy {
				pl.Unlock()
				continue
			}
			pl.busy = true
			pl.Unlock()
			go func(ls localState) {
				defer func() { pl.Lock(); pl.busy = false; pl.Unlock() }()
				m.cleanup(ctx, ls)
			}(ls)
		}
	}
}

func (m *Module) runtime(iso string) (rt.Runtime, error) {
	r, ok := m.runtimes[iso]
	if !ok {
		return nil, fmt.Errorf("isolation %q not supported on this node", iso)
	}
	return r, nil
}

// reconcile drives one local pod toward its desired state.
func (m *Module) reconcile(ctx context.Context, p *Pod, pl *podLock) {
	r, err := m.runtime(p.Isolation)
	if err != nil {
		m.setStatus(p, Status{Phase: PhaseFailed, Message: err.Error()})
		return
	}
	st, err := r.State(ctx, p.Name)
	if err != nil {
		m.setStatus(p, Status{Phase: PhaseUnknown, Message: err.Error(), IP: p.Status.IP})
		return
	}
	upToDate := st.Generation == p.Generation
	desired, fenced := p.Desired, m.Fenced(p.Name)
	if fenced {
		desired = DesiredStopped
	}
	switch desired {
	case DesiredStopped:
		if st.Phase == rt.PhaseRunning {
			grace := 30 * time.Second
			if fenced {
				grace = 5 * time.Second // another server may start it any moment
			}
			if !fenced {
				m.stopCommand(ctx, r, p)
			}
			if err := r.Stop(ctx, p.Name, grace); err != nil {
				m.setStatus(p, Status{Phase: PhaseFailed, Message: "stop: " + err.Error()})
				return
			}
		}
		if !upToDate && st.Phase != rt.PhaseMissing {
			_ = r.Remove(ctx, p.Name)
		}
		msg := ""
		if fenced {
			msg = "stopped: this server lost contact with the cluster, and the pod may start elsewhere (failover)"
		}
		m.setStatus(p, Status{Phase: PhaseStopped, IP: p.Status.IP, ObservedGeneration: p.Generation, Restarts: p.Status.Restarts, Message: msg})
		return
	default:
		if st.Phase == rt.PhaseRunning && upToDate {
			if !st.StartedAt.IsZero() && time.Since(st.StartedAt) > time.Minute || p.Status.StartedAt != nil && time.Since(*p.Status.StartedAt) > time.Minute {
				pl.Lock()
				pl.failures = 0
				pl.Unlock()
			}
			started := p.Status.StartedAt
			if p.Status.Phase != PhaseRunning || started == nil {
				now := time.Now().UTC()
				started = &now
			}
			m.setStatus(p, Status{Phase: PhaseRunning, IP: p.Status.IP, StartedAt: started, ObservedGeneration: p.Generation, Restarts: p.Status.Restarts})
			return
		}
		restarts, lastExit := p.Status.Restarts, 0
		if st.Phase == rt.PhaseExited && upToDate {
			lastExit = st.ExitCode
			if p.Restart == RestartNever || (p.Restart == RestartOnFailure && st.ExitCode == 0) {
				m.setStatus(p, Status{Phase: PhaseExited, ExitCode: st.ExitCode, IP: p.Status.IP, ObservedGeneration: p.Generation, Restarts: restarts,
					Message: fmt.Sprintf("exited with code %d", st.ExitCode)})
				return
			}
			// Crash loop protection: exponential backoff between restarts.
			// The next restart is delayed by reconcileAll honouring pl.backoff.
			pl.Lock()
			pl.failures++
			pl.backoff = time.Now().Add(time.Duration(1<<min(pl.failures, 6)) * time.Second)
			pl.Unlock()
			restarts++
		}
		if m.netErr != nil {
			m.setStatus(p, Status{Phase: PhaseFailed, Message: "pod network unavailable: " + m.netErr.Error()})
			return
		}
		if st.Phase == rt.PhaseRunning && !upToDate {
			m.stopCommand(ctx, r, p) // a restart: let the game save first
		}
		// ExitCode carries the code of the run that just ended (shown and alerted on).
		m.setStatus(p, Status{Phase: PhaseStarting, Message: "preparing " + p.Image, IP: p.Status.IP, Restarts: restarts, ExitCode: lastExit,
			ObservedGeneration: p.Status.ObservedGeneration})
		ip, err := m.start(ctx, p, r)
		if err != nil {
			pl.Lock()
			pl.failures++
			delay := time.Duration(1<<min(pl.failures, 6)) * time.Second
			pl.backoff = time.Now().Add(delay)
			pl.Unlock()
			m.log.Warn("pod start failed", "pod", p.Name, "err", err, "retry_in", delay)
			m.setStatus(p, Status{Phase: PhaseFailed, Message: err.Error(), IP: ip, Restarts: restarts, ObservedGeneration: p.Status.ObservedGeneration})
			return
		}
		now := time.Now().UTC()
		m.setStatus(p, Status{Phase: PhaseRunning, IP: ip, StartedAt: &now, ObservedGeneration: p.Generation, Restarts: restarts})
		m.c.Bus.Publish(core.Event{Type: "pod.started", Resource: p.Resource(), Data: map[string]any{"pod": p.Name}})
	}
}

func (m *Module) start(ctx context.Context, p *Pod, r rt.Runtime) (string, error) {
	hostNet := p.Advanced != nil && p.Advanced.HostNetwork
	var ip net.IP
	var err error
	if hostNet {
		// On the server's network: no private address; the server reaches
		// the pod's ports on localhost.
		ip = net.IPv4(127, 0, 0, 1).To4()
		_ = m.ipam.Delete(p.Name)
		_ = m.net.Detach(p.Name)
	} else if ip, err = m.allocateIP(p.Name); err != nil {
		return "", err
	}
	if err := m.local.Put(p.Name, localState{Name: p.Name, Isolation: p.Isolation, IP: ip.String()}); err != nil {
		return ip.String(), err
	}
	in := &rt.Instance{Spec: p.RuntimeSpec(), Generation: p.Generation, IP: ip, Gateway: m.net.Gateway, PrefixLen: m.net.PrefixLen(),
		Dir: filepath.Join(m.podDir, p.Name), AuthorizedKey: m.AuthorizedKey}
	in.Spec.Env = m.projectEnv(p)
	if m.Registries != nil {
		in.Registries = m.Registries
	}
	if strings.HasPrefix(p.Image, rt.LocalImagePrefix) && m.LocalImages != nil {
		if err := m.LocalImages.Fetch(ctx, p.Image); err != nil {
			return ip.String(), fmt.Errorf("image %s: %w", p.Image, err)
		}
	}
	if !hostNet && m.dnsUp.Load() {
		// Every pod resolves cluster services (<name>.cluster.internal)
		// through this server's name service; project pods also resolve
		// each other. Other names are forwarded to the server's resolvers.
		in.DNS = []string{m.net.Gateway.String()}
		if p.NetworkKey() != "" {
			in.DNSSearch = []string{p.Project + ".internal"}
		}
	}
	if p.Isolation == rt.IsolationVM {
		tap, err := m.net.CreateTap(p.Name)
		if err != nil {
			return ip.String(), fmt.Errorf("network: %w", err)
		}
		in.Tap = tap
	} else if !hostNet {
		if _, err := m.net.Attach(p.Name, ip); err != nil {
			return ip.String(), fmt.Errorf("network: %w", err)
		}
	}
	if len(p.Secrets) > 0 {
		if m.Secrets == nil {
			return ip.String(), errors.New("secrets module unavailable")
		}
		env, files, err := m.Secrets.Resolve(ctx, p.Name, p.Secrets)
		if err != nil {
			return ip.String(), fmt.Errorf("secrets: %w", err)
		}
		in.SecretEnv, in.SecretFiles = env, files
	}
	if p.Isolation != rt.IsolationVM {
		in.Install = p.Install
		if len(p.ConfigFiles) > 0 {
			in.BeforeStart = func(context.Context) error { return m.applyConfigFiles(p, in.Spec.Env) }
		}
	}
	in.Status = func(msg string) {
		m.setStatus(p, Status{Phase: PhaseStarting, Message: msg, IP: ip.String(), Restarts: p.Status.Restarts, ObservedGeneration: p.Status.ObservedGeneration})
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	return ip.String(), r.Ensure(sctx, in)
}

// cleanup removes runtime state of a pod no longer assigned to this node.
func (m *Module) cleanup(ctx context.Context, ls localState) {
	if r, err := m.runtime(ls.Isolation); err == nil {
		if err := r.Remove(ctx, ls.Name); err != nil {
			m.log.Warn("cleanup remove", "pod", ls.Name, "err", err)
			return
		}
	}
	if m.net != nil {
		_ = m.net.Detach(ls.Name)
		_ = m.net.DeleteTap(ls.Name)
	}
	if _, ok, _ := m.pods.Get(ls.Name); !ok {
		if ds, ok := m.Secrets.(interface{ DeletePodSecrets(string) }); ok {
			ds.DeletePodSecrets(ls.Name)
		}
	}
	// Wipe data when the pod is gone or now lives on another node (restored there).
	if p, ok, _ := m.pods.Get(ls.Name); !ok || p.Node != m.c.NodeID {
		_ = os.RemoveAll(filepath.Join(m.podDir, ls.Name))
	}
	_ = m.ipam.Delete(ls.Name)
	_ = m.local.Delete(ls.Name)
	m.log.Info("pod cleaned up", "pod", ls.Name)
}

// setStatus writes status only when it changed meaningfully.
func (m *Module) setStatus(p *Pod, s Status) {
	old := p.Status
	if old.Phase == s.Phase && old.Message == s.Message && old.IP == s.IP && old.ObservedGeneration == s.ObservedGeneration &&
		old.Restarts == s.Restarts && old.ExitCode == s.ExitCode && timeEq(old.StartedAt, s.StartedAt) {
		return
	}
	s.UpdatedAt = time.Now().UTC()
	p.Status = s
	// Status goes in as raw JSON: decoding it into map[string]any would turn
	// the 64-bit generation into a rounded float64, which then never matches
	// and rewrote the status on every pass.
	b, _ := json.Marshal(s)
	ok, err := m.pods.PatchLive(p.Name, map[string]any{"status": json.RawMessage(b)})
	if err != nil {
		m.log.Warn("write status", "pod", p.Name, "err", err)
	}
	if !ok {
		return // deleted meanwhile: never bring it back
	}
	m.c.Bus.Publish(core.Event{Type: "pod.status", Resource: p.Resource(), Data: map[string]any{"pod": p.Name, "status": s}})
}

func timeEq(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// ---- IPAM ----

type ipLease struct {
	Pod string `json:"pod"`
	IP  string `json:"ip"`
}

var ipamMu sync.Mutex

func (m *Module) allocateIP(pod string) (net.IP, error) {
	ipamMu.Lock()
	defer ipamMu.Unlock()
	if l, ok, _ := m.ipam.Get(pod); ok {
		if ip := net.ParseIP(l.IP).To4(); ip != nil && m.net.Subnet.Contains(ip) {
			return ip, nil
		}
	}
	leases, _ := m.ipam.List()
	used := map[string]bool{}
	for _, l := range leases {
		used[l.IP] = true
	}
	base := m.net.Subnet.IP.To4()
	for i := 2; i < 255; i++ {
		ip := net.IPv4(base[0], base[1], base[2], byte(i)).To4()
		if !used[ip.String()] {
			if err := m.ipam.Put(pod, ipLease{Pod: pod, IP: ip.String()}); err != nil {
				return nil, err
			}
			return ip, nil
		}
	}
	return nil, errors.New("pod subnet exhausted (253 pods per node)")
}

// ImageRuntime returns the image operations of the runtime for an isolation
// level on this server (containers and sandboxes; not VMs).
func (m *Module) ImageRuntime(isolation string) (rt.Images, bool) {
	r, err := m.runtime(isolation)
	if err != nil {
		return nil, false
	}
	im, ok := r.(rt.Images)
	return im, ok
}

// JobRuntime returns the runtime that runs jobs and stores images here.
func (m *Module) JobRuntime() (rt.Jobs, bool) {
	r, err := m.runtime(rt.IsolationContainer)
	if err != nil {
		return nil, false
	}
	j, ok := r.(rt.Jobs)
	return j, ok
}

// Pauser returns the pause/resume operations for an isolation level here.
func (m *Module) Pauser(isolation string) (rt.Pauser, bool) {
	r, err := m.runtime(isolation)
	if err != nil {
		return nil, false
	}
	p, ok := r.(rt.Pauser)
	return p, ok
}

// SetFenced stops (or lets run again) a local pod without changing its
// desired state: a server cut off from the cluster stops pods that another
// server may start from their copy (failover), so two never run at once.
func (m *Module) SetFenced(name string, on bool) {
	if on {
		if _, was := m.fenced.LoadOrStore(name, true); !was {
			m.log.Warn("pod fenced: lost contact with the cluster", "pod", name)
		}
	} else if _, was := m.fenced.LoadAndDelete(name); was {
		m.log.Info("pod unfenced", "pod", name)
	}
	m.Kick()
}

// Fenced reports whether a pod is fenced here.
func (m *Module) Fenced(name string) bool {
	_, ok := m.fenced.Load(name)
	return ok
}

// LocalTraffic returns the bytes a local pod received and sent so far.
func (m *Module) LocalTraffic(name string) (rx, tx uint64, ok bool) {
	if m.net == nil {
		return 0, 0, false
	}
	return m.net.Traffic(name)
}

// LocalDiskUsage returns the bytes in a local pod's own volumes (and VM
// disk). It walks the files, so call it sparingly.
func (m *Module) LocalDiskUsage(p Pod) int64 {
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

// dialService connects to a cluster service ("<pod>.cluster.internal:port"),
// on this server or over the cluster mesh.
func (m *Module) dialService(ctx context.Context, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSuffix(host, rt.ClusterSuffix)
	p, ok := m.Get(name)
	if !ok || !p.ClusterService {
		return nil, fmt.Errorf("%s is not a cluster service", host)
	}
	if p.Status.IP == "" {
		return nil, fmt.Errorf("%s is not running", name)
	}
	target := net.JoinHostPort(p.Status.IP, port)
	if p.Node == m.c.NodeID {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", target)
	}
	if m.RemoteDial == nil {
		return nil, errors.New("no cluster mesh")
	}
	return m.RemoteDial(ctx, p.Node, "tcp", target)
}
