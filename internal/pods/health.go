package pods

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/mathiassol/cloudify/internal/core"
)

// Health checks run on the pod's server. A pod is "starting" until its
// first passing check (failures during the grace period after a start are
// not counted), "healthy" while checks pass, and "unhealthy" after the set
// number of failures in a row; then it is restarted, unless restarts are off
// or it already failed after several restarts in a short time.

const (
	healthRestartWindow = 30 * time.Minute
	healthMaxRestarts   = 5
)

type healthTrack struct {
	started   time.Time // StartedAt of the run being checked
	next      time.Time
	fails     int
	busy      bool
	restarted time.Time   // run we already restarted (avoid repeats)
	restarts  []time.Time // health restarts in the window
	lastMsg   string
}

func (m *Module) healthLoop(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	var mu sync.Mutex
	tracks := map[string]*healthTrack{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		seen := map[string]bool{}
		for _, p := range m.List() {
			if p.Node != m.c.NodeID {
				continue
			}
			seen[p.Name] = true
			if p.HealthCheck == nil {
				if p.Health != nil {
					m.writeHealth(p.Name, nil)
				}
				continue
			}
			if p.Desired != DesiredRunning || p.Status.Phase != PhaseRunning || p.Status.StartedAt == nil {
				continue
			}
			mu.Lock()
			tr := tracks[p.Name]
			if tr == nil {
				tr = &healthTrack{}
				tracks[p.Name] = tr
			}
			if !tr.started.Equal(*p.Status.StartedAt) {
				tr.started, tr.fails, tr.lastMsg = *p.Status.StartedAt, 0, ""
				// Check from the start: a pass marks the pod healthy at once;
				// failures only count after the grace period.
				tr.next = tr.started.Add(2 * time.Second)
				if p.Health != nil && !p.Health.Since.Before(tr.started) {
					// Cloudify restarted while the pod kept running: the
					// recorded state belongs to this run, so keep it.
					tr.next = now
				} else if p.Health == nil || p.Health.Status != HealthStarting {
					// A new run: start over, with the grace period.
					st := HealthState{Status: HealthStarting, Since: now.UTC()}
					if p.Health != nil {
						st.Restarts = p.Health.Restarts
					}
					m.writeHealth(p.Name, &st)
				}
			}
			if tr.busy || now.Before(tr.next) {
				mu.Unlock()
				continue
			}
			tr.busy = true
			tr.next = now.Add(time.Duration(p.HealthCheck.Interval) * time.Second)
			mu.Unlock()
			pod := p
			go func() {
				err := m.runCheck(ctx, &pod)
				mu.Lock()
				defer mu.Unlock()
				tr.busy = false
				if ctx.Err() != nil {
					return
				}
				m.healthResult(&pod, tr, err)
			}()
		}
		mu.Lock()
		for name := range tracks {
			if !seen[name] {
				delete(tracks, name)
			}
		}
		mu.Unlock()
	}
}

