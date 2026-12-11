// Package schedules runs cron-style tasks for pods: a command inside the
// pod, a restart, start or stop, a snapshot or a backup. Tasks are stored
// cluster-wide; the server that runs a pod runs its tasks, so they follow the
// pod when it moves. Each server keeps the run history of its own tasks.
package schedules

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // CRON_TZ= works on servers without zoneinfo

	"github.com/robfig/cron/v3"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/backup"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/snapshots"
	"github.com/mathiassol/cloudify/internal/store"
)

// Actions a task can perform.
const (
	ActionCommand  = "command"
	ActionRestart  = "restart"
	ActionStart    = "start"
	ActionStop     = "stop"
	ActionSnapshot = "snapshot"
	ActionBackup   = "backup"
	// ActionConsole types the command into the pod's console (game servers).
	ActionConsole = "console"
)

var actions = map[string]string{
	ActionCommand:  "Run a command",
	ActionRestart:  "Restart",
	ActionStart:    "Start",
	ActionStop:     "Stop",
	ActionSnapshot: "Take a snapshot",
	ActionBackup:   "Back up",
	ActionConsole:  "Type a console command",
}

const (
	// CatchUp is how late a run may start after its time (the server was
	// busy or restarting); older missed runs are skipped.
	CatchUp = 10 * time.Minute
	// DefaultTimeout limits a command run.
	DefaultTimeout = 10 * time.Minute
	maxTimeout     = 24 * time.Hour
	keepRuns       = 50
	maxOutput      = 8 << 10
)

// Task is a scheduled job for one pod.
type Task struct {
	ID      string `json:"id"`
	Pod     string `json:"pod"`
	Name    string `json:"name"`
	Cron    string `json:"cron"` // 5 fields or @daily/@hourly/@every 6h, optionally "CRON_TZ=Europe/Oslo ..."
	Action  string `json:"action"`
	Command string `json:"command,omitempty"` // shell command (command action) or console line (console action)
	Timeout int    `json:"timeout,omitempty"` // seconds (command action)
	// Warn is typed into the console before a restart or stop, WarnSeconds
	// before it happens (game servers: "say Restarting in 1 minute").
	Warn        string `json:"warn,omitempty"`
	WarnSeconds int    `json:"warnSeconds,omitempty"`
	Enabled     bool   `json:"enabled"`

	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
	UpdatedBy string    `json:"updatedBy,omitempty"`
	Last      *Result   `json:"last,omitempty"`
}

// Result summarises the latest run of a task.
type Result struct {
	At       time.Time `json:"at"`
	OK       bool      `json:"ok"`
	Skipped  bool      `json:"skipped,omitempty"`
	Message  string    `json:"message,omitempty"`
	Duration float64   `json:"duration"` // seconds
}

// Run is one execution of a task, kept on the server that ran it.
type Run struct {
	ID         string    `json:"id"`
	Task       string    `json:"task"`
	Pod        string    `json:"pod"`
	Action     string    `json:"action"`
	Trigger    string    `json:"trigger"` // schedule | manual
	By         string    `json:"by,omitempty"`
	Node       string    `json:"node"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
	Running    bool      `json:"running,omitempty"`
	OK         bool      `json:"ok"`
	Skipped    bool      `json:"skipped,omitempty"`
	ExitCode   *int      `json:"exitCode,omitempty"`
	Output     string    `json:"output,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// state remembers, per task, the last schedule time this server handled.
type state struct {
	ID      string    `json:"id"`
	LastDue time.Time `json:"lastDue"`
	Spec    string    `json:"spec"`
}

// podOps is what tasks need from the pods module.
type podOps interface {
	Get(name string) (pods.Pod, bool)
	ExecLocal(ctx context.Context, pod, shell string, stdin io.Reader, stdout io.Writer, timeout time.Duration) (string, int, error)
	Act(name, action string) error
	ConsoleLocal(name, line string) error
}

// Module implements core.Module.
type Module struct {
	c     *core.Core
	log   *slog.Logger
	tasks store.Collection[Task]
	runs  store.Collection[Run]
	state store.Collection[state]
	pods  podOps
	pm    *pods.Module // request forwarding to the pod's server

	now     func() time.Time
	mu      sync.Mutex
	running map[string]bool // task id -> run in progress
	cancel  context.CancelFunc
	runCtx  context.Context
	wg      sync.WaitGroup
}

// New returns the module.
func New() *Module { return &Module{now: time.Now, running: map[string]bool{}} }

func (m *Module) Name() string { return "schedules" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "schedules")
	m.tasks = store.NewCollection[Task](c.Store, "schedules")
	m.runs = store.NewCollection[Run](c.Store, "local.schedule_runs")
	m.state = store.NewCollection[state](c.Store, "local.schedule_state")
	if pm, ok := c.Module("pods").(*pods.Module); ok {
		m.pm, m.pods = pm, pm
	}
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	m.runCtx = ctx
	// Runs cut off by a restart are marked as interrupted.
	if all, err := m.runs.List(); err == nil {
		for _, r := range all {
			if r.Running {
				r.Running, r.OK, r.Error, r.FinishedAt = false, false, "interrupted: the server restarted", m.now().UTC()
				_ = m.runs.Put(r.ID, r)
			}
		}
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.tick()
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

var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// Parse validates a schedule.
func Parse(spec string) (cron.Schedule, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, fmt.Errorf("empty schedule")
	}
	s, err := parser.Parse(spec)
	if err != nil {
		return nil, err
	}
	// Refuse schedules that would run more than once a minute.
	if t := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC); s.Next(s.Next(t)).Sub(s.Next(t)) < time.Minute {
		return nil, fmt.Errorf("runs more often than once a minute")
	}
	return s, nil
}

