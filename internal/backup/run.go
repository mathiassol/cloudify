package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/fsutil"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/secrets"
	"github.com/mathiassol/cloudify/internal/snapshots"
)

// meta describes a backup; it is stored inside the snapshot.
type meta struct {
	Format    int       `json:"format"`
	Pod       string    `json:"pod"`
	CreatedAt time.Time `json:"createdAt"`
	Isolation string    `json:"isolation"`
	PodDir    string    `json:"podDir"` // where the pod's files were (paths in the snapshot are absolute)
	App       string    `json:"app,omitempty"`
	DumpFile  string    `json:"dumpFile,omitempty"`
	// Excluded volumes are covered by the dump and start empty on restore.
	Excluded []string `json:"excluded,omitempty"`
	// Point-in-time restore: PostgreSQL's base backup, or where the MySQL
	// binary log stood when the dump was taken.
	BaseFile   string `json:"baseFile,omitempty"`
	BinlogFile string `json:"binlogFile,omitempty"`
	BinlogPos  int64  `json:"binlogPos,omitempty"`
}

// podSecret is a pod secret inside a backup. The repository is encrypted
// with the recovery key, so values are stored as-is: a restore must work on a
// rebuilt cluster that has a different cluster key.
type podSecret struct {
	Name        string `json:"name"`
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

func (m *Module) stageDir(pod string) string { return filepath.Join(m.dir, "stage", pod) }

func (m *Module) newRun(kind, pod, dest, trigger, by string) (Run, error) {
	r := Run{ID: ids.Sortable(), Kind: kind, Pod: pod, Node: m.c.NodeID, Destination: dest, Trigger: trigger,
		Status: RunRunning, StartedAt: m.Now().UTC(), By: by}
	return r, m.runs.Put(r.ID, r)
}

func (m *Module) progress(r *Run, msg string) {
	r.Message = msg
	_ = m.runs.Patch(r.ID, map[string]any{"message": msg})
}

// finish records the outcome and raises or resolves the alert.
func (m *Module) finish(r *Run, err error) {
	r.FinishedAt = m.Now().UTC()
	r.Status = RunOK
	if err != nil {
		r.Status, r.Error = RunFailed, err.Error()
	}
	_ = m.runs.Put(r.ID, *r)
	key := "backup:" + r.Pod
	what := map[string]string{"backup": "Backup", "verify": "Test restore", "restore": "Restore"}[r.Kind]
	if err != nil {
		m.log.Warn(r.Kind+" failed", "pod", r.Pod, "err", err)
		if r.Kind != "restore" || r.Trigger == "schedule" {
			m.c.RaiseAlert(core.Alert{Kind: "backup.failed", Severity: core.SeverityWarning, Key: key, Resource: "pod:" + r.Pod,
				Title: what + " failed: " + r.Pod, Message: err.Error(), Link: "/pods/" + r.Pod})
		}
		return
	}
	m.log.Info(r.Kind+" finished", "pod", r.Pod, "snapshot", r.Snapshot, "files", r.Files, "added", r.Added)
	if r.Kind != "restore" {
		m.c.RaiseAlert(core.Alert{Kind: "backup.ok", Key: key, Resolved: true, Resource: "pod:" + r.Pod,
			Title: "Backups of " + r.Pod + " work again", Link: "/pods/" + r.Pod})
	}
}

// StartBackup records a backup run and performs it in the background.
func (m *Module) StartBackup(pod, trigger, by string) (Run, error) {
	pl, ok := m.PlanFor(pod)
	if !ok {
		return Run{}, api.BadRequest("this pod has no backup plan")
	}
	if !m.lock(pod).TryLock() {
		return Run{}, api.E(409, "busy", "a backup or restore of this pod is already running")
	}
	r, err := m.newRun("backup", pod, pl.Destination, trigger, by)
	if err != nil {
		m.lock(pod).Unlock()
		return Run{}, err
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer m.lock(pod).Unlock()
		m.finish(&r, m.backup(m.ctx(), &r, pl))
	}()
	return r, nil
}

// Backup runs a backup synchronously (scheduler).
func (m *Module) Backup(ctx context.Context, pod, trigger, by string) (Run, error) {
	pl, ok := m.PlanFor(pod)
	if !ok {
		return Run{}, errors.New("no backup plan")
	}
	lk := m.lock(pod)
	if !lk.TryLock() {
		return Run{}, errors.New("busy")
	}
	defer lk.Unlock()
	r, err := m.newRun("backup", pod, pl.Destination, trigger, by)
	if err != nil {
		return r, err
	}
	err = m.backup(ctx, &r, pl)
	m.finish(&r, err)
	return r, err
}

func (m *Module) backup(ctx context.Context, r *Run, pl Plan) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Hour)
	defer cancel()
	p, ok := m.pods.Get(pl.Pod)
	if !ok {
		return errors.New("the pod no longer exists")
	}
	if p.Node != m.c.NodeID {
		return errors.New("the pod moved to another server")
	}
	d, ok, _ := m.dests.Get(pl.Destination)
	if !ok {
		return errors.New("the backup destination was removed")
	}
	m.progress(r, "connecting to "+d.Name)
	repo, err := m.connect(ctx, d)
	if err != nil {
		return err
	}
	if !d.Ready {
		_ = m.dests.Patch(d.ID, map[string]any{"ready": true})
	}

	// Stage: the pod's spec, secrets and dumps.
	stage := m.stageDir(p.Name)
	_ = os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	md := meta{Format: 1, Pod: p.Name, CreatedAt: m.Now().UTC(), Isolation: p.Isolation, PodDir: m.podDir}
	spec := p
	spec.Status = pods.Status{}
	if err := writeJSON(filepath.Join(stage, "spec.json"), spec); err != nil {
		return err
	}
	sec, err := m.podSecrets(p.Name)
	if err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(stage, "secrets.json"), sec); err != nil {
		return err
	}

	running := p.Status.Phase == pods.PhaseRunning
	app := detect(p)
	if pl.Dumps == "off" {
		app = nil
	}
	var warnings []string
	pitr, _, _ := m.pitrStates().Get(p.Name)
	pitrOn := pl.PointInTime && pitr.Active && app != nil
	if pitrOn && pitr.Engine == EngineMySQL {
		k := *app
		k.Dump = myPITRDump // records the binary log position
		app = &k
	}
	if app != nil && running {
		r.App = app.Name
		if app.Dump != "" {
			m.progress(r, "taking a "+app.Name)
			if err := m.dump(ctx, p.Name, app, stage); err != nil {
				return fmt.Errorf("%s failed: %w", app.Name, err)
			}
			md.App, md.DumpFile, md.Excluded = app.Name, app.DumpFile, app.dataVolumes(p)
			if pitrOn && pitr.Engine == EngineMySQL {
				if f, pos, err := binlogPosition(filepath.Join(stage, "dump", app.DumpFile)); err == nil {
					md.BinlogFile, md.BinlogPos = f, pos
				} else {
					warnings = append(warnings, "point-in-time restore cannot start from this backup: "+err.Error())
				}
			}
			if pitrOn && pitr.Engine == EnginePostgres {
				m.progress(r, "taking a base backup for point-in-time restore")
				if err := m.baseBackup(ctx, p.Name, stage); err != nil {
					warnings = append(warnings, "base backup for point-in-time restore failed: "+err.Error())
				} else {
					md.BaseFile = baseFile
				}
			}
		}
		if app.Pre != "" {
			if out, code, err := m.pods.ExecLocal(ctx, p.Name, app.Pre, nil, nil, 5*time.Minute); err != nil || code != 0 {
				warnings = append(warnings, fmt.Sprintf("%s: flush command failed (%s), files backed up as they are", app.Name, execErr(out, code, err)))
			} else {
				md.App = app.Name
			}
		}
	}
	if app != nil && app.Post != "" && running {
		defer m.pods.ExecLocal(context.Background(), p.Name, app.Post, nil, nil, 2*time.Minute)
	}
	if pl.PreHook != "" {
		if !running {
			warnings = append(warnings, "the pod was not running, so the pre-backup command was skipped")
		} else {
			m.progress(r, "running the pre-backup command")
			if out, code, err := m.pods.ExecLocal(ctx, p.Name, pl.PreHook, nil, nil, time.Hour); err != nil || code != 0 {
				return fmt.Errorf("pre-backup command failed: %s", execErr(out, code, err))
			}
		}
	}
	if pl.PostHook != "" && running {
		defer func() {
			out, code, herr := m.pods.ExecLocal(context.Background(), p.Name, pl.PostHook, nil, nil, time.Hour)
			if (herr != nil || code != 0) && err == nil {
				err = fmt.Errorf("backup saved, but the post-backup command failed: %s", execErr(out, code, herr))
			}
		}()
	}
	for _, v := range skipped(p) {
		if !contains(md.Excluded, v) {
			md.Excluded = append(md.Excluded, v)
		}
	}
	if hasVolume(p, walVolume) && !contains(md.Excluded, walVolume) {
		md.Excluded = append(md.Excluded, walVolume) // shipped on its own
	}
	if err := writeJSON(filepath.Join(stage, "meta.json"), md); err != nil {
		return err
	}

	// Files.
	paths := []string{stage}
	base := filepath.Join(m.podDir, p.Name)
	for _, v := range p.Volumes {
		if contains(md.Excluded, v.Name) || v.From != "" {
			continue // a shared volume is backed up with the pod that owns it
		}
		vp := filepath.Join(base, "volumes", v.Name)
		if _, err := os.Stat(vp); err == nil {
			paths = append(paths, vp)
		}
	}
	vmDisk := filepath.Join(base, "vm", "disk.qcow2")
	isVM := p.Isolation == rt.IsolationVM
	if isVM {
		if _, err := os.Stat(vmDisk); err == nil {
			paths = append(paths, vmDisk)
		}
	}
	if pl.Mode == "stop" && running {
		m.progress(r, "stopping the pod for a consistent copy")
		r.StoppedPod = true
		_ = m.runs.Patch(r.ID, map[string]any{"stoppedPod": true})
		if err := m.pods.SetDesired(p.Name, pods.DesiredStopped); err != nil {
			return err
		}
		defer func() {
			_ = m.pods.SetDesired(p.Name, pods.DesiredRunning)
			_ = m.runs.Patch(r.ID, map[string]any{"stoppedPod": false})
		}()
		m.pods.WaitStopped(ctx, p.Name, 2*time.Minute)
	} else if isVM && running {
		resume := snapshots.PauseVM(m.podDir, p.Name)
		defer resume()
	}
	m.progress(r, "uploading changes to "+d.Name)
	sum, err := repo.backup(ctx, host, []string{"cloudify", podTag(p.Name)}, paths)
	if err != nil {
		return explain(d, err)
	}
	r.Snapshot, r.Files, r.Bytes, r.Added = sum.SnapshotID, sum.TotalFilesProcessed, sum.TotalBytesProcessed, sum.DataAddedPacked
	_ = m.runs.Patch(r.ID, map[string]any{"snapshot": r.Snapshot, "files": r.Files, "bytes": r.Bytes, "added": r.Added})
	m.progress(r, "removing old backups")
	// Remote repositories are pruned weekly by one server (maintain); a local
	// folder is a separate repository on each server, so each prunes its own.
	pruneLocal := false
	marker := filepath.Join(m.dir, "pruned-"+d.ID)
	if d.Type == TypeLocal {
		if st, err := os.Stat(marker); err != nil || m.Now().Sub(st.ModTime()) > 7*24*time.Hour {
			pruneLocal = true
		}
	}
	if err := repo.forget(ctx, host, []string{podTag(p.Name)}, pl.Retention, pruneLocal); err != nil {
		warnings = append(warnings, "could not remove old backups: "+err.Error())
	} else if pruneLocal {
		_ = os.WriteFile(marker, nil, 0o600)
		_ = os.Chtimes(marker, m.Now(), m.Now())
	}
	r.Message = strings.Join(warnings, "; ")
	return nil
}

