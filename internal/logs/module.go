package logs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Settings is the cluster-wide log retention (settings/logs).
type Settings struct {
	RetentionDays int `json:"retentionDays"` // default 7
	MaxMBPerPod   int `json:"maxMBPerPod"`   // default 500
}

func (s *Settings) normalize() {
	if s.RetentionDays <= 0 {
		s.RetentionDays = 7
	}
	if s.MaxMBPerPod <= 0 {
		s.MaxMBPerPod = 500
	}
}

// CollectEvery is the time between collection rounds (shortened in tests).
var CollectEvery = 2 * time.Second

// truncateAbove: a console log this large is emptied once fully copied
// (a variable for tests).
var truncateAbove int64 = 16 << 20

// Module copies, stores and serves pod logs.
type Module struct {
	c      *core.Core
	log    *slog.Logger
	pods   *pods.Module
	dir    string
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New returns the module.
func New() *Module { return &Module{} }

func (m *Module) Name() string { return "logs" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "logs")
	m.pods, _ = c.Module("pods").(*pods.Module)
	m.dir = c.Cfg.DataPath("logs")
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	if m.pods == nil {
		return nil
	}
	ctx, m.cancel = context.WithCancel(ctx)
	_ = os.MkdirAll(m.dir, 0o700)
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
	return nil
}

func (m *Module) settings() Settings {
	var s Settings
	if raw, ok, _ := m.c.Store.GetRaw("settings", "logs"); ok {
		_ = json.Unmarshal(raw, &s)
	}
	s.normalize()
	return s
}

// ---- collection ----

// cursor is how far a pod's console log has been copied.
type cursor struct {
	Inode   uint64 `json:"inode"`
	Offset  int64  `json:"offset"`
	partial []byte
	day     string
	out     *os.File
}

func (m *Module) podDir(pod string) string { return filepath.Join(m.dir, pod) }

