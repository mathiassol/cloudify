package schedules

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
)

type fakePods struct {
	mu    sync.Mutex
	pod   pods.Pod
	execs []string
	lines []string
	acts  []string
	code  int
}

func (f *fakePods) Get(name string) (pods.Pod, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pod, name == f.pod.Name
}

func (f *fakePods) ExecLocal(_ context.Context, _, shell string, _ io.Reader, _ io.Writer, _ time.Duration) (string, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, shell)
	return "saved the world\n", f.code, nil
}

func (f *fakePods) Act(_, action string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acts = append(f.acts, action)
	return nil
}

func (f *fakePods) ConsoleLocal(_, line string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lines = append(f.lines, line)
	f.acts = append(f.acts, "console")
	return nil
}

func newMod(t *testing.T) (*Module, *fakePods, *time.Time) {
	st, err := store.OpenMemory(fmt.Sprintf("sch%d", rand.Int63()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	c := core.New(core.Config{NodeID: "n1"}, st, nil)
	m := New()
	if err := m.Init(c); err != nil {
		t.Fatal(err)
	}
	fp := &fakePods{pod: pods.Pod{Name: "mc", Node: "n1"}}
	fp.pod.Status.Phase = pods.PhaseRunning
	m.pods = fp
	now := time.Date(2026, 12, 4, 3, 58, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	return m, fp, &now
}

func ptr[T any](v T) *T { return &v }

func (m *Module) waitIdle(t *testing.T) {
	t.Helper()
	for i := 0; i < 200; i++ {
		m.mu.Lock()
		n := len(m.running)
		m.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("run did not finish")
}

func TestParse(t *testing.T) {
	for _, ok := range []string{"0 4 * * *", "@daily", "@every 6h", "CRON_TZ=Europe/Oslo 30 3 * * 1-5", "*/15 * * * *"} {
		if _, err := Parse(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "61 * * * *", "* * *", "@every 10s", "CRON_TZ=Mars/Base 0 4 * * *"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestValidation(t *testing.T) {
	m, _, _ := newMod(t)
	base := Input{Pod: ptr("mc"), Name: ptr("save"), Cron: ptr("0 4 * * *"), Action: ptr(ActionCommand), Command: ptr("rcon-cli save-all")}
	var tk Task
	if err := m.apply(&tk, base); err != nil {
		t.Fatal(err)
	}
	cases := map[string]Input{
		"unknown pod":   {Pod: ptr("nope")},
		"no command":    {Command: ptr("")},
		"bad action":    {Action: ptr("reboot")},
		"bad schedule":  {Cron: ptr("every day")},
		"long timeout":  {Timeout: ptr(100000)},
		"missing name":  {Name: ptr(" ")},
		"too frequent?": {Cron: ptr("@every 30s")},
	}
	for name, in := range cases {
		c := tk
		if err := m.apply(&c, in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c := tk
	if err := m.apply(&c, Input{Action: ptr(ActionRestart)}); err != nil || c.Command != "" {
		t.Errorf("restart keeps a command: %+v %v", c, err)
	}
}

func TestTickRunsDueTasks(t *testing.T) {
	m, fp, now := newMod(t)
	tk := Task{ID: "t1", Pod: "mc", Name: "save", Cron: "0 4 * * *", Action: ActionCommand, Command: "rcon-cli save-all", Enabled: true, CreatedAt: *now}
	if err := m.tasks.Put(tk.ID, tk); err != nil {
		t.Fatal(err)
	}
	m.tick() // 03:58: starts counting
	*now = now.Add(time.Minute)
	m.tick() // 03:59: not yet
	if len(fp.execs) != 0 {
		t.Fatal("ran too early")
	}
	*now = now.Add(90 * time.Second) // 04:00:30
	m.tick()
	m.waitIdle(t)
	m.tick() // same minute again: no second run
	m.waitIdle(t)
	if len(fp.execs) != 1 || fp.execs[0] != "rcon-cli save-all" {
		t.Fatalf("execs = %v", fp.execs)
	}
	runs, _ := m.Runs("t1")
	if len(runs) != 1 || !runs[0].OK || !strings.Contains(runs[0].Output, "saved") || runs[0].Trigger != "schedule" {
		t.Fatalf("runs = %+v", runs)
	}
	got, _, _ := m.tasks.Get("t1")
	if got.Last == nil || !got.Last.OK || got.Last.Message != "saved the world" {
		t.Fatalf("last = %+v", got.Last)
	}

	// The server was down for two days: one run is skipped, not 2 replayed.
	*now = now.Add(46 * time.Hour) // 02:00:30, the 04:00 run of yesterday is 22h old
	m.tick()
	m.waitIdle(t)
	if len(fp.execs) != 1 {
		t.Fatalf("replayed missed runs: %v", fp.execs)
	}
	runs, _ = m.Runs("t1")
	if len(runs) != 2 || !runs[0].Skipped || !strings.Contains(runs[0].Error, "missed") {
		t.Fatalf("missed run not recorded: %+v", runs[0])
	}

	// A failing command is recorded with its exit code.
	fp.code = 3
	*now = now.Add(24 * time.Hour)
	*now = time.Date(now.Year(), now.Month(), now.Day(), 4, 1, 0, 0, time.UTC)
	m.tick()
	m.waitIdle(t)
	runs, _ = m.Runs("t1")
	if runs[0].OK || runs[0].ExitCode == nil || *runs[0].ExitCode != 3 {
		t.Fatalf("failure not recorded: %+v", runs[0])
	}

	// Tasks of pods on other servers, and disabled tasks, do not run here.
	fp.pod.Node = "n2"
	*now = now.Add(24 * time.Hour)
	m.tick()
	fp.pod.Node = "n1"
	tk.Enabled = false
	_ = m.tasks.Put(tk.ID, tk)
	*now = now.Add(24 * time.Hour)
	m.tick()
	m.waitIdle(t)
	if len(fp.execs) != 2 {
		t.Fatalf("ran elsewhere or while disabled: %v", fp.execs)
	}
}

func TestActionsAndOverlap(t *testing.T) {
	m, fp, now := newMod(t)
	tk := Task{ID: "r1", Pod: "mc", Name: "nightly restart", Cron: "@daily", Action: ActionRestart, Enabled: true, CreatedAt: *now}
	_ = m.tasks.Put(tk.ID, tk)
	if _, err := m.Trigger(tk, "manual", "u"); err != nil {
		t.Fatal(err)
	}
	m.waitIdle(t)
	if len(fp.acts) != 1 || fp.acts[0] != "restart" {
		t.Fatalf("acts = %v", fp.acts)
	}
	// A run that is still going is not started twice.
	m.mu.Lock()
	m.running["r1"] = true
	m.mu.Unlock()
	r, _ := m.Trigger(tk, "manual", "u")
	if !r.Skipped {
		t.Fatalf("overlap not skipped: %+v", r)
	}
	m.mu.Lock()
	delete(m.running, "r1")
	m.mu.Unlock()

	// A command needs a running pod.
	fp.pod.Status.Phase = pods.PhaseStopped
	ct := Task{ID: "c1", Pod: "mc", Name: "say", Cron: "@hourly", Action: ActionCommand, Command: "say hi", Enabled: true}
	_ = m.tasks.Put(ct.ID, ct)
	_, _ = m.Trigger(ct, "manual", "u")
	m.waitIdle(t)
	runs, _ := m.Runs("c1")
	if len(runs) != 1 || runs[0].OK || !strings.Contains(runs[0].Error, "not running") {
		t.Fatalf("stopped pod: %+v", runs)
	}
}

func TestPruneAndPodDeleted(t *testing.T) {
	m, fp, now := newMod(t)
	tk := Task{ID: "p1", Pod: "mc", Name: "x", Cron: "@hourly", Action: ActionStart, Enabled: true, CreatedAt: *now}
	_ = m.tasks.Put(tk.ID, tk)
	for i := 0; i < keepRuns+5; i++ {
		*now = now.Add(time.Second)
		m.record(tk, Run{Trigger: "manual", Skipped: true, Error: "x"})
	}
	if runs, _ := m.Runs("p1"); len(runs) != keepRuns {
		t.Fatalf("kept %d runs", len(runs))
	}
	fp.pod.Name = "gone"
	*now = now.Add(11 * time.Minute)
	m.tick()
	if _, ok, _ := m.tasks.Get("p1"); ok {
		t.Fatal("task of a deleted pod kept")
	}
}

func TestConsoleActions(t *testing.T) {
	m, fp, _ := newMod(t)
	in := Input{Pod: ptr("mc"), Name: ptr("announce"), Cron: ptr("@hourly"), Action: ptr(ActionConsole), Command: ptr("say hello")}
	var tk Task
	if err := m.apply(&tk, in); err == nil {
		t.Fatal("console task accepted for a pod without a console")
	}
	fp.mu.Lock()
	fp.pod.Console, fp.pod.Status.Phase = true, pods.PhaseRunning
	fp.mu.Unlock()
	if err := m.apply(&tk, in); err != nil || tk.Command != "say hello" {
		t.Fatalf("console task: %+v %v", tk, err)
	}
	if c := tk; m.apply(&c, Input{Command: ptr("a\nb")}) == nil {
		t.Fatal("two lines accepted")
	}
	tk.ID, tk.Enabled = "con1", true
	_ = m.tasks.Put(tk.ID, tk)
	_, _ = m.Trigger(tk, "manual", "u")
	m.waitIdle(t)
	// A restart warns first.
	var rt Task
	if err := m.apply(&rt, Input{Pod: ptr("mc"), Name: ptr("nightly"), Cron: ptr("@daily"), Action: ptr(ActionRestart), Warn: ptr("say Restarting now"), WarnSeconds: ptr(0)}); err != nil {
		t.Fatal(err)
	}
	rt.ID, rt.Enabled = "rs1", true
	_ = m.tasks.Put(rt.ID, rt)
	_, _ = m.Trigger(rt, "manual", "u")
	m.waitIdle(t)
	fp.mu.Lock()
	defer fp.mu.Unlock()
	if strings.Join(fp.lines, "|") != "say hello|say Restarting now" || strings.Join(fp.acts, ",") != "console,console,restart" {
		t.Fatalf("lines %v acts %v", fp.lines, fp.acts)
	}
	if !canWrite(&authz.Principal{Grants: []authz.Grant{{Action: "pods.manage", Resource: "*"}}}, Task{Pod: "mc", Action: ActionRestart}) ||
		canWrite(&authz.Principal{Grants: []authz.Grant{{Action: "pods.manage", Resource: "*"}}}, rt) {
		t.Fatal("a restart warning needs the console permission")
	}
}
