// Package imageupdates tells when a pod's image has a newer version in its
// registry and updates pods on request or automatically. An update takes a
// snapshot first, keeps the previous image, pulls the new one and restarts
// the pod; if the pod does not come back healthy, the previous image and the
// snapshot are restored.
package imageupdates

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/distribution/reference"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/schedules"
	"github.com/mathiassol/cloudify/internal/snapshots"
	"github.com/mathiassol/cloudify/internal/store"
)

// Policy modes.
const (
	ModeOff    = "off"    // never check
	ModeNotify = "notify" // check and tell (default)
	ModeAuto   = "auto"   // check and update
)

const (
	// CheckEvery is how often each pod's image is checked.
	CheckEvery = 6 * time.Hour
	// checksPerTick spreads registry requests out.
	checksPerTick = 5
	// StartTimeout is how long an updated pod has to run (and pass its
	// health check) before the update is rolled back.
	StartTimeout = 5 * time.Minute
	// Settle is how long it must then keep running without restarting.
	Settle = 30 * time.Second
)

// Status is the latest check of a pod's image.
type Status struct {
	Pod        string    `json:"pod"`
	Node       string    `json:"node"`
	Image      string    `json:"image"`   // as written in the pod
	Current    string    `json:"current"` // local digest
	Latest     string    `json:"latest,omitempty"`
	Available  bool      `json:"available"`
	CheckedAt  time.Time `json:"checkedAt"`
	Error      string    `json:"error,omitempty"`
	Updating   bool      `json:"updating,omitempty"`
	Step       string    `json:"step,omitempty"`
	LastUpdate *Update   `json:"lastUpdate,omitempty"`
	Previous   string    `json:"previous,omitempty"` // digest kept for a manual rollback
}