func (m *Module) collect(ctx context.Context) {
	t := time.NewTicker(CollectEvery)
	defer t.Stop()
	cursors := map[string]*cursor{}
	lastHousekeeping := time.Time{}
	defer func() {
		for _, c := range cursors {
			if c.out != nil {
				c.out.Close()
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		live := map[string]bool{}
		for _, p := range m.pods.List() {
			path, truncatable, ok := m.pods.ConsoleLog(p.Name)
			if !ok {
				continue
			}
			live[p.Name] = true
			c := cursors[p.Name]
			if c == nil {
				c = m.loadCursor(p.Name)
				cursors[p.Name] = c
			}
			m.copyNew(p.Name, path, truncatable, c, now)
		}
		for name, c := range cursors {
			if !live[name] {
				if c.out != nil {
					c.out.Close()
				}
				delete(cursors, name)
			}
		}
		if now.Sub(lastHousekeeping) > 10*time.Minute {
			lastHousekeeping = now
			m.housekeeping(now)
		}
	}
}

func (m *Module) loadCursor(pod string) *cursor {
	c := &cursor{}
	if b, err := os.ReadFile(filepath.Join(m.podDir(pod), ".cursor")); err == nil {
		_ = json.Unmarshal(b, c)
	}
	return c
}

func (m *Module) saveCursor(pod string, c *cursor) {
	b, _ := json.Marshal(c)
	_ = os.WriteFile(filepath.Join(m.podDir(pod), ".cursor"), b, 0o600)
}

// copyNew appends what was written to the console log since the last round.
// Sandbox pods write their log folder themselves: links there are refused.
func (m *Module) copyNew(pod, path string, truncatable bool, c *cursor, now time.Time) {
	f, err := rt.OpenNoFollow(path, os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return
	}
	ino := inodeOf(fi)
	if c.Inode != ino || fi.Size() < c.Offset {
		// A new run (the runtime started a fresh file) or the file was
		// emptied: first finish the previous file if it was rotated aside.
		if c.Inode != 0 && c.Inode != ino {
			if old, err := rt.OpenNoFollow(path+".1", os.O_RDONLY, 0); err == nil {
				if ofi, err := old.Stat(); err == nil && inodeOf(ofi) == c.Inode && ofi.Size() > c.Offset {
					m.copyRange(pod, old, c, ofi.Size(), now)
				}
				old.Close()
			}
			m.flushPartial(pod, c, now)
		}
		c.Inode, c.Offset = ino, 0
	}
	size := fi.Size()
	if size > c.Offset {
		m.copyRange(pod, f, c, size, now)
	}
	if truncatable && c.Offset >= truncateAbove && c.Offset == size {
		// The writer appends, so emptying the file is safe; we have it all.
		if err := f.Truncate(0); err == nil {
			c.Offset = 0
		}
	}
	m.saveCursor(pod, c)
}

// copyRange copies [c.Offset, end) (at most 8 MB per round).
func (m *Module) copyRange(pod string, f *os.File, c *cursor, end int64, now time.Time) {
	if end-c.Offset > 8<<20 {
		end = c.Offset + 8<<20
	}
	buf := make([]byte, end-c.Offset)
	n, err := f.ReadAt(buf, c.Offset)
	if err != nil && err != io.EOF {
		return
	}
	buf = buf[:n]
	c.Offset += int64(n)
	data := append(c.partial, buf...)
	last := bytes.LastIndexByte(data, '\n')
	var complete []byte
	if last >= 0 {
		complete, c.partial = data[:last+1], append([]byte(nil), data[last+1:]...)
	} else {
		c.partial = data
	}
	if len(c.partial) > maxLine {
		complete = append(complete, append(c.partial, '\n')...)
		c.partial = nil
	}
	if len(complete) > 0 {
		m.write(pod, c, now, complete)
	}
}

func (m *Module) flushPartial(pod string, c *cursor, now time.Time) {
	if len(c.partial) > 0 {
		m.write(pod, c, now, append(c.partial, '\n'))
		c.partial = nil
	}
}

// write appends lines to today's file, each prefixed with the time.
func (m *Module) write(pod string, c *cursor, now time.Time, lines []byte) {
	day := now.UTC().Format(dayLayout)
	if c.out == nil || c.day != day {
		if c.out != nil {
			c.out.Close()
		}
		dir := m.podDir(pod)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return
		}
		f, err := os.OpenFile(filepath.Join(dir, day+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		c.out, c.day = f, day
	}
	stamp := now.UTC().Format(timeLayout)
	var b bytes.Buffer
	for _, line := range bytes.Split(bytes.TrimSuffix(lines, []byte{'\n'}), []byte{'\n'}) {
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(line) > maxLine {
			line = line[:maxLine]
		}
		b.WriteString(stamp)
		b.WriteByte(' ')
		b.Write(line)
		b.WriteByte('\n')
	}
	_, _ = c.out.Write(b.Bytes())
}

// housekeeping compresses finished days and applies retention.
func (m *Module) housekeeping(now time.Time) {
	s := m.settings()
	today := now.UTC().Format(dayLayout)
	ents, _ := os.ReadDir(m.dir)
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(m.dir, e.Name())
		for _, d := range days(dir) {
			if !d.Gz && d.Day.Format(dayLayout) != today {
				if err := compress(d.Path); err != nil {
					m.log.Warn("compress logs", "file", d.Path, "err", err)
				}
			}
		}
		enforce(dir, time.Duration(s.RetentionDays)*24*time.Hour, int64(s.MaxMBPerPod)<<20, now)
		p, ok := m.pods.Get(e.Name())
		if len(days(dir)) == 0 && !ok {
			_ = os.RemoveAll(dir) // a deleted pod whose logs have expired
		} else if ok && p.Node != "" && p.Node != m.c.NodeID {
			// The pod moved away and its new server pulled the logs. Wait an
			// hour so a pull in progress here (this server receiving) is safe.
			if fi, err := os.Stat(dir); err == nil && now.Sub(fi.ModTime()) > time.Hour {
				_ = os.RemoveAll(dir)
			}
		}
	}
}

// ---- API ----

func (m *Module) Routes(r chi.Router) {
	podRes := func(r *http.Request) string { return "pod:" + chi.URLParam(r, "id") }
	r.With(authz.Authenticated, authz.Require(pods.ActLogs, podRes)).Get("/pods/{id}/logs/search", api.Handler(m.handleSearch))
	r.With(authz.Authenticated, authz.Require(pods.ActLogs, podRes)).Get("/pods/{id}/logs/download", api.Handler(m.handleDownload))
	r.Route("/logs/settings", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(func(w http.ResponseWriter, r *http.Request) error {
			api.OK(w, map[string]any{"settings": m.settings()})
			return nil
		}))
		r.With(authz.Require("settings.manage", authz.Any)).Put("/", api.Handler(m.handleSettings))
	})
}

