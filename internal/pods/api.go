package pods

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

func podRes(r *http.Request) string { return "pod:" + chi.URLParam(r, "id") }

// CanCreate reports whether p may create pods, anywhere or in one project
// environment.
func CanCreate(p *authz.Principal, project, env string) bool {
	if p.Can(ActCreate, "*") {
		return true
	}
	if project == "" {
		return false
	}
	if env == "" {
		env = DefaultEnvironment
	}
	return p.Can(ActCreate, authz.ProjectResource(project, env))
}

// Routes mounts the pod API.
func (m *Module) Routes(r chi.Router) {
	m.projectRoutes(r)
	m.quotaRoutes(r)
	r.Route("/pods", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleList))
		r.Post("/", api.Handler(m.handleCreate)) // checked per project in the handler
		r.Route("/{id}", func(r chi.Router) {
			r.With(authz.Require(ActView, podRes)).Get("/", api.Handler(m.handleGet))
			r.With(authz.Require(ActManage, podRes)).Patch("/", api.Handler(m.handleUpdate))
			r.With(authz.Require(ActDelete, podRes)).Delete("/", api.Handler(m.handleDelete))
			r.With(requireAny(podRes, ActManage, ActPower)).Post("/start", api.Handler(m.handleAction("start")))
			r.With(requireAny(podRes, ActManage, ActPower)).Post("/stop", api.Handler(m.handleAction("stop")))
			r.With(requireAny(podRes, ActManage, ActPower)).Post("/restart", api.Handler(m.handleAction("restart")))
			m.consoleRoutes(r)
			r.With(authz.Require(ActView, podRes)).Get("/stats", api.Handler(m.handleStats))
			r.With(authz.Require(ActLogs, podRes)).Get("/logs", api.Handler(m.handleLogs))
			r.With(authz.Require(ActTerminal, podRes)).Post("/exec", api.Handler(m.handleExec))
			r.With(authz.Require(ActTerminal, podRes)).Get("/terminal", api.Handler(m.handleTerminal))
			r.With(authz.Require(ActTerminal, podRes)).Get("/ssh", api.Handler(m.handleSSH))
			r.With(authz.Require(ActTerminal, podRes)).Get("/forward", api.Handler(m.handleForward))
			r.With(authz.Require(ActFilesRead, podRes)).Get("/files", api.Handler(m.handleFilesList))
			r.With(authz.Require(ActFilesRead, podRes)).Get("/files/content", api.Handler(m.handleFileDownload))
			r.With(authz.Require(ActFilesWrite, podRes)).Put("/files/content", api.Handler(m.handleFileUpload))
			r.With(authz.Require(ActFilesWrite, podRes)).Post("/files/mkdir", api.Handler(m.handleMkdir))
			r.With(authz.Require(ActFilesWrite, podRes)).Post("/files/rename", api.Handler(m.handleRename))
			r.With(authz.Require(ActFilesWrite, podRes)).Delete("/files", api.Handler(m.handleFileDelete))
		})
	})
	r.With(authz.Authenticated).Get("/runtimes", api.Handler(m.handleRuntimes))
}

// View is the API representation of a pod.
type View struct {
	Pod
	NodeName   string `json:"nodeName"`
	NodeOnline bool   `json:"nodeOnline"`
}

func (m *Module) view(p Pod) View {
	v := View{Pod: p}
	if n, ok := m.nodes.Get(p.Node); ok {
		v.NodeName = n.Name
		v.NodeOnline = m.nodes.IsOnline(n.ID)
	}
	if !v.NodeOnline && v.Status.Phase != PhasePending {
		v.Status.Phase = PhaseUnknown
		v.Status.Message = "node offline"
	}
	if v.Status.Phase == "" {
		v.Status.Phase = PhasePending
	}
	return v
}

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	all, err := m.pods.List()
	if err != nil {
		return err
	}
	out := []View{}
	for _, pod := range all {
		if p.Can(ActView, pod.Resource()) {
			out = append(out, m.view(pod))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	api.OK(w, map[string]any{"pods": out})
	return nil
}

func (m *Module) getPod(r *http.Request) (*Pod, error) {
	p, ok, err := m.pods.Get(chi.URLParam(r, "id"))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, api.ErrNotFound
	}
	return &p, nil
}

