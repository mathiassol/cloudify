package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/update"
	"github.com/mathiassol/cloudify/internal/version"
)

// Probation and guard timings.
var (
	ProbationTimeout = 4 * time.Minute
	GuardDelay       = 5 * time.Minute
)

// selfTestTimeout bounds the new binary's self-test before a server switches to it.
const selfTestTimeout = 3 * time.Minute

// CreatePlan starts a rolling update to target (or a rollback when target is
// empty and rollback is true) across the given nodes (default: all online).
func (m *Module) CreatePlan(ctx context.Context, target string, rollback bool, nodeIDs []string, by string) (*Plan, error) {
	if cur := m.activePlan(); cur != nil {
		return nil, fmt.Errorf("an update is already running (plan %s); cancel it first", cur.ID)
	}
	target = update.Normalize(target)
	var man *update.Manifest
	if !rollback {
		rel, ok := m.release(ctx, target)
		if !ok {
			return nil, fmt.Errorf("version %s is not an available signed release", target)
		}
		man = rel.Manifest
	}
	infos := m.nodeInfos()
	var order []string
	want := map[string]bool{}
	for _, id := range nodeIDs {
		want[id] = true
	}
	for _, n := range m.onlineNodes() {
		if len(want) > 0 && !want[n.ID] && !want[n.Name] {
			continue
		}
		ni := infos[n.ID]
		if !ni.Managed {
			continue // dev or manual installs cannot switch versions in place
		}
		if !rollback && ni.Version == target {
			continue // already there
		}
		if rollback && ni.Previous == "" {
			continue
		}
		if !rollback && man.MinUpgradeFrom != "" && update.Compare(ni.Version, man.MinUpgradeFrom) < 0 && update.Compare(target, ni.Version) > 0 {
			return nil, fmt.Errorf("%s runs %s; %s requires at least %s first", n.Name, ni.Version, target, man.MinUpgradeFrom)
		}
		order = append(order, n.ID)
	}
	if m.KeyRotation != nil {
		rotated, busy := m.KeyRotation()
		versions := map[string]string{}
		for _, id := range order {
			name := id
			if n, ok := m.nodes.Get(id); ok {
				name = n.Name
			}
			versions[name] = target
			if rollback {
				versions[name] = infos[id].Previous
			}
		}
		if err := keyRotationGuard(rotated, busy, versions); err != nil {
			return nil, err
		}
	}
	if len(order) == 0 {
		if rollback {
			return nil, errors.New("no server has a previous version to roll back to")
		}
		return nil, fmt.Errorf("every selected server already runs %s", target)
	}
	p := Plan{ID: ids.Sortable(), Target: target, Rollback: rollback, Order: order, Status: PlanRunning, CreatedBy: by,
		CreatedAt: time.Now().UTC(), Downtime: m.Estimate(man)}
	if err := m.plans.Put(p.ID, p); err != nil {
		return nil, err
	}
	for _, id := range order {
		_ = m.progress.Put(p.ID+":"+id, Progress{ID: p.ID + ":" + id, Plan: p.ID, Node: id, State: "pending", To: target, UpdatedAt: time.Now().UTC()})
	}
	m.log.Info("update plan created", "plan", p.ID, "target", target, "rollback", rollback, "nodes", len(order))
	return &p, nil
}

func (m *Module) activePlan() *Plan {
	l, _ := m.plans.FindBy("status", PlanRunning)
	if len(l) == 0 {
		return nil
	}
	return &l[0]
}

func (m *Module) prog(planID, node string) Progress {
	p, _, _ := m.progress.Get(planID + ":" + node)
	return p
}

func (m *Module) setProg(planID, node string, f map[string]any) {
	f["updatedAt"] = time.Now().UTC()
	_ = m.progress.Patch(planID+":"+node, f)
}

// planLoop advances active plans on this node.
func (m *Module) planLoop(ctx context.Context) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	ch, unsub := m.c.Store.Subscribe()
	defer unsub()
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-ch:
			if c.Col != colPlans && c.Col != colProgress {
				continue
			}
		case <-t.C:
		}
		m.step(ctx)
	}
}