func execErr(out string, code int, err error) string {
	if err != nil {
		return err.Error()
	}
	out = strings.TrimSpace(out)
	if i := strings.LastIndexByte(out, '\n'); i >= 0 && len(out) > 300 {
		out = out[i+1:]
	}
	if len(out) > 300 {
		out = out[len(out)-300:]
	}
	if out == "" {
		return fmt.Sprintf("exit code %d", code)
	}
	return fmt.Sprintf("exit code %d: %s", code, out)
}

// dump streams the app's dump into the stage folder.
func (m *Module) dump(ctx context.Context, pod string, app *appKind, stage string) error {
	dir := filepath.Join(stage, "dump")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, app.DumpFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	errOut, code, err := m.pods.ExecLocal(ctx, pod, app.Dump, nil, f, 6*time.Hour)
	if err != nil || code != 0 {
		return errors.New(execErr(errOut, code, err))
	}
	if st, _ := f.Stat(); st == nil || st.Size() == 0 {
		return errors.New("the dump is empty")
	}
	return f.Sync()
}

func (m *Module) podSecrets(pod string) ([]podSecret, error) {
	docs, err := m.secrets.FindBy("target", pod)
	if err != nil {
		return nil, err
	}
	out := []podSecret{}
	for _, s := range docs {
		if s.Scope != secrets.ScopePod {
			continue
		}
		v, err := m.c.Keys.Open(s.Sealed, []byte("secret:"+s.ID))
		if err != nil {
			return nil, fmt.Errorf("secret %s: %w", s.Name, err)
		}
		out = append(out, podSecret{Name: s.Name, Value: string(v), Description: s.Description})
	}
	return out, nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFile(path, b, 0o600)
}