// Next returns when a task runs next (zero if disabled or invalid).
func (m *Module) Next(t Task) time.Time {
	if !t.Enabled {
		return time.Time{}
	}
	s, err := Parse(t.Cron)
	if err != nil {
		return time.Time{}
	}
	return s.Next(m.now())
}

// tick starts the tasks of local pods that are due.
func (m *Module) tick() {
	if m.pods == nil {
		return
	}
	all, err := m.tasks.List()
	if err != nil {
		return
	}
	now := m.now()
	for _, t := range all {
		p, ok := m.pods.Get(t.Pod)
		if !ok {
			// The pod was deleted: its tasks go with it (after a grace period,
			// in case the pod has not reached this server yet).
			if now.Sub(t.CreatedAt) > 10*time.Minute {
				_ = m.tasks.Delete(t.ID)
			}
			continue
		}
		if p.Node != m.c.NodeID || !t.Enabled {
			continue
		}
		sched, err := Parse(t.Cron)
		if err != nil {
			continue
		}
		st, ok, _ := m.state.Get(t.ID)
		if !ok || st.Spec != t.Cron {
			// New task, a changed schedule, or one that just moved here: start
			// counting from now.
			_ = m.state.Put(t.ID, state{ID: t.ID, LastDue: now, Spec: t.Cron})
			continue
		}
		due := sched.Next(st.LastDue)
		if due.After(now) {
			continue
		}
		// Find the latest time that has passed; older missed runs are skipped.
		for n := sched.Next(due); !n.After(now); n = sched.Next(n) {
			due = n
		}
		_ = m.state.Put(t.ID, state{ID: t.ID, LastDue: due, Spec: t.Cron})
		if now.Sub(due) > CatchUp {
			m.record(t, Run{Trigger: "schedule", Skipped: true, Error: fmt.Sprintf("missed the run at %s (the server was down)", due.Format(time.RFC3339))})
			continue
		}
		_, _ = m.Trigger(t, "schedule", "")
	}
}

// Trigger starts a run in the background. It refuses to overlap with a run
// of the same task that is still going.
func (m *Module) Trigger(t Task, trigger, by string) (Run, error) {
	m.mu.Lock()
	if m.running[t.ID] {
		m.mu.Unlock()
		r := m.record(t, Run{Trigger: trigger, By: by, Skipped: true, Error: "skipped: the previous run is still going"})
		return r, nil
	}
	m.running[t.ID] = true
	m.mu.Unlock()
	r := Run{ID: ids.New(), Task: t.ID, Pod: t.Pod, Action: t.Action, Trigger: trigger, By: by, Node: m.c.NodeID,
		StartedAt: m.now().UTC(), Running: true}
	_ = m.runs.Put(r.ID, r)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer func() {
			m.mu.Lock()
			delete(m.running, t.ID)
			m.mu.Unlock()
		}()
		out, code, err := m.execute(m.ctx(), t)
		r.Running, r.FinishedAt, r.Output, r.ExitCode = false, m.now().UTC(), tail(out, maxOutput), code
		r.OK = err == nil
		if err != nil {
			r.Error = err.Error()
		}
		m.finish(t, r)
	}()
	return r, nil
}

