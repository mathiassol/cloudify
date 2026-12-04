package notify

import (
	"context"
	"fmt"
	"time"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
	"github.com/mathiassol/cloudify/internal/update"
	"github.com/mathiassol/cloudify/internal/updater"
	"github.com/mathiassol/cloudify/internal/version"
)

// ---- pods (raised by the pod's own server) ----

type podTrack struct {
	restarts     int
	crashes      []time.Time
	runningSince time.Time
	exitCode     int
}

const (
	crashLoopCount  = 3
	crashLoopWindow = 10 * time.Minute
	stableAfter     = 3 * time.Minute
)

func podKey(name string) string { return "pod:" + name }

func (m *Module) watchPods(ctx context.Context) {
	events, unsub := m.c.Bus.Subscribe("pod.")
	defer unsub()
	col := store.NewCollection[pods.Pod](m.c.Store, "pods")
	tracks := map[string]*podTrack{}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			for name, tr := range tracks {
				if !tr.runningSince.IsZero() && time.Since(tr.runningSince) >= stableAfter && m.isOpen(podKey(name)) {
					m.c.RaiseAlert(core.Alert{Kind: "pod.recovered", Severity: core.SeverityInfo, Key: podKey(name), Resolved: true,
						Title: fmt.Sprintf("Pod %s is running normally again", name), Resource: "pod:" + name, Link: "/pods/" + name})
				}
			}
		case e := <-events:
			data, _ := e.Data.(map[string]any)
			name, _ := data["pod"].(string)
			if name == "" {
				continue
			}
			if e.Type == "pod.deleted" {
				delete(tracks, name)
				continue
			}
			s, ok := data["status"].(pods.Status)
			if e.Type != "pod.status" || !ok {
				continue
			}
			p, ok, _ := col.Get(name)
			if !ok || p.Desired == pods.DesiredStopped {
				delete(tracks, name)
				continue
			}
			tr := tracks[name]
			if tr == nil {
				// First sighting (e.g. after a restart of Cloudify): baseline only.
				tracks[name] = &podTrack{restarts: s.Restarts, runningSince: runningSince(s)}
				continue
			}
			m.podStatus(name, tr, s)
		}
	}
}

func runningSince(s pods.Status) time.Time {
	if s.Phase == pods.PhaseRunning {
		return time.Now()
	}
	return time.Time{}
}

func (m *Module) podStatus(name string, tr *podTrack, s pods.Status) {
	link, res := "/pods/"+name, "pod:"+name
	if s.ExitCode != 0 {
		tr.exitCode = s.ExitCode
	}
	switch {
	case s.Phase == pods.PhaseRunning:
		if tr.runningSince.IsZero() {
			tr.runningSince = time.Now()
		}
	default:
		tr.runningSince = time.Time{}
	}
	if s.Restarts > tr.restarts {
		tr.restarts = s.Restarts
		now := time.Now()
		tr.crashes = append(tr.crashes, now)
		recent := tr.crashes[:0]
		for _, t := range tr.crashes {
			if now.Sub(t) < crashLoopWindow {
				recent = append(recent, t)
			}
		}
		tr.crashes = recent
		code := ""
		if tr.exitCode != 0 {
			code = fmt.Sprintf(" (exit code %d)", tr.exitCode)
		}
		if len(recent) >= crashLoopCount {
			m.c.RaiseAlert(core.Alert{Kind: "pod.crashloop", Severity: core.SeverityCritical, Key: podKey(name), Resource: res, Link: link,
				Title:   fmt.Sprintf("Pod %s keeps crashing", name),
				Message: fmt.Sprintf("It crashed %d times in the last %d minutes%s. Cloudify keeps restarting it with increasing delays; check its logs.", len(recent), int(crashLoopWindow.Minutes()), code)})
		} else {
			m.c.RaiseAlert(core.Alert{Kind: "pod.crashed", Severity: core.SeverityWarning, Key: podKey(name), Resource: res, Link: link,
				Title:   fmt.Sprintf("Pod %s crashed", name),
				Message: fmt.Sprintf("It stopped unexpectedly%s and was restarted.", code)})
		}
		return
	}
	switch s.Phase {
	case pods.PhaseFailed:
		m.c.RaiseAlert(core.Alert{Kind: "pod.failed", Severity: core.SeverityCritical, Key: podKey(name), Resource: res, Link: link,
			Title: fmt.Sprintf("Pod %s cannot start", name), Message: s.Message})
	case pods.PhaseExited:
		if s.ExitCode != 0 {
			m.c.RaiseAlert(core.Alert{Kind: "pod.crashed", Severity: core.SeverityWarning, Key: podKey(name), Resource: res, Link: link,
				Title:   fmt.Sprintf("Pod %s stopped with an error", name),
				Message: fmt.Sprintf("It exited with code %d and is not restarted (restart policy).", s.ExitCode)})
		}
	}
}

func (m *Module) isOpen(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.active[key]
	return ok
}

// ---- servers (raised by the responsible server) ----

// OfflineGrace is how long a server must be unreachable before alerting.
var OfflineGrace = time.Minute