func contains(l []string, s string) bool {
	for _, v := range l {
		if v == s {
			return true
		}
	}
	return false
}

// ---- restore ----

// RestoreInput selects a backup and where it goes.
type RestoreInput struct {
	Destination string `json:"destination"`
	Snapshot    string `json:"snapshot"` // restic snapshot id (or prefix); empty = latest of Pod
	Pod         string `json:"pod"`      // the backed-up pod
	As          string `json:"as,omitempty"`
	Node        string `json:"node,omitempty"`
	// TargetTime restores a database to this moment (RFC 3339): the last
	// backup before it, then its change log up to it.
	TargetTime string `json:"targetTime,omitempty"`
}

// StartRestore records a restore run and performs it in the background on
// this server.
func (m *Module) StartRestore(in RestoreInput, by string) (Run, error) {
	target := in.As
	if target == "" {
		target = in.Pod
	}
	if !m.lock(target).TryLock() {
		return Run{}, api.E(409, "busy", "a backup or restore of this pod is already running")
	}
	r, err := m.newRun("restore", in.Pod, in.Destination, "manual", by)
	if err != nil {
		m.lock(target).Unlock()
		return r, err
	}
	r.Target = target
	_ = m.runs.Patch(r.ID, map[string]any{"target": target})
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer m.lock(target).Unlock()
		m.finish(&r, m.restore(m.ctx(), &r, in, target))
	}()
	return r, nil
}