// healthResult applies one check outcome (called with the tracks lock held).
func (m *Module) healthResult(p *Pod, tr *healthTrack, err error) {
	cur, ok := m.Get(p.Name)
	if !ok || cur.Status.StartedAt == nil || !cur.Status.StartedAt.Equal(tr.started) || cur.HealthCheck == nil {
		return // deleted, restarted or check removed meanwhile
	}
	state := HealthState{Status: HealthStarting}
	if cur.Health != nil {
		state = *cur.Health
	}
	now := time.Now().UTC()
	hc := cur.HealthCheck
	if err == nil {
		tr.fails, tr.lastMsg = 0, ""
		if state.Status != HealthHealthy {
			wasUnhealthy := state.Status == HealthUnhealthy
			m.writeHealth(p.Name, &HealthState{Status: HealthHealthy, Since: now})
			if wasUnhealthy || state.Restarts > 0 {
				m.c.RaiseAlert(core.Alert{Kind: "pod.healthy", Key: "health:" + p.Name, Resolved: true, Resource: p.Resource(),
					Title: p.Name + " passes its health check again", Link: "/pods/" + p.Name})
			}
		}
		return
	}
	if time.Since(tr.started) < time.Duration(hc.GraceSeconds())*time.Second {
		return // still starting: failures do not count yet
	}
	tr.fails++
	msg := err.Error()
	if tr.fails < hc.Failures {
		return
	}
	if state.Status == HealthUnhealthy && tr.restarted.Equal(tr.started) {
		return // already handled this run
	}
	failMsg := fmt.Sprintf("%s check failed %d times in a row: %s", hc.Describe(), tr.fails, msg)
	newState := HealthState{Status: HealthUnhealthy, Message: failMsg, Since: now, Restarts: state.Restarts}
	if state.Status == HealthUnhealthy {
		newState.Since = state.Since
	}
	restart := hc.RestartOnFailure()
	if restart {
		cut := time.Now().Add(-healthRestartWindow)
		kept := tr.restarts[:0]
		for _, t := range tr.restarts {
			if t.After(cut) {
				kept = append(kept, t)
			}
		}
		tr.restarts = kept
		if len(tr.restarts) >= healthMaxRestarts {
			restart = false
			newState.Message = failMsg + fmt.Sprintf(" (restarted %d times in %s without recovering; no longer restarting)", len(tr.restarts), healthRestartWindow)
		}
	}
	if restart {
		newState.Restarts++
		tr.restarts = append(tr.restarts, time.Now())
	}
	tr.restarted = tr.started
	m.writeHealth(p.Name, &newState)
	title := p.Name + " is unhealthy"
	sev := core.SeverityWarning
	switch {
	case restart:
		title += ", restarting it"
	case hc.RestartOnFailure():
		title += " and keeps failing after restarts"
		sev = core.SeverityCritical
	}
	m.c.RaiseAlert(core.Alert{Kind: "pod.unhealthy", Severity: sev, Key: "health:" + p.Name, Resource: p.Resource(),
		Title: title, Message: newState.Message, Link: "/pods/" + p.Name})
	m.log.Warn("pod unhealthy", "pod", p.Name, "restart", restart, "err", msg)
	if restart {
		ok, err := m.pods.PatchLive(p.Name, map[string]any{"desired": DesiredRunning, "generation": int64(m.c.Store.Clock().Now()), "updatedAt": time.Now().UTC()})
		if err != nil || !ok {
			m.log.Warn("restart unhealthy pod", "pod", p.Name, "err", err)
		}
		m.Kick()
	}
}

func (m *Module) writeHealth(name string, st *HealthState) {
	var v any
	if st != nil {
		v = st
	}
	if _, err := m.pods.PatchLive(name, map[string]any{"health": v}); err != nil {
		m.log.Warn("write health", "pod", name, "err", err)
	}
}

// runCheck performs one check against a local pod.
func (m *Module) runCheck(ctx context.Context, p *Pod) error {
	hc := p.HealthCheck
	timeout := time.Duration(hc.Timeout) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch hc.Type {
	case CheckCommand:
		out, code, err := m.ExecLocal(ctx, p.Name, hc.Command, nil, nil, timeout)
		if err != nil {
			return err
		}
		if code != 0 {
			if len(out) > 200 {
				out = out[len(out)-200:]
			}
			if out != "" {
				return fmt.Errorf("exit code %d: %s", code, out)
			}
			return fmt.Errorf("exit code %d", code)
		}
		return nil
	}
	if p.Status.IP == "" {
		return errors.New("the pod has no network address yet")
	}
	addr := net.JoinHostPort(p.Status.IP, strconv.Itoa(hc.Port))
	switch hc.Type {
	case CheckTCP:
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return dialErr(err, timeout)
		}
		return c.Close()
	case CheckHTTP:
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+hc.Path, nil)
		req.Header.Set("User-Agent", "Cloudify-HealthCheck/1")
		resp, err := healthClient.Do(req)
		if err != nil {
			return dialErr(err, timeout)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 400 {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return nil
	}
	return fmt.Errorf("unknown check type %q", hc.Type)
}

var healthClient = &http.Client{
	Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true, MaxIdleConns: 0},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return http.ErrUseLastResponse
		}
		return nil
	},
}

func dialErr(err error, timeout time.Duration) error {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return fmt.Errorf("no answer within %s", timeout)
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return errors.New("connection refused (nothing listening on the port?)")
	}
	return err
}