func (m *Module) handleGet(w http.ResponseWriter, r *http.Request) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"pod": m.view(*p)})
	return nil
}

// CheckAdvanced refuses changes to advanced container options by someone
// without the pods.advanced permission. Unchanged options are allowed, so
// such people can still edit other settings of those pods.
func CheckAdvanced(pr *authz.Principal, old, new *rt.Advanced) error {
	if new.IsZero() {
		return nil
	}
	a, _ := json.Marshal(old)
	b, _ := json.Marshal(new)
	if !old.IsZero() && string(a) == string(b) {
		return nil
	}
	if pr == nil || !pr.Can(ActAdvanced, "*") {
		return api.E(http.StatusForbidden, "forbidden", "advanced container options (%s) need the \"Advanced container options\" permission", strings.Join(new.Summary(), ", "))
	}
	return nil
}

// System stands for Cloudify itself in Create and Update: its own changes
// (a replicated pod's copies, a backup adding its WAL volume) only carry
// over settings a person already made, so they are not checked again. It
// holds no permissions anywhere else.
var System = &authz.Principal{}

// actRevealSecrets is the secrets module's permission to read secret values
// (that module imports this one).
const actRevealSecrets = "secrets.reveal"

// checkSpec refuses what by may not put into a pod although they may create
// or manage the pod itself: advanced options, another pod's volume, a move
// into another project or environment (its variables, secrets and network),
// and server-wide secrets. old is the pod before an update (nil for a new
// one); settings it already had are not checked again. New secret
// references of someone who may not reveal server-wide secrets are limited
// to the pod's and its project's secrets (SecretScopeProject), so they keep
// out even if a secret of that name appears or goes away later.
func (m *Module) checkSpec(by *authz.Principal, old *Pod, spec *Spec) error {
	if by == System {
		return nil
	}
	if by == nil {
		return api.ErrForbidden
	}
	var oldAdv *rt.Advanced
	if old != nil {
		oldAdv = old.Advanced
	}
	if err := CheckAdvanced(by, oldAdv, spec.Advanced); err != nil {
		return err
	}
	if old != nil && old.NetworkKey() != (&Pod{Project: spec.Project, Environment: spec.Environment}).NetworkKey() &&
		!CanCreate(by, spec.Project, spec.Environment) {
		to := "out of its project"
		if spec.Project != "" {
			to = "to " + spec.Project + "/" + spec.Environment
		}
		return api.E(http.StatusForbidden, "forbidden", "moving %s %s needs permission to create pods there (%s)", spec.Name, to, ActCreate)
	}
	for _, v := range spec.Volumes {
		if v.From == "" || (old != nil && borrowed(old.Volumes, v)) {
			continue
		}
		res := "pod:" + v.From
		if !by.Can(ActManage, res) && !by.Can(ActFilesWrite, res) && !(v.ReadOnly && by.Can(ActFilesRead, res)) {
			return api.E(http.StatusForbidden, "forbidden", "volume %s belongs to pod %s: using it needs permission to manage %s or to write its files", v.Name, v.From, v.From)
		}
	}
	if !by.Can(actRevealSecrets, "*") {
		for i, r := range spec.Secrets {
			if r.Scope == "" && (old == nil || !hasSecretRef(old.Secrets, r.Name)) {
				spec.Secrets[i].Scope = SecretScopeProject
			}
		}
	}
	return nil
}