func (m *Module) handleSettings(w http.ResponseWriter, r *http.Request) error {
	var s Settings
	if err := api.Decode(r, &s); err != nil {
		return err
	}
	if s.RetentionDays < 1 || s.RetentionDays > 365 {
		return api.BadRequest("keep logs for 1 to 365 days")
	}
	if s.MaxMBPerPod < 10 || s.MaxMBPerPod > 100000 {
		return api.BadRequest("the size limit per pod must be 10 to 100000 MB")
	}
	if err := m.c.Store.Put("settings", "logs", map[string]any{"retentionDays": s.RetentionDays, "maxMBPerPod": s.MaxMBPerPod}); err != nil {
		return err
	}
	api.OK(w, map[string]any{"settings": s})
	return nil
}

// forwardIfRemote sends a request for a pod on another server there.
func (m *Module) forwardIfRemote(w http.ResponseWriter, r *http.Request) bool {
	p, ok := m.pods.Get(chi.URLParam(r, "id"))
	if !ok || p.Node == "" || p.Node == m.c.NodeID || m.pods.Forwarder == nil {
		return false // deleted pods: whatever this server kept
	}
	m.pods.Forwarder.Forward(w, r, p.Node)
	return true
}

// timeRange reads ?since= and ?until= (RFC 3339, or a duration like 2h for since).
func timeRange(r *http.Request) (time.Time, time.Time, error) {
	now := time.Now()
	since, until := now.Add(-24*time.Hour), now.Add(time.Minute)
	if v := r.URL.Query().Get("since"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			since = now.Add(-d)
		} else if t, err := time.Parse(time.RFC3339, v); err == nil {
			since = t
		} else if d, err := strconv.Atoi(strings.TrimSuffix(v, "d")); err == nil && strings.HasSuffix(v, "d") {
			since = now.Add(-time.Duration(d) * 24 * time.Hour)
		} else {
			return since, until, fmt.Errorf("since: use a time (RFC 3339) or a duration like 2h or 7d")
		}
	}
	if v := r.URL.Query().Get("until"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return since, until, fmt.Errorf("until: use a time (RFC 3339)")
		}
		until = t
	}
	return since, until, nil
}

// Match is a found log line.
type Match struct {
	Time time.Time `json:"time"`
	Line string    `json:"line"`
}

func (m *Module) handleSearch(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	if !api.ValidName(pod) {
		return api.ErrNotFound // the logs of a deleted pod are read without a lookup
	}
	if m.forwardIfRemote(w, r) {
		return nil
	}
	since, until, err := timeRange(r)
	if err != nil {
		return api.BadRequest("%s", err.Error())
	}
	q := r.URL.Query().Get("q")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 5000 {
		limit = 500
	}
	var match func(string) bool
	switch {
	case q == "":
		match = func(string) bool { return true }
	case r.URL.Query().Get("regex") == "1":
		re, err := regexp.Compile(q)
		if err != nil {
			return api.BadRequest("regular expression: %s", err.Error())
		}
		match = re.MatchString
	default:
		lq := strings.ToLower(q)
		match = func(s string) bool { return strings.Contains(strings.ToLower(s), lq) }
	}
	// Keep the newest `limit` matches (scan runs oldest first).
	ring := make([]Match, 0, limit)
	total := 0
	start := time.Now()
	_ = scanLines(m.podDir(pod), since, until, func(t time.Time, line string) bool {
		if !match(line) {
			return true
		}
		total++
		if len(ring) < limit {
			ring = append(ring, Match{t, line})
		} else {
			copy(ring, ring[1:])
			ring[limit-1] = Match{t, line}
		}
		return time.Since(start) < 20*time.Second
	})
	// Newest first.
	for i, j := 0, len(ring)-1; i < j; i, j = i+1, j-1 {
		ring[i], ring[j] = ring[j], ring[i]
	}
	api.OK(w, map[string]any{"matches": ring, "total": total, "truncated": total > len(ring), "since": since, "until": until,
		"retentionDays": m.settings().RetentionDays})
	return nil
}

func (m *Module) handleDownload(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	if !api.ValidName(pod) {
		return api.ErrNotFound // the logs of a deleted pod are read without a lookup
	}
	if m.forwardIfRemote(w, r) {
		return nil
	}
	since, until, err := timeRange(r)
	if err != nil {
		return api.BadRequest("%s", err.Error())
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-logs-%s.txt"`, pod, time.Now().UTC().Format("2006-01-02")))
	bw := bufioWriter(w)
	_ = scanLines(m.podDir(pod), since, until, func(t time.Time, line string) bool {
		_, err := fmt.Fprintf(bw, "%s %s\n", t.Format(timeLayout), line)
		return err == nil
	})
	return bw.Flush()
}