func (m *Module) step(ctx context.Context) {
	p := m.activePlan()
	if p == nil {
		return
	}
	// Finish or fail the plan once every node is terminal / someone failed.
	allDone, failed := true, ""
	for _, id := range p.Order {
		pr := m.prog(p.ID, id)
		if !terminal(pr.State) {
			allDone = false
		}
		if pr.State == "rolled-back" || pr.State == "failed" {
			failed = id
		}
	}
	if failed != "" {
		name := failed
		if n, ok := m.nodes.Get(failed); ok {
			name = n.Name
		}
		_ = m.plans.Patch(p.ID, map[string]any{"status": PlanFailed, "message": "stopped: " + name + " could not update and was rolled back; other servers were left on their current version"})
		if pr := m.prog(p.ID, m.c.NodeID); !terminal(pr.State) {
			m.setProg(p.ID, m.c.NodeID, map[string]any{"state": "skipped", "message": "plan stopped after a failure on another server"})
		}
		return
	}
	if allDone {
		_ = m.plans.Patch(p.ID, map[string]any{"status": PlanDone, "message": "all servers updated"})
		return
	}
	mine := m.prog(p.ID, m.c.NodeID)
	if mine.Node == "" || terminal(mine.State) {
		return
	}
	// Prefetch early so each node's turn is fast.
	if mine.State == "pending" && !p.Rollback {
		m.setProg(p.ID, m.c.NodeID, map[string]any{"state": "downloading", "message": "downloading " + p.Target})
		go func() {
			if err := m.install(ctx, p.Target); err != nil {
				m.setProg(p.ID, m.c.NodeID, map[string]any{"state": "failed", "message": "download failed: " + err.Error()})
				return
			}
			m.setProg(p.ID, m.c.NodeID, map[string]any{"state": "ready", "message": "downloaded and verified"})
		}()
		return
	}
	if mine.State != "ready" && !(p.Rollback && mine.State == "pending") {
		return
	}
	// Our turn when every earlier node finished (offline stragglers are skipped).
	for _, id := range p.Order {
		if id == m.c.NodeID {
			break
		}
		pr := m.prog(p.ID, id)
		if terminal(pr.State) {
			continue
		}
		if !m.nodes.IsOnline(id) && time.Since(pr.UpdatedAt) > 10*time.Minute {
			m.setProg(p.ID, id, map[string]any{"state": "skipped", "message": "server offline; update it later"})
			continue
		}
		return
	}
	m.mu.Lock()
	if m.busy {
		m.mu.Unlock()
		return
	}
	m.busy = true
	m.mu.Unlock()
	go func() {
		defer func() { m.mu.Lock(); m.busy = false; m.mu.Unlock() }()
		if err := m.apply(ctx, p); err != nil {
			m.log.Error("update failed before switching", "err", err)
			m.setProg(p.ID, m.c.NodeID, map[string]any{"state": "failed", "message": err.Error()})
			m.record(p.ID, update.Normalize(version.Version), p.Target, "failed", err.Error(), time.Now())
		}
	}()
}

// install downloads and verifies a version's binaries for this machine.
func (m *Module) install(ctx context.Context, v string) error {
	if m.Layout.Has(v) {
		return nil
	}
	rel, ok := m.release(ctx, v)
	if !ok {
		return fmt.Errorf("release %s not found", v)
	}
	daemon := "cloudifyd-linux-" + runtime.GOARCH
	if err := update.Download(ctx, rel, daemon, filepath.Join(m.Layout.Dir(v), "cloudifyd")); err != nil {
		return err
	}
	if _, ok := rel.Manifest.Assets["cloudify-linux-"+runtime.GOARCH]; ok {
		_ = update.Download(ctx, rel, "cloudify-linux-"+runtime.GOARCH, filepath.Join(m.Layout.Dir(v), "cloudify"))
	}
	// Keep the exact signed manifest so this node can serve it to joining servers.
	if len(rel.Raw) > 0 {
		_ = os.WriteFile(filepath.Join(m.Layout.Dir(v), "manifest.json"), rel.Raw, 0o644)
		_ = os.WriteFile(filepath.Join(m.Layout.Dir(v), "manifest.json.sig"), []byte(rel.Sig), 0o644)
	}
	// Refresh the CLI downloads served at /dl for this version's architecture.
	return nil
}