// borrowed reports whether vols already mounted v's volume from the same pod
// (read-only then, or writable both times).
func borrowed(vols []rt.Volume, v rt.Volume) bool {
	for _, o := range vols {
		if o.Name == v.Name && o.From == v.From && (v.ReadOnly || !o.ReadOnly) {
			return true
		}
	}
	return false
}

// borrowsNew reports whether spec mounts another pod's volume old did not.
func borrowsNew(old *Pod, spec Spec) bool {
	for _, v := range spec.Volumes {
		if v.From != "" && !borrowed(old.Volumes, rt.Volume{Name: v.Name, From: v.From, ReadOnly: true}) {
			return true
		}
	}
	return false
}

func hasSecretRef(refs []SecretRef, name string) bool {
	for _, r := range refs {
		if r.Name == name {
			return true
		}
	}
	return false
}

// Create validates, schedules and stores a new pod, checking what by may
// put into it (see checkSpec). Callers check that by may create pods in
// the spec's project first.
func (m *Module) Create(spec Spec, by *authz.Principal) (*Pod, error) {
	if err := spec.Normalize(); err != nil {
		return nil, err
	}
	if err := m.checkProject(&spec); err != nil {
		return nil, err
	}
	if _, ok, _ := m.pods.Get(spec.Name); ok {
		return nil, api.Conflict("a pod named %q already exists", spec.Name)
	}
	if err := m.checkSpec(by, nil, &spec); err != nil {
		return nil, err
	}
	createdBy := ""
	if by != nil {
		createdBy = by.UserID
	}
	if owner, err := m.volumeOwnerNode(spec); err != nil {
		return nil, err
	} else if owner != "" {
		spec.Node = owner // shared volumes live on the owner's server
	}
	node, err := m.schedule(spec)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	p := Pod{CreatedAt: now, UpdatedAt: now, CreatedBy: createdBy, Node: node, Desired: DesiredRunning,
		Generation: int64(m.c.Store.Clock().Now()), Status: Status{Phase: PhasePending, UpdatedAt: now}}
	spec.apply(&p)
	if spec.Start != nil && !*spec.Start {
		p.Desired = DesiredStopped
	}
	if err := m.checkQuotas(p, nil); err != nil {
		return nil, err
	}
	if err := m.pods.Put(p.Name, p); err != nil {
		return nil, err
	}
	m.Kick()
	return &p, nil
}

func (m *Module) handleCreate(w http.ResponseWriter, r *http.Request) error {
	var spec Spec
	if err := api.Decode(r, &spec); err != nil {
		return err
	}
	if !CanCreate(authz.From(r.Context()), spec.Project, spec.Environment) {
		return api.E(http.StatusForbidden, "forbidden", "missing permission %s", ActCreate)
	}
	p, err := m.Create(spec, authz.From(r.Context()))
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusCreated, map[string]any{"pod": m.view(*p)})
	return nil
}

// schedule picks the node for a new pod.
func (m *Module) schedule(spec Spec) (string, error) {
	all := m.nodes.List()
	podsByNode := map[string]int{}
	l, _ := m.pods.List()
	for _, p := range l {
		podsByNode[p.Node] += p.MemoryMB
	}
	if spec.Node == "" && spec.Placement != nil && spec.Placement.Spread != "" {
		return PickSpread(spec, all, podsByNode, SpreadCounts(l, spec.Placement.Spread), time.Now())
	}
	return Pick(spec, all, podsByNode, time.Now())
}

// SpreadCounts counts the pods of a spread group per server.
func SpreadCounts(all []Pod, group string) map[string]int {
	out := map[string]int{}
	for _, p := range all {
		if p.Placement != nil && p.Placement.Spread == group {
			out[p.Node]++
		}
	}
	return out
}

