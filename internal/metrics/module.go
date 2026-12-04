package metrics

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
)

// SampleEvery is how often counters are read (shortened in tests).
var SampleEvery = 15 * time.Second

// Module collects and serves metrics history.
type Module struct {
	c       *core.Core
	log     *slog.Logger
	db      *DB
	pods    *pods.Module
	cluster *cluster.Module
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	cpus    int
}

// New returns the module.
func New() *Module { return &Module{} }

func (m *Module) Name() string { return "metrics" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "metrics")
	m.pods, _ = c.Module("pods").(*pods.Module)
	m.cluster, _ = c.Module("cluster").(*cluster.Module)
	db, err := OpenDB(c.Cfg.DataPath("metrics.db"))
	if err != nil {
		return err
	}
	m.db, m.cpus = db, numCPU()
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.collect(ctx)
	}()
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	m.wg.Wait()
	return m.db.Close()
}

// bucket averages samples within one minute.
type bucket struct {
	start int64
	sum   map[string]float64
	n     map[string]int
}

func (b *bucket) add(name string, v float64) {
	b.sum[name] += v
	b.n[name]++
}

func (b *bucket) averages() map[string]float64 {
	out := make(map[string]float64, len(b.sum))
	for k, s := range b.sum {
		out[k] = s / float64(b.n[k])
	}
	return out
}

func (m *Module) collect(ctx context.Context) {
	t := time.NewTicker(SampleEvery)
	defer t.Stop()
	var prevHost hostSample
	var prevAt time.Time
	prevPods := map[string]float64{} // pod -> cumulative CPU seconds
	cur := &bucket{sum: map[string]float64{}, n: map[string]int{}}
	lastPrune := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		minute := now.Truncate(time.Minute).Unix()
		if cur.start != 0 && minute != cur.start && len(cur.sum) > 0 {
			m.flush(cur)
			cur = &bucket{sum: map[string]float64{}, n: map[string]int{}}
		}
		cur.start = minute
		host, err := readHost(m.c.Cfg.DataDir)
		if err != nil {
			continue
		}
		dt := now.Sub(prevAt).Seconds()
		if !prevAt.IsZero() && dt > 0 {
			if dTotal := float64(host.cpuTotal - prevHost.cpuTotal); dTotal > 0 && host.cpuTotal >= prevHost.cpuTotal {
				cur.add("node:cpu", 100*(dTotal-float64(host.cpuIdle-prevHost.cpuIdle))/dTotal)
			}
			if host.rx >= prevHost.rx && host.tx >= prevHost.tx {
				cur.add("node:rx", float64(host.rx-prevHost.rx)/dt)
				cur.add("node:tx", float64(host.tx-prevHost.tx)/dt)
			}
		}
		cur.add("node:mem", float64(host.memUsed))
		cur.add("node:memTotal", float64(host.memTotal))
		cur.add("node:disk", float64(host.diskUsed))
		cur.add("node:diskTotal", float64(host.diskTotal))
		cur.add("node:load", host.load1)
		if m.pods != nil {
			seen := map[string]bool{}
			for _, p := range m.pods.List() {
				if p.Node != m.c.NodeID || p.Status.Phase != pods.PhaseRunning {
					continue
				}
				st, err := m.pods.LocalStats(ctx, p.Name)
				if err != nil {
					continue
				}
				seen[p.Name] = true
				prefix := "pod:" + p.Name + ":"
				if prev, ok := prevPods[p.Name]; ok && dt > 0 && st.CPUSeconds >= prev {
					cur.add(prefix+"cpu", (st.CPUSeconds-prev)/dt) // cores in use
				}
				prevPods[p.Name] = st.CPUSeconds
				cur.add(prefix+"mem", float64(st.MemoryBytes))
				if st.MemoryLimit > 0 && st.MemoryLimit < 1<<60 {
					cur.add(prefix+"memLimit", float64(st.MemoryLimit))
				}
			}
			for name := range prevPods {
				if !seen[name] {
					delete(prevPods, name)
				}
			}
		}
		prevHost, prevAt = host, now
		if now.Sub(lastPrune) > time.Hour {
			lastPrune = now
			m.prune(now)
		}
	}
}

// flush writes a finished minute and rolls up 5-minute and hourly points.
func (m *Module) flush(b *bucket) {
	if err := m.db.Write(b.start, b.averages()); err != nil {
		m.log.Warn("write metrics", "err", err)
		return
	}
	end := b.start + 60
	if end%ResFive == 0 {
		_ = m.db.Rollup(ResFive, end)
	}
	if end%ResHour == 0 {
		_ = m.db.Rollup(ResHour, end)
	}
}

func (m *Module) prune(now time.Time) {
	if err := m.db.Prune(now); err != nil {
		m.log.Warn("prune metrics", "err", err)
	}
	// History of pods that were deleted.
	rows, err := m.db.db.Query(`SELECT DISTINCT series FROM points WHERE series >= 'pod:' AND series < 'pod:\xff'`)
	if err != nil {
		return
	}
	gone := map[string]bool{}
	for rows.Next() {
		var s string
		if rows.Scan(&s) == nil {
			if parts := strings.SplitN(s, ":", 3); len(parts) == 3 {
				if _, ok := m.pods.Get(parts[1]); !ok {
					gone[parts[1]] = true
				}
			}
		}
	}
	rows.Close()
	for name := range gone {
		_ = m.db.Forget("pod:" + name + ":")
	}
}

// ---- API ----

func (m *Module) Routes(r chi.Router) {
	r.Route("/metrics", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.With(authz.Require(nodes.ActNodesView, authz.Any)).Get("/nodes/{id}", api.Handler(m.handleNode))
		r.With(authz.Require(pods.ActView, func(r *http.Request) string { return "pod:" + chi.URLParam(r, "id") })).
			Get("/pods/{id}", api.Handler(m.handlePod))
	})
}

// History is what the API returns.
type History struct {
	Range  string             `json:"range"`
	Step   int                `json:"step"` // seconds between points
	Now    int64              `json:"now"`
	CPUs   int                `json:"cpus,omitempty"`
	Series map[string][]Point `json:"series"`
}

func (m *Module) serve(w http.ResponseWriter, r *http.Request, owner, prefix string) error {
	if owner != "" && owner != m.c.NodeID {
		if m.cluster == nil {
			return api.E(http.StatusServiceUnavailable, "node_unreachable", "that server is unreachable")
		}
		m.cluster.Forward(w, r, owner)
		return nil
	}
	name := r.URL.Query().Get("range")
	span, res, err := Range(name)
	if err != nil {
		return api.BadRequest("%s", err.Error())
	}
	if name == "" {
		name = "1h"
	}
	series, err := m.db.Query(prefix, res, time.Now().Add(-span))
	if err != nil {
		return err
	}
	api.OK(w, History{Range: name, Step: res, Now: time.Now().Unix(), CPUs: m.cpus, Series: series})
	return nil
}

func (m *Module) handleNode(w http.ResponseWriter, r *http.Request) error {
	id := chi.URLParam(r, "id")
	if id == "self" {
		id = m.c.NodeID
	}
	return m.serve(w, r, id, "node:")
}

func (m *Module) handlePod(w http.ResponseWriter, r *http.Request) error {
	p, ok := m.pods.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	return m.serve(w, r, p.Node, "pod:"+p.Name+":")
}
