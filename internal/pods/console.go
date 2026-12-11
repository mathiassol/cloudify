package pods

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Game server actions on top of the general pod permissions.
const (
	// ActConsole types commands into a pod's console (not a shell).
	ActConsole = "pods.console"
	// ActPower starts, stops and restarts a pod without changing its settings.
	ActPower = "pods.power"
)

// requireAny allows the request when the caller holds any of actions.
func requireAny(res func(*http.Request) string, actions ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := authz.From(r.Context())
			if p == nil {
				api.Fail(w, api.ErrUnauthorized)
				return
			}
			for _, a := range actions {
				if p.Can(a, res(r)) {
					next.ServeHTTP(w, r)
					return
				}
			}
			api.Fail(w, api.E(http.StatusForbidden, "forbidden", "missing permission %s", actions[0]))
		})
	}
}

// ConsoleLocal types one line into a console pod running on this server.
func (m *Module) ConsoleLocal(name, line string) error {
	p, ok := m.Get(name)
	if !ok {
		return api.ErrNotFound
	}
	if !p.Console {
		return api.BadRequest("%s has no console (turn it on in its settings)", name)
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" || len(line) > 4096 || strings.ContainsAny(line, "\r\n") {
		return api.BadRequest("send one line of up to 4096 characters")
	}
	// Non-blocking: with nobody reading (the pod is stopped) this fails
	// instead of hanging. The pod can write the pipe's folder: a link it
	// left there is refused, never followed.
	f, err := rt.OpenPipe(rt.ConsolePath(m.PodDir(name)))
	if err != nil {
		if errors.Is(err, syscall.ENXIO) || errors.Is(err, os.ErrNotExist) {
			return api.E(http.StatusConflict, "not_running", "%s is not running", name)
		}
		if errors.Is(err, rt.ErrNotPipe) {
			return api.E(http.StatusConflict, "console_replaced", "%s's console pipe was replaced by something else; restart the pod to recreate it", name)
		}
		return err
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		return fmt.Errorf("console: %w", err)
	}
	return nil
}

func (m *Module) handleConsole(w http.ResponseWriter, r *http.Request) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	if p.Node != m.c.NodeID {
		if m.Forwarder == nil {
			return api.E(http.StatusServiceUnavailable, "node_unreachable", "pod runs on another node that is not reachable")
		}
		m.Forwarder.Forward(w, r, p.Node)
		return nil
	}
	var in struct {
		Command string `json:"command"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if err := m.ConsoleLocal(p.Name, in.Command); err != nil {
		return err
	}
	m.c.Audit(r, "pod.console", p.Resource(), map[string]any{"command": in.Command})
	api.OK(w, map[string]any{"ok": true})
	return nil
}

func (m *Module) consoleRoutes(r chi.Router) {
	r.With(authz.Require(ActConsole, podRes)).Post("/console", api.Handler(m.handleConsole))
	r.With(authz.Require(ActManage, podRes)).Post("/reinstall", api.Handler(m.handleReinstall))
}

// playersLoop asks this server's running game pods for their players.
func (m *Module) playersLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for _, p := range m.List() {
			if p.Query == nil || p.Node != m.c.NodeID || p.ReplicaOf != "" {
				continue
			}
			if p.Status.Phase != PhaseRunning || p.Status.IP == "" {
				if p.Players != nil {
					_, _ = m.pods.PatchLive(p.Name, map[string]any{"players": nil})
				}
				continue
			}
			qctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			pl, err := QueryGame(qctx, p.Query.Protocol, net.JoinHostPort(p.Status.IP, strconv.Itoa(p.Query.Port)))
			cancel()
			if err != nil {
				pl = Players{Error: err.Error()}
				if old := p.Players; old != nil {
					pl.Max = old.Max // keep the size while it starts
				}
			}
			pl.CheckedAt = time.Now().UTC()
			if old := p.Players; old != nil && samePlayers(*old, pl) && time.Since(old.CheckedAt) < 10*time.Minute {
				continue // unchanged: do not write every 30 seconds
			}
			_, _ = m.pods.PatchLive(p.Name, map[string]any{"players": pl})
		}
	}
}

func samePlayers(a, b Players) bool {
	return a.Online == b.Online && a.Max == b.Max && a.Version == b.Version && a.Name == b.Name && a.Error == b.Error &&
		strings.Join(a.Names, ",") == strings.Join(b.Names, ",")
}

// stopCommand types the pod's stop command into its console and waits up
// to a minute for the program to exit by itself (game servers save then).
func (m *Module) stopCommand(ctx context.Context, r rt.Runtime, p *Pod) {
	if !p.Console || p.StopCommand == "" || p.StopCommand == "^C" {
		return
	}
	if err := m.ConsoleLocal(p.Name, p.StopCommand); err != nil {
		return
	}
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
		if st, err := r.State(ctx, p.Name); err != nil || st.Phase != rt.PhaseRunning {
			return
		}
	}
}

// applyConfigFiles edits the pod's config files in its volumes before a start.
func (m *Module) applyConfigFiles(p *Pod, env map[string]string) error {
	for _, cf := range p.ConfigFiles {
		vol := cf.Volume
		if vol == "" && p.Install != nil {
			vol = p.Install.Volume
		}
		if vol == "" && len(p.Volumes) > 0 {
			vol = p.Volumes[0].Name
		}
		if vol == "" || !hasVolume(p.Volumes, vol) {
			continue // only the pod's own volumes (pods saved before this was checked)
		}
		if err := applyConfigFile(filepath.Join(m.PodDir(p.Name), "volumes", vol), cf, env); err != nil {
			m.log.Warn("config file not updated", "pod", p.Name, "file", cf.File, "err", err)
		}
	}
	return nil
}

// Reinstall makes a pod run its install step again at the next start.
func (m *Module) reinstallLocal(p *Pod) error {
	if p.Install == nil {
		return api.BadRequest("%s has no install step", p.Name)
	}
	_ = os.Remove(filepath.Join(m.PodDir(p.Name), "volumes", p.Install.Volume, rt.InstalledMarker))
	return m.Act(p.Name, "restart")
}

func (m *Module) handleReinstall(w http.ResponseWriter, r *http.Request) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	if p.Node != m.c.NodeID {
		if m.Forwarder == nil {
			return api.E(http.StatusServiceUnavailable, "node_unreachable", "pod runs on another node that is not reachable")
		}
		m.Forwarder.Forward(w, r, p.Node)
		return nil
	}
	if err := m.reinstallLocal(p); err != nil {
		return err
	}
	m.c.Audit(r, "pod.reinstall", p.Resource(), nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}