// PickSpread is Pick preferring the servers with the fewest pods counted.
func PickSpread(spec Spec, all []nodes.Node, reservedMB, counts map[string]int, now time.Time) (string, error) {
	sorted := append([]nodes.Node(nil), all...)
	sort.SliceStable(sorted, func(i, j int) bool { return counts[sorted[i].ID] < counts[sorted[j].ID] })
	for i := 0; i < len(sorted); {
		j := i
		for j < len(sorted) && counts[sorted[j].ID] == counts[sorted[i].ID] {
			j++
		}
		if id, err := Pick(spec, sorted[i:j], reservedMB, now); err == nil {
			return id, nil
		}
		i = j
	}
	return Pick(spec, all, reservedMB, now)
}

func labelList(l map[string]string) string {
	var out []string
	for k, v := range l {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// Pick chooses the best node: explicit choice, else the online, uncordoned
// node supporting the isolation level with the most unreserved memory.
func Pick(spec Spec, all []nodes.Node, reservedMB map[string]int, now time.Time) (string, error) {
	supports := func(n nodes.Node) bool {
		switch spec.Isolation {
		case rt.IsolationVM:
			return n.Hardware.Runtimes.VM
		case rt.IsolationSandbox:
			return n.Hardware.Runtimes.Sandbox
		default:
			return n.Hardware.Runtimes.Container
		}
	}
	if spec.Node != "" {
		for _, n := range all {
			if n.ID == spec.Node || strings.EqualFold(n.Name, spec.Node) {
				if !supports(n) {
					return "", api.BadRequest("node %s cannot run %s pods", n.Name, spec.Isolation)
				}
				if !spec.Placement.Allows(n.Labels) {
					return "", api.BadRequest("server %s lacks the labels the pod needs (%s)", n.Name, labelList(spec.Placement.Labels))
				}
				return n.ID, nil
			}
		}
		return "", api.BadRequest("unknown node %q", spec.Node)
	}
	best, bestFree := "", -1<<31
	for _, n := range all {
		if n.Cordoned || !n.Online(now) || !supports(n) || !spec.Placement.Allows(n.Labels) {
			continue
		}
		free := n.Hardware.MemoryMB - reservedMB[n.ID]
		if free > bestFree {
			best, bestFree = n.ID, free
		}
	}
	if best == "" {
		if spec.Placement != nil && len(spec.Placement.Labels) > 0 {
			return "", api.E(http.StatusUnprocessableEntity, "no_node", "no online server has the labels %s and can run %s pods", labelList(spec.Placement.Labels), spec.Isolation)
		}
		return "", api.E(http.StatusUnprocessableEntity, "no_node", "no online node can run %s pods", spec.Isolation)
	}
	return best, nil
}

func (m *Module) handleUpdate(w http.ResponseWriter, r *http.Request) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	if err := replicaGuard(*p); err != nil {
		return api.E(http.StatusConflict, "replica_copy", "%s", err.Error())
	}
	var spec Spec
	if err := api.Decode(r, &spec); err != nil {
		return err
	}
	spec.Name = p.Name
	np, _, err := m.Update(spec, authz.From(r.Context()))
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"pod": m.view(*np)})
	return nil
}