func (m *Module) watchNodes(ctx context.Context) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	online := map[string]bool{}
	offSince := map[string]time.Time{}
	first := true
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for _, n := range m.nodes.List() {
			if n.ID == m.c.NodeID {
				continue
			}
			up := m.nodes.IsOnline(n.ID)
			was, known := online[n.ID]
			online[n.ID] = up
			if first || !known {
				if !up {
					offSince[n.ID] = time.Now()
				}
				continue
			}
			key := "node:" + n.ID
			switch {
			case !up && was:
				offSince[n.ID] = time.Now()
			case !up && !offSince[n.ID].IsZero() && time.Since(offSince[n.ID]) >= OfflineGrace && !m.isOpen(key) && m.responsible():
				m.c.RaiseAlert(core.Alert{Kind: "node.offline", Severity: core.SeverityCritical, Key: key, Resource: "node:" + n.ID, Link: "/nodes",
					Title:   fmt.Sprintf("Server %s is offline", n.Name),
					Message: fmt.Sprintf("Unreachable since %s. Pods on it are down until it is back; the rest of the cluster keeps running.", offSince[n.ID].UTC().Format("15:04 MST"))})
			case up && !was:
				offSince[n.ID] = time.Time{}
				m.c.RaiseAlert(core.Alert{Kind: "node.online", Severity: core.SeverityInfo, Key: key, Resolved: true, Resource: "node:" + n.ID, Link: "/nodes",
					Title: fmt.Sprintf("Server %s is back online", n.Name)})
			}
		}
		first = false
	}
}

// ---- disk (each server watches its own) ----

func (m *Module) watchDisk(ctx context.Context) {
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	for {
		m.checkDisk()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (m *Module) checkDisk() {
	free, total, err := diskSpace(m.c.Cfg.DataDir)
	if err != nil || total == 0 {
		return
	}
	freeGB := float64(free) / (1 << 30)
	pct := float64(free) * 100 / float64(total)
	self, _ := m.nodes.Self()
	key := "disk:" + m.c.NodeID
	sev := ""
	switch {
	case freeGB < 2 || (pct < 3 && freeGB < 20):
		sev = core.SeverityCritical
	case freeGB < 5 || (pct < 10 && freeGB < 50):
		sev = core.SeverityWarning
	}
	if sev == "" {
		if m.isOpen(key) {
			m.c.RaiseAlert(core.Alert{Kind: "disk.ok", Severity: core.SeverityInfo, Key: key, Resolved: true, Link: "/nodes",
				Title: fmt.Sprintf("Disk space on %s is back to normal", self.Name), Message: fmt.Sprintf("%.1f GB free (%.0f%%).", freeGB, pct)})
		}
		return
	}
	m.c.RaiseAlert(core.Alert{Kind: "disk.low", Severity: sev, Key: key, Link: "/nodes",
		Title:   fmt.Sprintf("%s is running out of disk space", self.Name),
		Message: fmt.Sprintf("%.1f GB free (%.0f%%) on %s. Pods may fail to write data when it is full.", freeGB, pct, m.c.Cfg.DataDir)})
}

// ---- updates (raised by the responsible server) ----

func (m *Module) watchUpdates(ctx context.Context) {
	if m.updater == nil {
		return
	}
	changes, unsub := m.c.Store.Subscribe()
	defer unsub()
	tick := time.NewTicker(30 * time.Minute)
	defer tick.Stop()
	plans := store.NewCollection[updater.Plan](m.c.Store, "update_plans")
	select {
	case <-ctx.Done():
		return
	case <-time.After(2 * time.Minute): // let the first release check finish
	}
	for {
		m.checkAvailable(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case ch := <-changes:
			if ch.Col != "update_plans" || !m.responsible() {
				continue
			}
			p, ok, _ := plans.Get(ch.ID)
			if !ok || (p.Status != updater.PlanDone && p.Status != updater.PlanFailed) || !m.once("plan:"+p.ID) {
				continue
			}
			target := p.Target
			if p.Rollback || target == "" {
				target = "the previous version"
			}
			if p.Status == updater.PlanDone {
				m.c.RaiseAlert(core.Alert{Kind: "update.done", Severity: core.SeverityInfo, Link: "/settings/updates",
					Title: fmt.Sprintf("Cloudify updated to %s", target), Message: "Every server passed its health checks."})
			} else {
				m.c.RaiseAlert(core.Alert{Kind: "update.failed", Severity: core.SeverityWarning, Link: "/settings/updates",
					Title: fmt.Sprintf("Update to %s was rolled back", target), Message: p.Message})
			}
		}
	}
}

func (m *Module) checkAvailable(ctx context.Context) {
	if !m.responsible() || version.Version == "dev" {
		return
	}
	rels := m.updater.Releases(ctx)
	if len(rels) == 0 || rels[0].Manifest == nil {
		return
	}
	latest := rels[0].Manifest
	if update.Compare(latest.Version, version.Version) <= 0 || !m.once("update.available:"+latest.Version) {
		return
	}
	sev := core.SeverityInfo
	if latest.Security || latest.Priority == update.PriorityCritical || latest.Priority == update.PriorityHigh {
		sev = core.SeverityWarning
	}
	title := fmt.Sprintf("Cloudify %s is available", latest.Version)
	if latest.Security {
		title = fmt.Sprintf("Security update: Cloudify %s is available", latest.Version)
	}
	m.c.RaiseAlert(core.Alert{Kind: "update.available", Severity: sev, Link: "/settings/updates", Title: title, Message: latest.Summary})
}