// fetch restores a snapshot into a fresh folder and reads its metadata.
// The returned function removes the folder.
func (m *Module) fetch(ctx context.Context, r *Run, d Destination, snapshotID, pod string) (string, *Snapshot, meta, pods.Pod, []podSecret, func(), error) {
	var md meta
	var spec pods.Pod
	none := func() {}
	repo, err := m.repoFor(ctx, d)
	if err != nil {
		return "", nil, md, spec, nil, none, err
	}
	snaps, err := repo.snapshots(ctx, "", []string{podTag(pod)})
	if err != nil {
		return "", nil, md, spec, nil, none, explain(d, err)
	}
	var snap *Snapshot
	for i := range snaps {
		s := &snaps[i]
		if snapshotID == "" || s.ID == snapshotID || strings.HasPrefix(s.ID, snapshotID) {
			if snap == nil || (snapshotID == "" && s.Time.After(snap.Time)) {
				snap = s
			}
		}
	}
	if snap == nil {
		if d.Type == TypeLocal {
			here := m.c.NodeID
			if n, ok := m.nodes.Get(here); ok {
				here = n.Name
			}
			return "", nil, md, spec, nil, none, fmt.Errorf("%s on %s holds no backup of %s; a local folder only has the backups of the server that wrote them, so restore on that server", d.Path, here, pod)
		}
		return "", nil, md, spec, nil, none, errors.New("no such backup of " + pod)
	}
	r.Snapshot = snap.ID
	_ = m.runs.Patch(r.ID, map[string]any{"snapshot": snap.ID})
	var stagePath string
	for _, p := range snap.Paths {
		if filepath.Base(p) == pod && filepath.Base(filepath.Dir(p)) == "stage" {
			stagePath = p
		}
	}
	if stagePath == "" {
		return "", nil, md, spec, nil, none, errors.New("this snapshot was not made by Cloudify")
	}
	if free, err := freeBytes(m.dir); err == nil && snap.Size > 0 && free < uint64(float64(snap.Size)*1.1)+(1<<30) {
		return "", nil, md, spec, nil, none, fmt.Errorf("not enough free disk space on this server: the backup holds %s, %s free", human(snap.Size), human(int64(free)))
	}
	tmp := filepath.Join(m.dir, "restore", r.ID)
	cleanup := func() { _ = os.RemoveAll(tmp) }
	m.progress(r, "downloading "+human(snap.Size)+" from "+d.Name)
	if err := repo.restore(ctx, snap.ID, tmp, nil); err != nil {
		cleanup()
		return "", nil, md, spec, nil, none, explain(d, err)
	}
	stage := filepath.Join(tmp, stagePath)
	var sec []podSecret
	for name, v := range map[string]any{"meta.json": &md, "spec.json": &spec, "secrets.json": &sec} {
		b, err := os.ReadFile(filepath.Join(stage, name))
		if err == nil {
			err = json.Unmarshal(b, v)
		}
		if err != nil {
			cleanup()
			return "", nil, md, spec, nil, none, fmt.Errorf("backup is incomplete (%s): %w", name, err)
		}
	}
	return tmp, snap, md, spec, sec, cleanup, nil
}