// execute performs a task's action on this server.
func (m *Module) execute(ctx context.Context, t Task) (string, *int, error) {
	p, ok := m.pods.Get(t.Pod)
	if !ok {
		return "", nil, fmt.Errorf("pod %s no longer exists", t.Pod)
	}
	switch t.Action {
	case ActionCommand:
		if p.Status.Phase != pods.PhaseRunning {
			return "", nil, fmt.Errorf("pod is %s, not running", p.Status.Phase)
		}
		timeout := DefaultTimeout
		if t.Timeout > 0 {
			timeout = time.Duration(t.Timeout) * time.Second
		}
		out, code, err := m.pods.ExecLocal(ctx, t.Pod, t.Command, nil, nil, timeout)
		if err != nil {
			return out, nil, err
		}
		if code != 0 {
			return out, &code, fmt.Errorf("exited with code %d", code)
		}
		return out, &code, nil
	case ActionConsole:
		return "", nil, m.pods.ConsoleLocal(t.Pod, t.Command)
	case ActionRestart, ActionStart, ActionStop:
		if t.Warn != "" && p.Status.Phase == pods.PhaseRunning {
			if err := m.pods.ConsoleLocal(t.Pod, t.Warn); err == nil && t.WarnSeconds > 0 {
				select {
				case <-ctx.Done():
					return "", nil, ctx.Err()
				case <-time.After(time.Duration(t.WarnSeconds) * time.Second):
				}
			}
		}
		return "", nil, m.pods.Act(t.Pod, t.Action)
	case ActionSnapshot:
		sm, ok := m.c.Module("snapshots").(*snapshots.Module)
		if !ok {
			return "", nil, fmt.Errorf("snapshots are not available")
		}
		s, err := sm.Take(ctx, t.Pod, "scheduled: "+t.Name)
		if err != nil {
			return "", nil, err
		}
		return "snapshot " + s.ID, nil, nil
	case ActionBackup:
		bm, ok := m.c.Module("backup").(*backup.Module)
		if !ok {
			return "", nil, fmt.Errorf("backups are not available")
		}
		r, err := bm.Backup(ctx, t.Pod, "schedule", "")
		switch {
		case err != nil && err.Error() == "no backup plan":
			return "", nil, fmt.Errorf("the pod has no backup plan: set one up in its Backups tab")
		case err != nil && err.Error() == "busy":
			return "", nil, fmt.Errorf("a backup of this pod is already running")
		case err != nil:
			return "", nil, err
		}
		if r.Error != "" {
			return "", nil, fmt.Errorf("%s", r.Error)
		}
		return fmt.Sprintf("backup %s: %d files, %s added", r.Snapshot, r.Files, byteSize(r.Added)), nil, nil
	}
	return "", nil, fmt.Errorf("unknown action %q", t.Action)
}

// record stores a run that did not execute (skipped).
func (m *Module) record(t Task, r Run) Run {
	r.ID, r.Task, r.Pod, r.Action, r.Node = ids.New(), t.ID, t.Pod, t.Action, m.c.NodeID
	r.StartedAt = m.now().UTC()
	r.FinishedAt = r.StartedAt
	m.finish(t, r)
	return r
}

// finish saves a run, updates the task's summary and alerts on failures.
func (m *Module) finish(t Task, r Run) {
	_ = m.runs.Put(r.ID, r)
	m.prune(t.ID)
	res := Result{At: r.StartedAt, OK: r.OK, Skipped: r.Skipped, Message: r.Error, Duration: r.FinishedAt.Sub(r.StartedAt).Seconds()}
	if r.OK && r.Output != "" {
		res.Message = firstLine(r.Output)
	}
	_, _ = m.tasks.PatchLive(t.ID, map[string]any{"last": res})
	key := "task:" + t.ID
	switch {
	case r.Skipped:
		m.log.Info("scheduled task skipped", "task", t.Name, "pod", t.Pod, "why", r.Error)
	case !r.OK:
		m.log.Warn("scheduled task failed", "task", t.Name, "pod", t.Pod, "err", r.Error)
		m.c.RaiseAlert(core.Alert{Kind: "task.failed", Severity: core.SeverityWarning, Key: key, Resource: "pod:" + t.Pod,
			Title: fmt.Sprintf("Scheduled task %q failed on %s", t.Name, t.Pod), Message: strings.TrimSpace(r.Error + "\n" + tail(r.Output, 500)),
			Link: "/pods/" + t.Pod + "?tab=schedule"})
	case t.Last != nil && !t.Last.OK && !t.Last.Skipped:
		m.c.RaiseAlert(core.Alert{Kind: "task.ok", Key: key, Resolved: true, Resource: "pod:" + t.Pod,
			Title: fmt.Sprintf("Scheduled task %q works again on %s", t.Name, t.Pod), Link: "/pods/" + t.Pod + "?tab=schedule"})
	}
}