// apply switches this node to the plan's version: self-test, back up state
// if needed, record a baseline, arm the guard, switch and restart.
func (m *Module) apply(ctx context.Context, p *Plan) error {
	from := update.Normalize(version.Version)
	if !m.managed() {
		return errors.New("this server's Cloudify binary is not managed by the updater (development or manual install); reinstall with the installer")
	}
	target := p.Target
	if p.Rollback {
		ni := m.nodeInfos()[m.c.NodeID]
		target = ni.Previous
		if target == "" {
			return errors.New("no previous version installed")
		}
	}
	if target == from {
		m.setProg(p.ID, m.c.NodeID, map[string]any{"state": "done", "message": "already on " + target})
		return nil
	}
	if err := m.install(ctx, target); err != nil {
		return err
	}
	m.setProg(p.ID, m.c.NodeID, map[string]any{"state": "switching", "from": from, "to": target, "message": "self-testing " + target})
	if err := m.selftest(ctx, target); err != nil {
		return fmt.Errorf("self-test of %s failed: %w", target, err)
	}
	j := &update.Journal{Phase: update.PhaseProbation, From: from, To: target, PlanID: p.ID, StartedAt: time.Now().UTC(),
		Deadline: time.Now().UTC().Add(ProbationTimeout), Baseline: m.baseline()}
	if m.needsBackup(target, from) {
		backup := filepath.Join(m.Layout.Dir(from), "state-backup.db")
		_ = os.Remove(backup)
		if _, err := m.c.Store.DB().Exec(`VACUUM INTO ?`, backup); err != nil {
			return fmt.Errorf("state backup: %w", err)
		}
		j.DBBackup = backup
	}
	if err := m.Layout.SaveJournal(j); err != nil {
		return err
	}
	if err := m.armGuard(from); err != nil {
		m.log.Warn("could not arm update guard (rollback still happens from the new version)", "err", err)
	}
	if err := m.Layout.Switch(target); err != nil {
		return err
	}
	m.setProg(p.ID, m.c.NodeID, map[string]any{"state": "probation", "message": "restarting into " + target})
	m.log.Info("switching version", "from", from, "to", target)
	time.Sleep(500 * time.Millisecond) // let the progress replicate before we restart
	return m.restart()
}

func (m *Module) needsBackup(to, from string) bool {
	for _, v := range []string{to, from} {
		b, err := os.ReadFile(filepath.Join(m.Layout.Dir(v), "manifest.json"))
		if err != nil {
			continue
		}
		var man update.Manifest
		if json.Unmarshal(b, &man) == nil && man.Impact.StateMigration {
			return true
		}
	}
	return false
}

// selftest runs the target binary against a copy of the state database.
func (m *Module) selftest(ctx context.Context, v string) error {
	tmp := filepath.Join(m.Layout.State, "selftest.db")
	_ = os.MkdirAll(m.Layout.State, 0o700)
	_ = os.Remove(tmp)
	defer os.Remove(tmp)
	if _, err := m.c.Store.DB().Exec(`VACUUM INTO ?`, tmp); err != nil {
		return fmt.Errorf("copy state: %w", err)
	}
	// Natively this takes well under a second; slow or emulated servers need far longer, and
	// waiting costs nothing but a slower rollback when the new version really is broken.
	cctx, cancel := context.WithTimeout(ctx, selfTestTimeout)
	defer cancel()
	out, err := exec.CommandContext(cctx, m.Layout.Binary(v), "selftest", "--db", tmp, "--node", m.c.NodeID).CombinedOutput()
	if err != nil {
		if cctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("did not finish within %s", selfTestTimeout)
		}
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	var res struct {
		Version string `json:"version"`
		OK      bool   `json:"ok"`
	}
	if json.Unmarshal(lastLine(out), &res) != nil || !res.OK {
		return fmt.Errorf("unexpected self-test output: %s", strings.TrimSpace(string(out)))
	}
	if update.Normalize(res.Version) != update.Normalize(v) {
		return fmt.Errorf("binary reports version %s, expected %s", res.Version, v)
	}
	return nil
}