func (m *Module) restore(ctx context.Context, r *Run, in RestoreInput, target string) error {
	// The API checks it; it becomes the pod's folder here.
	if !api.ValidName(target) {
		return fmt.Errorf("invalid pod name %q", target)
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Hour)
	defer cancel()
	d, ok, _ := m.dests.Get(in.Destination)
	if !ok {
		return errors.New("no such backup destination")
	}
	var at time.Time
	var err error
	if in.TargetTime != "" {
		if at, err = time.Parse(time.RFC3339, in.TargetTime); err != nil {
			return fmt.Errorf("target time: %w", err)
		}
		repo, err := m.repoFor(ctx, d)
		if err != nil {
			return err
		}
		snaps, err := repo.snapshots(ctx, "", []string{podTag(in.Pod)})
		if err != nil {
			return explain(d, err)
		}
		s := pitrPick(snaps, at)
		if s == nil {
			return fmt.Errorf("no backup of %s was taken before %s", in.Pod, at.Local().Format(time.RFC1123))
		}
		in.Snapshot = s.ID
	}
	tmp, _, md, spec, sec, cleanup, err := m.fetch(ctx, r, d, in.Snapshot, in.Pod)
	if err != nil {
		return err
	}
	defer cleanup()
	for _, v := range spec.Volumes {
		if v.From == "" && !api.ValidName(v.Name) { // before anything is replaced
			return fmt.Errorf("the backup names a volume %q", v.Name)
		}
	}
	var logDir string
	if !at.IsZero() {
		if md.BaseFile == "" && md.BinlogFile == "" {
			return errors.New("the last backup before that time was taken before point-in-time restore was on; pick a later time")
		}
		m.progress(r, "downloading the change log")
		var shipped time.Time
		if logDir, shipped, err = m.fetchLog(ctx, d, in.Pod, filepath.Join(tmp, "changelog")); err != nil {
			return err
		}
		if at.After(shipped) {
			return fmt.Errorf("the change log reaches %s; pick a time before it", shipped.Local().Format(time.RFC1123))
		}
	}
	m.progress(r, "putting files in place")
	if cur, exists := m.pods.Get(target); exists && cur.Node == m.c.NodeID {
		if err := m.pods.SetDesired(target, pods.DesiredStopped); err != nil {
			return err
		}
		m.pods.WaitStopped(ctx, target, 2*time.Minute)
	}
	srcBase := filepath.Join(tmp, md.PodDir, md.Pod)
	dstBase := filepath.Join(m.podDir, target)
	if err := os.MkdirAll(filepath.Join(dstBase, "volumes"), 0o711); err != nil {
		return err
	}
	for _, v := range spec.Volumes {
		if v.From != "" {
			continue
		}
		if !api.ValidName(v.Name) { // the spec comes from the backup
			return fmt.Errorf("the backup names a volume %q", v.Name)
		}
		dst := filepath.Join(dstBase, "volumes", v.Name)
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
		src := filepath.Join(srcBase, "volumes", v.Name)
		if _, err := os.Stat(src); err == nil {
			if err := os.Rename(src, dst); err != nil {
				return err
			}
		} else if err := os.MkdirAll(dst, 0o755); err != nil { // excluded (dumped) or never created
			return err
		}
	}
	if md.Isolation == rt.IsolationVM {
		src := filepath.Join(srcBase, "vm", "disk.qcow2")
		if _, err := os.Stat(src); err == nil {
			_ = os.MkdirAll(filepath.Join(dstBase, "vm"), 0o700)
			if err := os.Rename(src, filepath.Join(dstBase, "vm", "disk.qcow2")); err != nil {
				return err
			}
		}
	}
	if md.BaseFile != "" && logDir != "" {
		m.progress(r, "laying down the base backup")
		spec.Name = target
		if err := preparePostgres(spec, m.podDir, filepath.Join(filepath.Dir(m.findDump(r.ID, meta{DumpFile: md.DumpFile})), md.BaseFile), logDir, at); err != nil {
			return err
		}
	}
	fsutil.SyncAll()
	if err := m.putSecrets(target, sec); err != nil {
		return err
	}
	now := m.Now().UTC()
	spec.ID, spec.Name = target, target
	spec.Node = m.c.NodeID
	spec.Desired = pods.DesiredRunning
	spec.Generation = int64(m.c.Store.Clock().Now())
	spec.Status = pods.Status{Phase: pods.PhasePending, UpdatedAt: now, Message: "restored from backup " + r.Snapshot[:8]}
	spec.UpdatedAt = now
	if target != md.Pod {
		spec.CreatedAt, spec.Description = now, strings.TrimSpace(spec.Description+" (restored copy of "+md.Pod+")")
	}
	if err := m.pods.Restore(spec); err != nil {
		return err
	}
	if md.BaseFile != "" && logDir != "" {
		// PostgreSQL recovers from the base backup and its WAL by itself.
		if err := m.finishPostgres(ctx, r, target); err != nil {
			return err
		}
		r.Message = "restored to " + at.Local().Format(time.RFC1123)
		return nil
	}
	if md.DumpFile == "" {
		r.Message = "restored; the pod is starting"
		return nil
	}
	app := detect(spec)
	if app == nil || app.Import == "" {
		return errors.New("the backup holds a database dump, but this image is not recognised; import " + md.DumpFile + " by hand")
	}
	if err := m.importDump(ctx, r, target, app, md); err != nil {
		return err
	}
	if md.BinlogFile != "" && logDir != "" {
		if err := m.replayBinlogs(ctx, r, target, logDir, md.BinlogFile, md.BinlogPos, at); err != nil {
			return err
		}
		r.Message = "restored to " + at.Local().Format(time.RFC1123)
	}
	return nil
}