// prune keeps the newest runs of a task.
func (m *Module) prune(task string) {
	runs, err := m.runs.FindBy("task", task)
	if err != nil || len(runs) <= keepRuns {
		return
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].StartedAt.After(runs[j].StartedAt) })
	for _, r := range runs[keepRuns:] {
		_ = m.runs.Delete(r.ID)
	}
}

// Runs returns a task's runs on this server, newest first.
func (m *Module) Runs(task string) ([]Run, error) {
	runs, err := m.runs.FindBy("task", task)
	if err != nil {
		return nil, err
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].StartedAt.After(runs[j].StartedAt) })
	return runs, nil
}

// Input creates or changes a task.
type Input struct {
	Pod         *string `json:"pod,omitempty"`
	Name        *string `json:"name,omitempty"`
	Cron        *string `json:"cron,omitempty"`
	Action      *string `json:"action,omitempty"`
	Command     *string `json:"command,omitempty"`
	Timeout     *int    `json:"timeout,omitempty"`
	Enabled     *bool   `json:"enabled,omitempty"`
	Warn        *string `json:"warn,omitempty"`
	WarnSeconds *int    `json:"warnSeconds,omitempty"`
}

// apply validates in onto t.
func (m *Module) apply(t *Task, in Input) error {
	if in.Pod != nil {
		t.Pod = strings.TrimSpace(*in.Pod)
	}
	if in.Name != nil {
		t.Name = strings.TrimSpace(*in.Name)
	}
	if in.Cron != nil {
		t.Cron = strings.Join(strings.Fields(*in.Cron), " ")
	}
	if in.Action != nil {
		t.Action = *in.Action
	}
	if in.Command != nil {
		t.Command = strings.TrimSpace(*in.Command)
	}
	if in.Timeout != nil {
		t.Timeout = *in.Timeout
	}
	if in.Enabled != nil {
		t.Enabled = *in.Enabled
	}
	if in.Warn != nil {
		t.Warn = strings.TrimSpace(*in.Warn)
	}
	if in.WarnSeconds != nil {
		t.WarnSeconds = *in.WarnSeconds
	}
	hasConsole := true
	if m.pods != nil {
		p, ok := m.pods.Get(t.Pod)
		if !ok {
			return api.BadRequest("unknown pod %q", t.Pod)
		}
		hasConsole = p.Console
	}
	if (t.Action == ActionConsole || t.Warn != "") && !hasConsole {
		return api.BadRequest("%s has no console: turn it on in its settings first", t.Pod)
	}
	if t.Action == ActionConsole && (t.Command == "" || len(t.Command) > 4096 || strings.ContainsAny(t.Command, "\r\n")) {
		return api.BadRequest("a console command is one line of up to 4096 characters")
	}
	if t.Action != ActionRestart && t.Action != ActionStop {
		t.Warn, t.WarnSeconds = "", 0
	}
	if t.WarnSeconds < 0 || t.WarnSeconds > 3600 || strings.ContainsAny(t.Warn, "\r\n") {
		return api.BadRequest("the warning is one line, given 0 to 3600 seconds ahead")
	}
	if t.Name == "" || len(t.Name) > 80 {
		return api.BadRequest("give the task a name (up to 80 characters)")
	}
	if all, err := m.tasks.List(); err == nil {
		for _, o := range all {
			if o.ID != t.ID && o.Pod == t.Pod && strings.EqualFold(o.Name, t.Name) {
				return api.Conflict("%s already has a task named %q", t.Pod, t.Name)
			}
		}
	}
	if _, err := Parse(t.Cron); err != nil {
		return api.BadRequest("schedule %q: %v", t.Cron, err)
	}
	if _, ok := actions[t.Action]; !ok {
		return api.BadRequest("action must be one of command, restart, start, stop, snapshot, backup")
	}
	if t.Action == ActionCommand {
		if t.Command == "" || len(t.Command) > 4096 {
			return api.BadRequest("a command is required (up to 4096 characters)")
		}
		if t.Timeout < 0 || time.Duration(t.Timeout)*time.Second > maxTimeout {
			return api.BadRequest("timeout must be between 0 (10 minutes) and 86400 seconds")
		}
	} else if t.Action != ActionConsole {
		t.Command, t.Timeout = "", 0
	} else {
		t.Timeout = 0
	}
	return nil
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

func byteSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