// Update replaces an existing pod's spec (restarting it if the change
// affects the workload) and reports whether it restarts, checking what by
// may change (see checkSpec; callers check that by may manage the pod).
// Exported for stacks.
func (m *Module) Update(spec Spec, by *authz.Principal) (*Pod, bool, error) {
	cur, ok := m.Get(spec.Name)
	if !ok {
		return nil, false, api.ErrNotFound
	}
	p := &cur
	if spec.Node != "" && spec.Node != p.Node {
		if m.nodeID(spec.Node) != p.Node {
			return nil, false, api.BadRequest("moving pods between nodes is done with snapshots/restore")
		}
	}
	if spec.Isolation == "" {
		spec.Isolation = p.Isolation
	}
	if spec.Isolation != p.Isolation {
		return nil, false, api.BadRequest("isolation cannot be changed after creation")
	}
	if err := spec.Normalize(); err != nil {
		return nil, false, err
	}
	if err := m.checkProject(&spec); err != nil {
		return nil, false, err
	}
	inheritSecretScopes(p, &spec)
	if err := m.checkSpec(by, p, &spec); err != nil {
		return nil, false, err
	}
	if borrowsNew(p, spec) {
		// A newly borrowed volume must be on this pod's server.
		check := spec
		check.Node = p.Node
		if _, err := m.volumeOwnerNode(check); err != nil {
			return nil, false, err
		}
	}
	np := *p
	spec.apply(&np)
	if err := m.checkQuotas(np, p); err != nil {
		return nil, false, err
	}
	restart := runtimeChanged(p, &np)
	if restart {
		np.Generation = int64(m.c.Store.Clock().Now())
	}
	np.UpdatedAt = time.Now().UTC()
	if err := m.pods.Put(np.Name, np); err != nil {
		return nil, false, err
	}
	m.Kick()
	return &np, restart, nil
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	if err := replicaGuard(*p); err != nil {
		return api.E(http.StatusConflict, "replica_copy", "%s", err.Error())
	}
	if users := m.volumeUsers(p.Name); len(users) > 0 {
		return api.E(http.StatusConflict, "volume_in_use", "%s's volumes are shared with %s; delete those first", p.Name, strings.Join(users, ", "))
	}
	if err := m.pods.Delete(p.Name); err != nil {
		return err
	}
	for _, c := range m.Instances(p.Name) {
		if c.ReplicaOf == p.Name {
			_ = m.pods.Delete(c.Name)
		}
	}
	m.Kick()
	m.c.Bus.Publish(coreEvent("pod.deleted", p))
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// Act starts, stops or restarts a pod (on whichever server runs it).
func (m *Module) Act(name, action string) error {
	f := map[string]any{"updatedAt": time.Now().UTC()}
	switch action {
	case "start":
		f["desired"] = DesiredRunning
	case "stop":
		f["desired"] = DesiredStopped
	case "restart":
		// A new generation forces the runtime to recreate the workload.
		f["desired"] = DesiredRunning
		f["generation"] = int64(m.c.Store.Clock().Now())
	default:
		return api.BadRequest("unknown action %q", action)
	}
	ok, err := m.pods.PatchLive(name, f)
	if err != nil {
		return err
	}
	if !ok {
		return api.ErrNotFound
	}
	m.Kick()
	return nil
}

func (m *Module) handleAction(action string) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		p, err := m.getPod(r)
		if err != nil {
			return err
		}
		if err := m.Act(p.Name, action); err != nil {
			return err
		}
		np, _ := m.getPod(r)
		api.OK(w, map[string]any{"pod": m.view(*np)})
		return nil
	}
}

// runtimeFor returns the runtime for a pod hosted here, or forwards the request
// to the owning node (returning handled=true).
func (m *Module) runtimeFor(w http.ResponseWriter, r *http.Request, p *Pod) (rt.Runtime, bool, error) {
	if p.Node != m.c.NodeID {
		if m.Forwarder == nil {
			return nil, false, api.E(http.StatusServiceUnavailable, "node_unreachable", "pod runs on another node that is not reachable")
		}
		m.Forwarder.Forward(w, r, p.Node)
		return nil, true, nil
	}
	rtm, err := m.runtime(p.Isolation)
	return rtm, false, err
}

func (m *Module) handleStats(w http.ResponseWriter, r *http.Request) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	rtm, handled, err := m.runtimeFor(w, r, p)
	if handled || err != nil {
		return err
	}
	st, err := rtm.Stats(r.Context(), p.Name)
	if errors.Is(err, rt.ErrNotRunning) {
		api.OK(w, map[string]any{"running": false})
		return nil
	}
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"running": true, "stats": st})
	return nil
}