// Update is the outcome of one update.
type Update struct {
	At         time.Time `json:"at"`
	Trigger    string    `json:"trigger"` // manual | auto | rollback
	By         string    `json:"by,omitempty"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	OK         bool      `json:"ok"`
	RolledBack bool      `json:"rolledBack,omitempty"`
	Snapshot   string    `json:"snapshot,omitempty"`
	Message    string    `json:"message,omitempty"`
}

// Policy says what to do when a pod's image has a newer version.
type Policy struct {
	Pod       string    `json:"pod"`
	Mode      string    `json:"mode"`
	Window    string    `json:"window,omitempty"` // cron: when automatic updates may start; empty = any time
	UpdatedAt time.Time `json:"updatedAt"`
	UpdatedBy string    `json:"updatedBy,omitempty"`
}

type windowState struct {
	Pod     string    `json:"pod"`
	LastDue time.Time `json:"lastDue"`
	Spec    string    `json:"spec"`
}

type podOps interface {
	Get(name string) (pods.Pod, bool)
	List() []pods.Pod
	Act(name, action string) error
	ImageRuntime(isolation string) (rt.Images, bool)
}

type snapOps interface {
	Take(ctx context.Context, pod, reason string) (*snapshots.Snapshot, error)
	Restore(ctx context.Context, snapID string) (*pods.Pod, error)
}

// Module implements core.Module.
type Module struct {
	c        *core.Core
	log      *slog.Logger
	status   store.Collection[Status]
	policies store.Collection[Policy]
	windows  store.Collection[windowState]
	pods     podOps
	pm       *pods.Module
	snaps    snapOps

	// resolve returns the registry's digest for a normalised reference.
	resolve func(ctx context.Context, ref string) (string, error)
	now     func() time.Time
	// startTimeout and settle are shortened in tests.
	startTimeout, settle, poll time.Duration

	mu     sync.Mutex
	busy   map[string]bool
	cancel context.CancelFunc
	runCtx context.Context
	wg     sync.WaitGroup
}

// New returns the module.
func New() *Module {
	return &Module{now: time.Now, busy: map[string]bool{}, startTimeout: StartTimeout, settle: Settle, poll: 2 * time.Second}
}

func (m *Module) Name() string { return "imageupdates" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "imageupdates")
	m.status = store.NewCollection[Status](c.Store, "image_status")
	m.policies = store.NewCollection[Policy](c.Store, "image_policies")
	m.windows = store.NewCollection[windowState](c.Store, "local.image_windows")
	if pm, ok := c.Module("pods").(*pods.Module); ok {
		m.pm, m.pods = pm, pm
	}
	m.resolve = func(ctx context.Context, ref string) (string, error) {
		var auth rt.RegistryAuth
		if m.pm != nil {
			auth = m.pm.Registries
		}
		_, desc, err := rt.Resolver(auth).Resolve(ctx, ref)
		if err != nil {
			return "", err
		}
		return desc.Digest.String(), nil
	}
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	if sm, ok := m.c.Module("snapshots").(*snapshots.Module); ok {
		m.snaps = sm
	}
	ctx, m.cancel = context.WithCancel(ctx)
	m.runCtx = ctx
	// An update cut off by a restart is no longer running.
	if all, err := m.status.List(); err == nil {
		for _, s := range all {
			if s.Node == m.c.NodeID && s.Updating {
				_, _ = m.status.PatchLive(s.Pod, map[string]any{"updating": false, "step": ""})
			}
		}
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.tick(ctx)
			}
		}
	}()
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
	}
	return nil
}

func (m *Module) ctx() context.Context {
	if m.runCtx == nil {
		return context.Background()
	}
	return m.runCtx
}

// Policy returns a pod's policy (notify when none is stored).
func (m *Module) Policy(pod string) Policy {
	if p, ok, _ := m.policies.Get(pod); ok {
		return p
	}
	return Policy{Pod: pod, Mode: ModeNotify}
}

// normalise turns "nginx" into "docker.io/library/nginx:latest". It reports
// false for references pinned to a digest, which never change.
func normalise(image string) (string, bool) {
	named, err := reference.ParseDockerRef(strings.TrimSpace(image))
	if err != nil {
		return "", false
	}
	if _, pinned := named.(reference.Digested); pinned {
		return "", false
	}
	return named.String(), true
}

// eligible reports whether a pod's image can be checked here.
func (m *Module) eligible(p pods.Pod) (rt.Images, string, bool) {
	if p.Node != m.c.NodeID || p.Isolation == rt.IsolationVM {
		return nil, "", false
	}
	ref, ok := normalise(p.Image)
	if !ok {
		return nil, "", false
	}
	im, ok := m.pods.ImageRuntime(p.Isolation)
	return im, ref, ok
}

// tick checks images that are due and starts automatic updates.
func (m *Module) tick(ctx context.Context) {
	if m.pods == nil {
		return
	}
	now := m.now()
	checks := 0
	for _, p := range m.pods.List() {
		if _, _, ok := m.eligible(p); !ok {
			continue
		}
		pol := m.Policy(p.Name)
		if pol.Mode == ModeOff {
			continue
		}
		st, have, _ := m.status.Get(p.Name)
		if checks < checksPerTick && (!have || st.Image != p.Image || st.Node != p.Node || now.Sub(st.CheckedAt) >= CheckEvery) {
			checks++
			st, _ = m.Check(ctx, p.Name)
		}
		if pol.Mode == ModeAuto && st.Available && !st.Updating && m.windowOpen(pol, now) {
			// Do not retry an update that was just rolled back to the same image.
			if lu := st.LastUpdate; lu != nil && !lu.OK && lu.To == st.Latest {
				continue
			}
			go func(name string) { _, _ = m.Update(m.ctx(), name, "auto", "") }(p.Name)
		}
	}
}

// windowOpen reports whether an automatic update may start now.
func (m *Module) windowOpen(pol Policy, now time.Time) bool {
	if pol.Window == "" {
		return true
	}
	sched, err := schedules.Parse(pol.Window)
	if err != nil {
		return false
	}
	st, ok, _ := m.windows.Get(pol.Pod)
	if !ok || st.Spec != pol.Window {
		_ = m.windows.Put(pol.Pod, windowState{Pod: pol.Pod, LastDue: now, Spec: pol.Window})
		return false
	}
	due := sched.Next(st.LastDue)
	if due.After(now) {
		return false
	}
	_ = m.windows.Put(pol.Pod, windowState{Pod: pol.Pod, LastDue: now, Spec: pol.Window})
	return now.Sub(due) <= time.Hour
}

// Check compares a local pod's image with its registry.
func (m *Module) Check(ctx context.Context, pod string) (Status, error) {
	p, ok := m.pods.Get(pod)
	if !ok {
		return Status{}, fmt.Errorf("unknown pod %q", pod)
	}
	im, ref, ok := m.eligible(p)
	if !ok {
		return Status{}, fmt.Errorf("%s cannot be checked: it is a VM, pinned to a digest, or on another server", pod)
	}
	st, _, _ := m.status.Get(pod)
	prevLatest := st.Latest
	st.Pod, st.Node, st.Image, st.CheckedAt, st.Error = pod, p.Node, p.Image, m.now().UTC(), ""
	cur, err := im.ImageDigest(ctx, ref)
	if err != nil || cur == "" {
		st.Error = "the image has not been pulled on this server yet"
		if err != nil {
			st.Error = err.Error()
		}
		_ = m.status.Put(pod, st)
		return st, nil
	}
	st.Current = cur
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	latest, err := m.resolve(cctx, ref)
	cancel()
	if err != nil {
		st.Error = "registry: " + err.Error()
		_ = m.status.Put(pod, st)
		return st, nil
	}
	st.Latest, st.Available = latest, latest != cur
	_ = m.status.Put(pod, st)
	if st.Available && latest != prevLatest {
		msg := fmt.Sprintf("%s has a newer version (%s).", p.Image, short(latest))
		if m.Policy(pod).Mode == ModeAuto {
			msg += " It will be updated automatically."
		} else {
			msg += " Update it from the pod's page or with cloudify images update " + pod + "."
		}
		m.c.RaiseAlert(core.Alert{Kind: "image.available", Severity: core.SeverityInfo, Key: "image-new:" + pod, Resource: "pod:" + pod,
			Title: "New image for " + pod, Message: msg, Link: "/pods/" + pod})
	}
	return st, nil
}

func (m *Module) step(pod, s string) {
	_, _ = m.status.PatchLive(pod, map[string]any{"step": s})
}

// Update pulls the newest image for a local pod and restarts it, rolling back
// when the pod does not come back. trigger is manual or auto.
func (m *Module) Update(ctx context.Context, pod, trigger, by string) (Update, error) {
	p, ok := m.pods.Get(pod)
	if !ok {
		return Update{}, fmt.Errorf("unknown pod %q", pod)
	}
	im, ref, ok := m.eligible(p)
	if !ok {
		return Update{}, fmt.Errorf("%s cannot be updated here: it is a VM, pinned to a digest, or on another server", pod)
	}
	m.mu.Lock()
	if m.busy[pod] {
		m.mu.Unlock()
		return Update{}, fmt.Errorf("an update of %s is already running", pod)
	}
	m.busy[pod] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.busy, pod)
		m.mu.Unlock()
	}()

	st, _, _ := m.status.Get(pod)
	st.Pod, st.Node, st.Image = pod, p.Node, p.Image
	cur, err := im.ImageDigest(ctx, ref)
	if err != nil {
		return Update{}, err
	}
	u := Update{At: m.now().UTC(), Trigger: trigger, By: by, From: cur}
	st.Updating, st.Step = true, "snapshot"
	_ = m.status.Put(pod, st)

	fail := func(msg string) (Update, error) {
		u.OK, u.Message = false, msg
		m.finish(pod, u, cur)
		return u, fmt.Errorf("%s", msg)
	}

	// 1. A snapshot of the data, so a rollback also undoes data migrations.
	if len(p.Volumes) > 0 && m.snaps != nil {
		s, err := m.snaps.Take(ctx, pod, "before image update")
		if err != nil {
			return fail("snapshot before the update failed: " + err.Error())
		}
		u.Snapshot = s.ID
	}
	// 2. Keep the running image (under a temporary pin, so the image kept
	// for a manual rollback survives a failed update), then pull the new one.
	if cur != "" {
		if err := im.PinImage(ctx, ref, updatePin(pod)); err != nil {
			return fail("could not keep the current image: " + err.Error())
		}
	}
	m.step(pod, "pull")
	var auth rt.RegistryAuth
	if m.pm != nil {
		auth = m.pm.Registries
	}
	to, err := im.PullImage(ctx, ref, auth)
	if err != nil {
		return fail(err.Error())
	}
	u.To = to
	if to == cur {
		_ = im.UnpinImage(ctx, updatePin(pod))
		u.OK, u.Message = true, "already up to date"
		m.finish(pod, u, cur)
		return u, nil
	}
	// 3. Restart on the new image and watch it come up.
	m.step(pod, "restart")
	if err := m.pods.Act(pod, "restart"); err != nil {
		return m.rollback(ctx, im, ref, pod, u, cur, "restart failed: "+err.Error())
	}
	m.step(pod, "verify")
	if why := m.waitHealthy(ctx, pod); why != "" {
		return m.rollback(ctx, im, ref, pod, u, cur, why)
	}
	// The image from before this update is now the one to go back to.
	if cur != "" {
		_ = im.MovePin(ctx, updatePin(pod), pod)
	}
	u.OK, u.Message = true, fmt.Sprintf("updated %s to %s", p.Image, short(to))
	m.finish(pod, u, cur)
	return u, nil
}

// rollback restores the previous image (and the snapshot) after a failed
// update.
func (m *Module) rollback(ctx context.Context, im rt.Images, ref, pod string, u Update, prev, why string) (Update, error) {
	m.step(pod, "rollback")
	u.OK, u.RolledBack = false, true
	u.Message = why + "; rolled back to the previous image"
	if prev == "" {
		u.Message = why + "; no previous image to roll back to"
		m.finish(pod, u, prev)
		return u, fmt.Errorf("%s", u.Message)
	}
	err := im.RestoreImage(ctx, ref, updatePin(pod))
	_ = im.UnpinImage(ctx, updatePin(pod))
	if err != nil {
		u.Message = why + "; rollback failed: " + err.Error()
		m.finish(pod, u, prev)
		return u, fmt.Errorf("%s", u.Message)
	}
	if u.Snapshot != "" && m.snaps != nil {
		_, err = m.snaps.Restore(ctx, u.Snapshot)
		if err == nil {
			u.Message += " and data"
		}
	} else {
		err = m.pods.Act(pod, "restart")
	}
	if err != nil {
		u.Message += "; restarting on the previous image failed: " + err.Error()
	}
	m.finish(pod, u, prev)
	return u, fmt.Errorf("%s", u.Message)
}

// waitHealthy waits for the restarted pod to run (and pass its health check)
// and keep running; it returns why not, or "".
func (m *Module) waitHealthy(ctx context.Context, pod string) string {
	p, _ := m.pods.Get(pod)
	gen, restarts := p.Generation, -1
	since := m.now().Add(-time.Second)
	deadline := m.now().Add(m.startTimeout)
	var upSince time.Time
	for {
		select {
		case <-ctx.Done():
			return "cancelled"
		case <-time.After(m.poll):
		}
		p, ok := m.pods.Get(pod)
		if !ok {
			return "the pod was deleted"
		}
		up := p.Status.Phase == pods.PhaseRunning && p.Status.ObservedGeneration == gen &&
			(p.HealthCheck == nil || (p.Health != nil && p.Health.Status == pods.HealthHealthy))
		switch {
		case p.Status.Phase == pods.PhaseFailed && p.Status.UpdatedAt.After(since):
			// A failed start keeps the old observed generation, so go by time.
			return "the new image failed to start: " + p.Status.Message
		case up && restarts >= 0 && p.Status.Restarts > restarts:
			return "the pod restarted after the update"
		case up && upSince.IsZero():
			upSince, restarts = m.now(), p.Status.Restarts
		case up && m.now().Sub(upSince) >= m.settle:
			return ""
		case !up && !upSince.IsZero():
			return "the pod stopped running after the update"
		}
		if upSince.IsZero() && m.now().After(deadline) {
			if p.HealthCheck != nil && p.Status.Phase == pods.PhaseRunning {
				return fmt.Sprintf("the health check did not pass within %s", m.startTimeout)
			}
			return fmt.Sprintf("the pod did not start within %s", m.startTimeout)
		}
	}
}

// finish records an update's outcome and tells people.
func (m *Module) finish(pod string, u Update, prev string) {
	st, _, _ := m.status.Get(pod)
	st.Updating, st.Step, st.LastUpdate = false, "", &u
	if u.OK && u.To != "" {
		st.Current, st.Available = u.To, st.Latest != "" && st.Latest != u.To
		if u.To != u.From {
			st.Previous = prev
		}
	}
	_ = m.status.Put(pod, st)
	key := "image-update:" + pod
	switch {
	case u.OK && u.From != u.To:
		m.log.Info("image updated", "pod", pod, "from", short(u.From), "to", short(u.To), "trigger", u.Trigger)
		m.c.RaiseAlert(core.Alert{Kind: "image.updated", Severity: core.SeverityInfo, Key: key, Resolved: true, Resource: "pod:" + pod,
			Title: "Updated " + pod, Message: u.Message, Link: "/pods/" + pod})
	case !u.OK:
		m.log.Warn("image update failed", "pod", pod, "err", u.Message)
		m.c.RaiseAlert(core.Alert{Kind: "image.update_failed", Severity: core.SeverityWarning, Key: key, Resource: "pod:" + pod,
			Title: "Update of " + pod + " failed", Message: u.Message, Link: "/pods/" + pod})
	}
}

// Rollback switches a pod back to the image it ran before its last update.
func (m *Module) Rollback(ctx context.Context, pod, by string) (Update, error) {
	p, ok := m.pods.Get(pod)
	if !ok {
		return Update{}, fmt.Errorf("unknown pod %q", pod)
	}
	im, ref, ok := m.eligible(p)
	if !ok {
		return Update{}, fmt.Errorf("%s cannot be rolled back here", pod)
	}
	st, _, _ := m.status.Get(pod)
	if st.Previous == "" {
		return Update{}, fmt.Errorf("no previous image is kept for %s", pod)
	}
	cur, _ := im.ImageDigest(ctx, ref)
	if err := im.RestoreImage(ctx, ref, pod); err != nil {
		return Update{}, err
	}
	_ = im.UnpinImage(ctx, pod)
	if err := m.pods.Act(pod, "restart"); err != nil {
		return Update{}, err
	}
	u := Update{At: m.now().UTC(), Trigger: "rollback", By: by, From: cur, To: st.Previous, OK: true,
		Message: "switched back to the previous image " + short(st.Previous) + " (data unchanged)"}
	st.Current, st.Previous, st.LastUpdate = st.Previous, "", &u
	st.Available = st.Latest != "" && st.Latest != st.Current
	_ = m.status.Put(pod, st)
	return u, nil
}

// updatePin keeps the running image while an update is in progress.
func updatePin(pod string) string { return pod + ".update" }

func short(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		d = d[:12]
	}
	return d
}