// importDump waits for the database to start and loads the dump.
func (m *Module) importDump(ctx context.Context, r *Run, pod string, app *appKind, md meta) error {
	dumpPath := m.findDump(r.ID, md)
	if dumpPath == "" {
		return errors.New("the dump file is missing from the backup")
	}
	m.progress(r, "waiting for the database to start")
	deadline := time.Now().Add(10 * time.Minute)
	for {
		p, ok := m.pods.Get(pod)
		if ok && p.Status.Phase == pods.PhaseRunning {
			if _, code, err := m.pods.ExecLocal(ctx, pod, app.Ready, nil, nil, 30*time.Second); err == nil && code == 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			return errors.New("the database did not start within 10 minutes; the files are restored, import the dump by hand")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	m.progress(r, "importing the "+app.Name)
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		f, err := os.Open(dumpPath)
		if err != nil {
			return err
		}
		out, code, err := m.pods.ExecLocal(ctx, pod, app.Import, f, nil, 6*time.Hour)
		f.Close()
		if err == nil && code == 0 {
			r.Message = "restored, " + app.Name + " imported"
			return nil
		}
		lastErr = errors.New(execErr(out, code, err))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
	return fmt.Errorf("importing the %s failed: %w", app.Name, lastErr)
}

// findDump locates the dump inside a restored snapshot folder.
func (m *Module) findDump(runID string, md meta) string {
	root := filepath.Join(m.dir, "restore", runID)
	var found string
	_ = filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err == nil && !de.IsDir() && de.Name() == md.DumpFile && filepath.Base(filepath.Dir(p)) == "dump" {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// putSecrets replaces a pod's secrets with the backed-up values, sealed with
// this cluster's key.
func (m *Module) putSecrets(pod string, sec []podSecret) error {
	if old, err := m.secrets.FindBy("target", pod); err == nil {
		for _, d := range old {
			_ = m.secrets.Delete(d.ID)
		}
	}
	now := m.Now().UTC()
	for _, s := range sec {
		id := ids.New()
		sealed, err := m.c.Keys.Seal([]byte(s.Value), []byte("secret:"+id))
		if err != nil {
			return err
		}
		doc := secrets.Secret{ID: id, Name: s.Name, Scope: secrets.ScopePod, Target: pod, Sealed: sealed, Description: s.Description,
			CreatedAt: now, UpdatedAt: now, UpdatedBy: "backup restore", Version: 1}
		if err := m.secrets.Put(id, doc); err != nil {
			return err
		}
	}
	return nil
}

// ---- verify ----

// StartVerify records a test restore and performs it in the background.
func (m *Module) StartVerify(pod, trigger, by string) (Run, error) {
	pl, ok := m.PlanFor(pod)
	if !ok {
		return Run{}, api.BadRequest("this pod has no backup plan")
	}
	if !m.lock(pod).TryLock() {
		return Run{}, api.E(409, "busy", "a backup or restore of this pod is already running")
	}
	r, err := m.newRun("verify", pod, pl.Destination, trigger, by)
	if err != nil {
		m.lock(pod).Unlock()
		return Run{}, err
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer m.lock(pod).Unlock()
		m.finish(&r, m.verify(m.ctx(), &r, pl))
	}()
	return r, nil
}

// Verify restores the latest backup into a scratch folder and checks that
// every file came back and the metadata and dump are readable.
func (m *Module) Verify(ctx context.Context, pod, trigger, by string) (Run, error) {
	pl, ok := m.PlanFor(pod)
	if !ok {
		return Run{}, errors.New("no backup plan")
	}
	lk := m.lock(pod)
	if !lk.TryLock() {
		return Run{}, errors.New("busy")
	}
	defer lk.Unlock()
	r, err := m.newRun("verify", pod, pl.Destination, trigger, by)
	if err != nil {
		return r, err
	}
	err = m.verify(ctx, &r, pl)
	m.finish(&r, err)
	return r, err
}

func (m *Module) verify(ctx context.Context, r *Run, pl Plan) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	defer cancel()
	d, ok, _ := m.dests.Get(pl.Destination)
	if !ok {
		return errors.New("the backup destination was removed")
	}
	tmp, snap, md, _, _, cleanup, err := m.fetch(ctx, r, d, "", pl.Pod)
	if err != nil {
		return err
	}
	defer cleanup()
	m.progress(r, "checking restored files")
	files, bytes := 0, int64(0)
	_ = filepath.WalkDir(tmp, func(p string, de fs.DirEntry, err error) error {
		if err == nil && de.Type().IsRegular() {
			files++
			if fi, err := de.Info(); err == nil {
				bytes += fi.Size()
			}
		}
		return nil
	})
	r.Files, r.Bytes = files, bytes
	if snap.Files > 0 && files != snap.Files {
		return fmt.Errorf("restored %d files, the backup lists %d", files, snap.Files)
	}
	if md.DumpFile != "" {
		p := m.findDump(r.ID, md)
		if p == "" {
			return errors.New("the database dump is missing")
		}
		if st, err := os.Stat(p); err != nil || st.Size() == 0 {
			return errors.New("the database dump is empty")
		}
	}
	r.Message = fmt.Sprintf("restore verified: %d files, %s", files, human(bytes))
	return nil
}

func human(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