func (m *Module) handleRuntimes(w http.ResponseWriter, r *http.Request) error {
	out := map[string]any{}
	for name, rtm := range m.runtimes {
		err := rtm.Available(r.Context())
		v := map[string]any{"available": err == nil}
		if err != nil {
			v["reason"] = err.Error()
		}
		out[name] = v
	}
	api.OK(w, map[string]any{"node": m.c.NodeID, "runtimes": out, "networkError": errString(m.netErr)})
	return nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Get returns a pod by name.
func (m *Module) Get(name string) (Pod, bool) {
	p, ok, _ := m.pods.Get(name)
	return p, ok
}

// List returns all pods.
func (m *Module) List() []Pod {
	l, _ := m.pods.List()
	return l
}

// Delete removes a pod (exported for other modules).
func (m *Module) Delete(name string) error {
	if err := m.pods.Delete(name); err != nil {
		return err
	}
	m.Kick()
	return nil
}

// SetDesired changes the desired state.
func (m *Module) SetDesired(name, desired string) error {
	ok, err := m.pods.PatchLive(name, map[string]any{"desired": desired, "updatedAt": time.Now().UTC()})
	if err != nil {
		return err
	}
	if !ok {
		return api.ErrNotFound
	}
	m.Kick()
	return nil
}

// ViewOf returns the API view of a pod (node name, online state).
func (m *Module) ViewOf(p Pod) View { return m.view(p) }

// WaitStopped waits until a local pod's runtime is no longer running.
func (m *Module) WaitStopped(ctx context.Context, name string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		p, ok := m.Get(name)
		if !ok || p.Status.Phase == PhaseStopped || p.Status.Phase == PhaseExited || p.Status.Phase == PhaseFailed {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// Restore writes a full pod document (snapshot restore / move).
func (m *Module) Restore(p Pod) error {
	if err := m.pods.Put(p.Name, p); err != nil {
		return err
	}
	m.Kick()
	return nil
}

// runtimeChanged reports whether an update affects the running workload
// (and therefore needs a restart). Description, labels, snapshot policy and
// template metadata do not.
func runtimeChanged(old, new *Pod) bool {
	type rtView struct {
		Spec    rt.Spec
		Secrets []SecretRef
	}
	a, _ := json.Marshal(rtView{old.RuntimeSpec(), old.Secrets})
	b, _ := json.Marshal(rtView{new.RuntimeSpec(), new.Secrets})
	return string(a) != string(b)
}

// volumeOwnerNode returns the server of the pods whose volumes a spec
// borrows (they must all be on one server).
// nodeID resolves a server name or id to its id ("" if unknown).
func (m *Module) nodeID(ref string) string {
	if n, ok := m.nodes.Get(ref); ok {
		return n.ID
	}
	for _, n := range m.nodes.List() {
		if strings.EqualFold(n.Name, ref) {
			return n.ID
		}
	}
	return ""
}

func (m *Module) volumeOwnerNode(spec Spec) (string, error) {
	node := ""
	for _, v := range spec.Volumes {
		if v.From == "" {
			continue
		}
		if v.From == spec.Name {
			return "", api.BadRequest("volume %s: a pod cannot borrow its own volume", v.Name)
		}
		owner, ok := m.Get(v.From)
		if !ok {
			return "", api.BadRequest("volume %s: no pod %q to share it with", v.Name, v.From)
		}
		if node != "" && owner.Node != node {
			return "", api.BadRequest("shared volumes must all come from pods on one server")
		}
		node = owner.Node
	}
	if node != "" && spec.Node != "" && spec.Node != node {
		if m.nodeID(spec.Node) != node {
			return "", api.BadRequest("this pod shares a volume and must run on the same server as its owner")
		}
	}
	return node, nil
}

// volumeUsers lists pods that mount one of pod's volumes.
func (m *Module) volumeUsers(pod string) []string {
	var out []string
	for _, p := range m.List() {
		for _, v := range p.Volumes {
			if v.From == pod {
				out = append(out, p.Name)
				break
			}
		}
	}
	return out
}