func lastLine(b []byte) []byte {
	s := strings.TrimSpace(string(b))
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return []byte(s)
}

// baseline records what is healthy now.
func (m *Module) baseline() update.Baseline {
	var b update.Baseline
	if m.pods != nil {
		for _, p := range m.pods.List() {
			if p.Node != m.c.NodeID || p.Status.Phase != pods.PhaseRunning {
				continue
			}
			b.RunningPods = append(b.RunningPods, p.Name)
			if m.edge != nil && p.Status.IP != "" {
				for _, e := range m.edge.ForPod(p.Name) {
					addr := net.JoinHostPort(p.Status.IP, strconv.Itoa(e.Port))
					if e.Kind != "udp" && dialOK(addr) {
						b.Endpoints = append(b.Endpoints, addr)
					}
				}
			}
		}
	}
	if m.edge != nil {
		if r, _ := m.edge.TunnelStatus()["running"].(bool); r {
			b.Tunnel = true
		}
	}
	b.Peers = m.connectedPeers()
	return b
}

func dialOK(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func (m *Module) connectedPeers() int {
	if m.nodes.PeerStatus == nil {
		return 0
	}
	n := 0
	for _, nd := range m.nodes.List() {
		if nd.ID == m.c.NodeID {
			continue
		}
		if c, _ := m.nodes.PeerStatus(nd.ID); c {
			n++
		}
	}
	return n
}

// armGuard schedules the previous binary to roll back if the new version
// never commits (crash loop, hang). It runs outside cloudifyd's cgroup.
func (m *Module) armGuard(from string) error {
	if !m.Systemd {
		return nil
	}
	_ = exec.Command("systemctl", "stop", "cloudify-update-guard.timer", "cloudify-update-guard.service").Run()
	_ = exec.Command("systemctl", "reset-failed", "cloudify-update-guard.service", "cloudify-update-guard.timer").Run()
	cfg := m.c.Cfg.Path
	if cfg == "" {
		cfg = "/etc/cloudify/cloudifyd.json"
	}
	args := []string{"--on-active=" + strconv.Itoa(int(GuardDelay.Seconds())), "--unit", "cloudify-update-guard", "--collect",
		m.Layout.Binary(from), "update", "guard", "--config", cfg}
	out, err := exec.Command("systemd-run", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}

func disarmGuard() {
	_ = exec.Command("systemctl", "stop", "cloudify-update-guard.timer", "cloudify-update-guard.service").Run()
}

// restart restarts cloudifyd into the switched binary.
func (m *Module) restart() error {
	if m.Systemd {
		return exec.Command("systemd-run", "--no-block", "--collect", "--unit", "cloudify-update-restart-"+ids.Random(3),
			"systemctl", "restart", "cloudifyd").Run()
	}
	return reexec(m.Layout.Link)
}

// ---- probation (runs in the new version) ----

// resumeJournal continues an in-flight update after a restart.
func (m *Module) resumeJournal(ctx context.Context) {
	j := m.Layout.LoadJournal()
	if j == nil {
		return
	}
	me := update.Normalize(version.Version)
	switch {
	case j.Phase == update.PhaseProbation && j.To == me:
		m.log.Info("update probation started", "from", j.From, "to", j.To, "deadline", j.Deadline)
		go m.probation(ctx, j)
	case (j.Phase == update.PhaseRollingBack || j.Phase == update.PhaseProbation) && j.From == me:
		// We are the old version again: the rollback finished.
		reason := j.Reason
		if reason == "" {
			reason = "the new version did not start"
		}
		j.Phase, j.FinishedAt, j.Reason = update.PhaseRolledBack, time.Now().UTC(), reason
		_ = m.Layout.SaveJournal(j)
		disarmGuard()
		if j.PlanID != "" {
			m.setProg(j.PlanID, m.c.NodeID, map[string]any{"state": "rolled-back", "message": "rolled back to " + me + ": " + reason})
		}
		m.record(j.PlanID, j.From, j.To, "rolled-back", reason, j.StartedAt)
		m.log.Warn("update rolled back", "to", j.To, "reason", reason)
	}
}

func (m *Module) probation(ctx context.Context, j *update.Journal) {
	start := time.Now()
	passes := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		failures := m.healthChecks(j.Baseline)
		j.Checks = failures
		if len(failures) == 0 {
			passes++
		} else {
			passes = 0
		}
		if passes >= 3 && time.Since(start) > 10*time.Second {
			m.commit(j)
			return
		}
		if time.Now().After(j.Deadline) {
			m.rollback(j, "health checks failed: "+strings.Join(failures, "; "))
			return
		}
	}
}

// healthChecks returns the checks that do not pass yet.
func (m *Module) healthChecks(b update.Baseline) []string {
	var fail []string
	if version.TestFault == "unhealthy" {
		fail = append(fail, "test fault: unhealthy build")
	}
	if err := m.c.Store.SetMeta("update-healthcheck", []byte(time.Now().UTC().String())); err != nil {
		fail = append(fail, "state store not writable")
	}
	if m.pods != nil {
		running := map[string]bool{}
		for _, p := range m.pods.List() {
			if p.Node == m.c.NodeID && p.Status.Phase == pods.PhaseRunning {
				running[p.Name] = true
			}
		}
		for _, name := range b.RunningPods {
			if _, exists := m.pods.Get(name); exists && !running[name] {
				fail = append(fail, "pod "+name+" not running")
			}
		}
	}
	for _, addr := range b.Endpoints {
		if !dialOK(addr) {
			fail = append(fail, "endpoint "+addr+" unreachable")
		}
	}
	if b.Tunnel && m.edge != nil {
		if r, _ := m.edge.TunnelStatus()["running"].(bool); !r {
			fail = append(fail, "Cloudflare tunnel connector not running")
		}
	}
	if b.Peers > 0 && m.connectedPeers() == 0 {
		fail = append(fail, "no peer server reconnected")
	}
	return fail
}

func (m *Module) commit(j *update.Journal) {
	j.Phase, j.FinishedAt = update.PhaseCommitted, time.Now().UTC()
	_ = m.Layout.SaveJournal(j)
	disarmGuard()
	if j.DBBackup != "" {
		// Keep the backup until the next update; it is small and enables a manual restore.
	}
	if j.PlanID != "" {
		m.setProg(j.PlanID, m.c.NodeID, map[string]any{"state": "done", "message": "running " + j.To + ", all health checks passed"})
	}
	m.record(j.PlanID, j.From, j.To, "success", "", j.StartedAt)
	m.Layout.Prune(4, j.To, j.From)
	m.publishInfo()
	m.log.Info("update committed", "version", j.To)
}

// rollback reverts to j.From (called by the new version or the guard).
func (m *Module) rollback(j *update.Journal, reason string) {
	m.log.Error("update failed probation; rolling back", "to", j.From, "reason", reason)
	j.Phase, j.Reason = update.PhaseRollingBack, reason
	_ = m.Layout.SaveJournal(j)
	if j.PlanID != "" {
		m.setProg(j.PlanID, m.c.NodeID, map[string]any{"state": "probation", "message": "rolling back: " + reason})
	}
	if err := m.Layout.Switch(j.From); err != nil {
		m.log.Error("rollback switch failed", "err", err)
		return
	}
	time.Sleep(300 * time.Millisecond)
	_ = m.restart()
}

// record appends to the replicated update history.
func (m *Module) record(plan, from, to, result, reason string, started time.Time) {
	name := m.c.Cfg.NodeName
	if n, ok := m.nodes.Get(m.c.NodeID); ok {
		name = n.Name
	}
	e := HistoryEntry{ID: ids.Sortable(), Node: m.c.NodeID, NodeName: name, From: from, To: to, Result: result, Reason: reason,
		Started: started, Finished: time.Now().UTC(), Plan: plan}
	_ = m.history.Put(e.ID, e)
}
