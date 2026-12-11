package backup

import (
	"archive/tar"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
	"github.com/mathiassol/cloudify/internal/store"
)

// Point-in-time restore (opt-in per pod, Plan.PointInTime). Between backups
// the database's change log goes to the backup destination every two
// minutes, so a restore can stop at any moment, not only at a backup:
//
//   - PostgreSQL archives its WAL (gzipped, every minute at least) into a
//     volume of its own (cfy-wal at /var/lib/cloudify-wal). Each backup adds
//     a physical base backup (pg_basebackup). A restore lays down the base
//     backup and replays WAL up to the chosen time (recovery_target_time).
//   - MySQL and MariaDB keep binary logs (turned on for MariaDB). Each dump
//     records its binlog position; closed binlogs are shipped. A restore
//     imports the dump and replays the binlogs up to the chosen time.
//
// The change log is kept for WindowDays (default 7) and stored under the tag
// pitr:<pod>, apart from the pod's backups and their retention.

const (
	walVolume         = "cfy-wal"
	walMount          = "/var/lib/cloudify-wal"
	pitrTagPrefix     = "pitr:"
	defaultWindowDays = 7
	baseFile          = "pgbase.tar"
)

// shipEvery is how often change logs are uploaded (shortened in tests).
var shipEvery = 2 * time.Minute

// Engines with point-in-time restore.
const (
	EnginePostgres = "postgres"
	EngineMySQL    = "mysql"
)

// PITRState is the replicated state of a pod's change-log shipping.
type PITRState struct {
	Pod         string    `json:"pod"`
	Engine      string    `json:"engine"`
	Active      bool      `json:"active"`
	ActiveSince time.Time `json:"activeSince,omitzero"`
	ShippedAt   time.Time `json:"shippedAt,omitzero"` // the log is complete up to about here
	Message     string    `json:"message,omitempty"`
	Error       string    `json:"error,omitempty"`
}

func (m *Module) pitrStates() store.Collection[PITRState] {
	return store.NewCollection[PITRState](m.c.Store, "pitr")
}

func pitrTag(pod string) string { return pitrTagPrefix + pod }

// pitrEngine returns the engine of a pod with point-in-time restore support.
func pitrEngine(p pods.Pod) string {
	app := detect(p)
	switch {
	case app == nil:
		return ""
	case app.Name == kindPostgres.Name:
		return EnginePostgres
	case app.Name == kindMySQL.Name:
		return EngineMySQL
	}
	return ""
}

func windowDays(pl Plan) int {
	if pl.WindowDays > 0 {
		return pl.WindowDays
	}
	return defaultWindowDays
}

// pgDataPath is PostgreSQL's data folder inside the pod.
func pgDataPath(p pods.Pod) string {
	if v := p.Env["PGDATA"]; v != "" {
		return v
	}
	return "/var/lib/postgresql/data"
}

// hostPathOf maps a path inside a pod to the server's folder for it (the
// pod's own volume holding it), or "". The path comes from the pod (its
// environment, or what its database reports), so it is resolved as the pod
// would ("a/../b" is "b"): the result never leaves the volume's folder.
func hostPathOf(podDir string, p pods.Pod, inPod string) string {
	if !path.IsAbs(inPod) {
		return ""
	}
	inPod = path.Clean(inPod)
	best := ""
	var vol string
	for _, v := range p.Volumes {
		if v.From != "" || !api.ValidName(v.Name) {
			continue
		}
		if (inPod == v.Path || strings.HasPrefix(inPod, v.Path+"/")) && len(v.Path) > len(best) {
			best, vol = v.Path, v.Name
		}
	}
	if best == "" {
		return ""
	}
	rest := filepath.FromSlash(strings.TrimPrefix(strings.TrimPrefix(inPod, best), "/"))
	if rest != "" && !filepath.IsLocal(rest) {
		return ""
	}
	return filepath.Join(podDir, p.Name, "volumes", vol, rest)
}

const pgArchiveCommand = `gzip -c %p > ` + walMount + `/%f.gz.part && mv ` + walMount + `/%f.gz.part ` + walMount + `/%f.gz`

func (m *Module) execOut(ctx context.Context, pod, cmd string) (string, error) {
	var out strings.Builder
	errOut, code, err := m.pods.ExecLocal(ctx, pod, cmd, nil, &out, 2*time.Minute)
	if err != nil || code != 0 {
		return "", errors.New(execErr(errOut, code, err))
	}
	return strings.TrimSpace(out.String()), nil
}

// ensurePITR turns change logging on for a pod (on its server). It is
// idempotent and may restart the pod once.
func (m *Module) ensurePITR(ctx context.Context, pl Plan) {
	p, ok := m.pods.Get(pl.Pod)
	if !ok || p.Node != m.c.NodeID || p.Status.Phase != pods.PhaseRunning {
		return
	}
	engine := pitrEngine(p)
	st, _, _ := m.pitrStates().Get(pl.Pod)
	st.Pod, st.Engine = pl.Pod, engine
	set := func(active bool, msg string, err error) {
		if active && !st.Active {
			st.ActiveSince = m.Now().UTC()
		}
		st.Active, st.Message, st.Error = active, msg, ""
		if err != nil {
			st.Error = err.Error()
		}
		_ = m.pitrStates().Put(pl.Pod, st)
	}
	switch engine {
	case EnginePostgres:
		active, msg, err := m.ensurePostgresPITR(ctx, p)
		set(active, msg, err)
	case EngineMySQL:
		active, msg, err := m.ensureMySQLPITR(ctx, p)
		set(active, msg, err)
	default:
		set(false, "", errors.New("point-in-time restore works for PostgreSQL, MySQL and MariaDB images"))
	}
}

func hasVolume(p pods.Pod, name string) bool {
	for _, v := range p.Volumes {
		if v.Name == name {
			return true
		}
	}
	return false
}

func (m *Module) ensurePostgresPITR(ctx context.Context, p pods.Pod) (bool, string, error) {
	q := func(sql string) (string, error) {
		return m.execOut(ctx, p.Name, pgUser+`psql -X -tA -U "$U" -d postgres -c "`+sql+`"`)
	}
	mode, err := q("SHOW archive_mode")
	if err != nil {
		return false, "", fmt.Errorf("reading the archive settings: %w", err)
	}
	cmd, _ := q("SHOW archive_command")
	needRestart := false
	if mode != "on" || cmd != pgArchiveCommand {
		for _, s := range []string{"ALTER SYSTEM SET archive_mode = 'on'",
			"ALTER SYSTEM SET archive_command = '" + strings.ReplaceAll(pgArchiveCommand, "'", "''") + "'",
			"ALTER SYSTEM SET archive_timeout = '60'", "ALTER SYSTEM SET wal_level = 'replica'"} {
			if _, err := q(s); err != nil {
				return false, "", fmt.Errorf("turning WAL archiving on: %w", err)
			}
		}
		if mode != "on" {
			needRestart = true
		} else if _, err := q("SELECT pg_reload_conf()"); err != nil {
			return false, "", err
		}
	}
	if !hasVolume(p, walVolume) {
		spec := pods.SpecOf(p)
		spec.Volumes = append(spec.Volumes, rt.Volume{Name: walVolume, Path: walMount})
		if _, _, err := m.pods.Update(spec, pods.System); err != nil {
			return false, "", fmt.Errorf("adding the WAL volume: %w", err)
		}
		return false, "restarting with WAL archiving", nil // the update restarts it
	}
	dir := filepath.Join(m.podDir, p.Name, "volumes", walVolume)
	if err := os.MkdirAll(dir, 0o755); err == nil {
		_ = os.Chmod(dir, 0o1777) // the database user writes here
	}
	if needRestart {
		_ = m.pods.Act(p.Name, "restart")
		return false, "restarting with WAL archiving", nil
	}
	failed, _ := q("SELECT failed_count FROM pg_stat_archiver")
	if ents, _ := filepath.Glob(filepath.Join(dir, "*.gz")); len(ents) == 0 {
		_, _ = q("SELECT pg_switch_wal()")
		return false, "waiting for the first archived WAL", nil
	}
	if failed != "" && failed != "0" {
		last, _ := q("SELECT last_failed_wal FROM pg_stat_archiver")
		return true, "", fmt.Errorf("archiving failed %s times (last %s)", failed, last)
	}
	return true, "", nil
}

const myLogBinArgs = "--log-bin=mysql-bin --server-id=1 --binlog-format=ROW"

func (m *Module) ensureMySQLPITR(ctx context.Context, p pods.Pod) (bool, string, error) {
	on, err := m.execOut(ctx, p.Name, myCred+myTool+`$(pick mariadb mysql) -uroot -N -e 'SELECT @@log_bin'`)
	if err != nil {
		return false, "", fmt.Errorf("reading the binary log setting: %w", err)
	}
	if on == "1" || strings.EqualFold(on, "on") {
		return true, "", nil
	}
	if len(p.Command) > 0 || len(p.Entrypoint) > 0 {
		return false, "", errors.New("binary logging is off and the pod has its own command; add " + myLogBinArgs + " to it")
	}
	spec := pods.SpecOf(p)
	spec.Args = append(append([]string(nil), spec.Args...), strings.Fields(myLogBinArgs)...)
	if _, _, err := m.pods.Update(spec, pods.System); err != nil {
		return false, "", fmt.Errorf("turning binary logging on: %w", err)
	}
	return false, "restarting with binary logging", nil
}

// ---- shipping ----

// shipPITR uploads the change log of a pod (on its server).
func (m *Module) shipPITR(ctx context.Context, pl Plan) error {
	p, ok := m.pods.Get(pl.Pod)
	if !ok || p.Node != m.c.NodeID {
		return nil
	}
	st, ok, _ := m.pitrStates().Get(pl.Pod)
	if !ok || !st.Active {
		return nil
	}
	d, ok, _ := m.dests.Get(pl.Destination)
	if !ok {
		return errors.New("the backup destination was removed")
	}
	var dir string
	var exclude []string
	shippedTo := m.Now().UTC()
	switch st.Engine {
	case EnginePostgres:
		dir = filepath.Join(m.podDir, p.Name, "volumes", walVolume)
		exclude = []string{filepath.Join(dir, "restore"), "*.part"}
		if p.Status.Phase == pods.PhaseRunning {
			// Close the current segment so the newest changes are included.
			_, _ = m.execOut(ctx, p.Name, pgUser+`psql -X -tA -U "$U" -d postgres -c "SELECT pg_switch_wal()"`)
			time.Sleep(2 * time.Second)
		}
	case EngineMySQL:
		var err error
		if dir, err = m.collectBinlogs(ctx, p); err != nil {
			return err
		}
	default:
		return nil
	}
	pruneOlder(dir, m.Now().Add(-time.Duration(windowDays(pl))*24*time.Hour))
	repo, err := m.connect(ctx, d)
	if err != nil {
		return err
	}
	if _, err := repo.backupExcept(ctx, host, []string{"cloudify", pitrTag(p.Name)}, []string{dir}, exclude); err != nil {
		return explain(d, err)
	}
	_ = repo.forget(ctx, host, []string{pitrTag(p.Name)}, Retention{Last: 3}, false)
	_, _ = m.pitrStates().PatchLive(p.Name, map[string]any{"shippedAt": shippedTo, "error": ""})
	return nil
}

func pruneOlder(dir string, before time.Time) {
	_ = filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return nil
		}
		if fi, err := de.Info(); err == nil && fi.ModTime().Before(before) {
			_ = os.Remove(p)
		}
		return nil
	})
}

// collectBinlogs rotates the binary log and copies the closed files to a
// folder on this server; it returns the folder.
func (m *Module) collectBinlogs(ctx context.Context, p pods.Pod) (string, error) {
	mysql := myCred + myTool + `$(pick mariadb mysql) -uroot -N -e `
	if p.Status.Phase != pods.PhaseRunning {
		return "", errors.New("the database is not running")
	}
	if _, err := m.execOut(ctx, p.Name, mysql+`'FLUSH BINARY LOGS'`); err != nil {
		return "", fmt.Errorf("rotating the binary log: %w", err)
	}
	list, err := m.execOut(ctx, p.Name, mysql+`'SHOW BINARY LOGS'`)
	if err != nil {
		return "", err
	}
	base, err := m.execOut(ctx, p.Name, mysql+`'SELECT @@log_bin_basename'`)
	if err != nil {
		return "", err
	}
	var names []string
	for _, line := range strings.Split(list, "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			names = append(names, f[0])
		}
	}
	if len(names) < 2 {
		return "", errors.New("no closed binary log yet")
	}
	// The names and the folder are what the pod's database reports, so the
	// pod chooses them: each name must be a plain file name, and the files
	// are read through a root of the pod's volumes, so neither a name nor a
	// link in a volume can lead to (or write over) the server's own files.
	vols := filepath.Join(m.podDir, p.Name, "volumes")
	src := hostPathOf(m.podDir, p, path.Dir(base))
	if src == "" {
		return "", errors.New("the binary logs are not on one of the pod's volumes")
	}
	rel, err := filepath.Rel(vols, src)
	if err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("the binary logs are not on one of the pod's volumes")
	}
	from, err := os.OpenRoot(vols)
	if err != nil {
		return "", err
	}
	defer from.Close()
	dst := filepath.Join(m.dir, "pitr", p.Name)
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return "", err
	}
	to, err := os.OpenRoot(dst)
	if err != nil {
		return "", err
	}
	defer to.Close()
	for _, n := range names[:len(names)-1] { // the last one is still being written
		if !plainName(n) {
			return "", fmt.Errorf("the database reports a binary log named %q", n)
		}
		if _, err := to.Lstat(n); err == nil {
			continue
		}
		if err := copyFile(from, filepath.Join(rel, n), to, n); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	return dst, nil
}

// plainName reports whether s names a file in a folder (no folder part,
// not "." or "..", no separator of either system).
func plainName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\`) && filepath.IsLocal(s)
}

// copyFile copies src (in root from) to dst (in root to), by way of
// dst.part. Both sides may be a pod's folders: the roots keep a link there
// from being followed out.
func copyFile(from *os.Root, src string, to *os.Root, dst string) error {
	in, err := from.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	part := dst + ".part"
	out, err := to.OpenFile(part, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = to.Remove(part)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if fi, err := in.Stat(); err == nil {
		_ = to.Chtimes(part, fi.ModTime(), fi.ModTime())
	}
	return to.Rename(part, dst)
}

// ---- backups ----

const myPITRDump = myCred + myTool + `T=$(pick mariadb-dump mysqldump); F=--master-data=2; "$T" --help 2>/dev/null | grep -q -- '--source-data' && F=--source-data=2; ` +
	`"$T" -uroot --all-databases --single-transaction --routines --events --triggers $F`

// baseBackup takes PostgreSQL's physical base backup into the stage folder.
func (m *Module) baseBackup(ctx context.Context, pod, stage string) error {
	dir := filepath.Join(stage, "dump")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(dir, baseFile))
	if err != nil {
		return err
	}
	defer f.Close()
	errOut, code, err := m.pods.ExecLocal(ctx, pod, pgUser+`pg_basebackup -U "$U" -D - -Ft -X none -c fast`, nil, f, 6*time.Hour)
	if err != nil || code != 0 {
		return errors.New(execErr(errOut, code, err))
	}
	return f.Sync()
}

var binlogPosRe = regexp.MustCompile(`(?:MASTER|SOURCE)_LOG_FILE='([^']+)',\s*(?:MASTER|SOURCE)_LOG_POS=(\d+)`)

// binlogPosition reads the binlog position a dump recorded.
func binlogPosition(dump string) (string, int64, error) {
	f, err := os.Open(dump)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	for i := 0; i < 400 && sc.Scan(); i++ {
		if mm := binlogPosRe.FindStringSubmatch(sc.Text()); mm != nil {
			pos, _ := strconv.ParseInt(mm[2], 10, 64)
			return mm[1], pos, nil
		}
	}
	return "", 0, errors.New("the dump has no binary log position")
}

// ---- restore ----

// pitrPick chooses the backup to start from: the newest one taken by the
// target time (a snapshot is stamped after its dump and base backup are
// done, so the database was consistent before that moment).
func pitrPick(snaps []Snapshot, target time.Time) *Snapshot {
	var best *Snapshot
	for i := range snaps {
		s := &snaps[i]
		if s.Time.After(target) {
			continue
		}
		if best == nil || s.Time.After(best.Time) {
			best = s
		}
	}
	return best
}

// fetchLog downloads the newest change-log snapshot of a pod into dir and
// returns when it was taken.
func (m *Module) fetchLog(ctx context.Context, d Destination, pod, dir string) (string, time.Time, error) {
	repo, err := m.repoFor(ctx, d)
	if err != nil {
		return "", time.Time{}, err
	}
	snaps, err := repo.snapshots(ctx, "", []string{pitrTag(pod)})
	if err != nil {
		return "", time.Time{}, explain(d, err)
	}
	if len(snaps) == 0 {
		return "", time.Time{}, errors.New("no change log of " + pod + " was uploaded yet")
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].Time.After(snaps[j].Time) })
	if err := repo.restore(ctx, snaps[0].ID, dir, nil); err != nil {
		return "", time.Time{}, explain(d, err)
	}
	if len(snaps[0].Paths) == 0 {
		return "", time.Time{}, errors.New("the change log of " + pod + " is empty")
	}
	rel := filepath.FromSlash(strings.TrimPrefix(snaps[0].Paths[0], "/"))
	if !filepath.IsLocal(rel) {
		return "", time.Time{}, fmt.Errorf("the change log of %s was saved from %q", pod, snaps[0].Paths[0])
	}
	return filepath.Join(dir, rel), snaps[0].Time, nil
}

// preparePostgres lays down a base backup and the WAL to replay, and
// configures recovery up to target. dstBase is the pod's folder.
func preparePostgres(spec pods.Pod, podDir, base, walDir string, target time.Time) error {
	pgdata := hostPathOf(podDir, spec, pgDataPath(spec))
	if pgdata == "" {
		return errors.New("the database folder is not on one of the pod's volumes")
	}
	// The volumes and the base backup come from the pod: all work on the
	// data folder goes through roots so a symlink the pod planted (in the
	// volume or in the tar) cannot lead outside its volumes.
	vols, err := os.OpenRoot(filepath.Join(podDir, spec.Name, "volumes"))
	if err != nil {
		return err
	}
	defer vols.Close()
	rel, err := filepath.Rel(vols.Name(), pgdata)
	if err != nil {
		return err
	}
	if err := vols.RemoveAll(rel); err != nil {
		return err
	}
	if err := vols.MkdirAll(rel, 0o700); err != nil {
		return err
	}
	data, err := vols.OpenRoot(rel)
	if err != nil {
		return err
	}
	defer data.Close()
	uid, gid, err := untar(base, data)
	if err != nil {
		return fmt.Errorf("unpacking the base backup: %w", err)
	}
	_ = data.Lchown(".", uid, gid)
	_ = data.Chmod(".", 0o700)
	// The WAL goes to <cfy-wal>/restore, also through the volumes' root.
	restoreDir := filepath.Join(walVolume, "restore")
	_ = vols.RemoveAll(restoreDir)
	if err := vols.MkdirAll(restoreDir, 0o755); err != nil {
		return err
	}
	_ = vols.Chmod(walVolume, 0o1777)
	ents, _ := os.ReadDir(walDir)
	var wal *os.Root
	if len(ents) > 0 {
		if wal, err = os.OpenRoot(walDir); err != nil {
			return err
		}
		defer wal.Close()
	}
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".gz") {
			if err := copyFile(wal, e.Name(), vols, filepath.Join(restoreDir, e.Name())); err != nil {
				return err
			}
		}
	}
	conf := fmt.Sprintf("\n# Cloudify point-in-time restore (removed once done)\nrestore_command = 'gunzip -c %s/restore/%%f.gz > %%p'\nrecovery_target_time = '%s'\nrecovery_target_action = 'promote'\n",
		walMount, target.UTC().Format("2006-01-02 15:04:05")+"+00")
	f, err := data.OpenFile("postgresql.auto.conf", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(conf); err != nil {
		f.Close()
		return err
	}
	f.Close()
	_ = data.Lchown("postgresql.auto.conf", uid, gid)
	if err := data.WriteFile("recovery.signal", nil, 0o600); err != nil {
		return err
	}
	_ = data.Lchown("recovery.signal", uid, gid)
	return nil
}

// untar unpacks a tar file into root and returns the owner of its entries.
// Everything goes through root: the tar comes from the pod, and a symlink in
// it must not let a later entry be written outside the folder.
func untar(file string, root *os.Root) (uid, gid int, err error) {
	f, err := os.Open(file)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	tr := tar.NewReader(bufio.NewReader(f))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return uid, gid, nil
		}
		if err != nil {
			return uid, gid, err
		}
		name := filepath.Clean(filepath.FromSlash(hdr.Name))
		if name == "." || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) || filepath.IsAbs(name) {
			continue
		}
		if uid == 0 && hdr.Uid != 0 {
			uid, gid = hdr.Uid, hdr.Gid
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, fs.FileMode(hdr.Mode).Perm()|0o700); err != nil {
				return uid, gid, err
			}
		case tar.TypeSymlink:
			// The link itself may point anywhere (PostgreSQL's tablespace
			// links do); root never follows it out when writing later entries.
			_ = root.Symlink(hdr.Linkname, name)
		case tar.TypeReg:
			if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
				return uid, gid, err
			}
			// Replace, never write through, whatever is already at name.
			if fi, err := root.Lstat(name); err == nil && !fi.IsDir() {
				_ = root.Remove(name)
			}
			out, err := root.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, fs.FileMode(hdr.Mode).Perm())
			if err != nil {
				return uid, gid, err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return uid, gid, err
			}
			out.Close()
		default:
			continue
		}
		_ = root.Lchown(name, hdr.Uid, hdr.Gid)
	}
}

// finishPostgres waits for recovery to end and removes the recovery settings.
func (m *Module) finishPostgres(ctx context.Context, r *Run, pod string) error {
	m.progress(r, "replaying changes up to the chosen time")
	q := func(sql string) (string, error) {
		return m.execOut(ctx, pod, pgUser+`psql -X -tA -U "$U" -d postgres -c "`+sql+`"`)
	}
	deadline := time.Now().Add(30 * time.Minute)
	for {
		if out, err := q("SELECT pg_is_in_recovery()"); err == nil && out == "f" {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("the database did not finish replaying within 30 minutes; see its logs")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	for _, s := range []string{"ALTER SYSTEM RESET restore_command", "ALTER SYSTEM RESET recovery_target_time",
		"ALTER SYSTEM RESET recovery_target_action", "SELECT pg_reload_conf()"} {
		if _, err := q(s); err != nil {
			return fmt.Errorf("clearing the recovery settings: %w", err)
		}
	}
	p, _ := m.pods.Get(pod)
	_ = os.RemoveAll(filepath.Join(m.podDir, p.Name, "volumes", walVolume, "restore"))
	return nil
}

// replayBinlogs replays shipped binary logs from the dump's position up to
// target (the dump is already imported).
func (m *Module) replayBinlogs(ctx context.Context, r *Run, pod, logDir, first string, pos int64, target time.Time) error {
	ents, err := os.ReadDir(logDir)
	if err != nil {
		return err
	}
	var files []string
	for _, e := range ents {
		if !e.IsDir() && e.Name() >= first && !strings.HasSuffix(e.Name(), ".index") && !strings.HasSuffix(e.Name(), ".part") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	if len(files) == 0 || files[0] != first {
		return fmt.Errorf("the shipped binary logs do not start at %s", first)
	}
	m.progress(r, fmt.Sprintf("replaying %d binary logs up to the chosen time", len(files)))
	if _, err := m.execOut(ctx, pod, "rm -rf /tmp/cfy-binlog && mkdir -p /tmp/cfy-binlog"); err != nil {
		return err
	}
	for _, n := range files {
		f, err := os.Open(filepath.Join(logDir, n))
		if err != nil {
			return err
		}
		errOut, code, err := m.pods.ExecLocal(ctx, pod, "cat > /tmp/cfy-binlog/"+n, f, nil, 30*time.Minute)
		f.Close()
		if err != nil || code != 0 {
			return errors.New(execErr(errOut, code, err))
		}
	}
	args := fmt.Sprintf(`--start-position=%d --stop-datetime='%s'`, pos, target.UTC().Format("2006-01-02 15:04:05"))
	var paths []string
	for _, n := range files {
		paths = append(paths, "/tmp/cfy-binlog/"+n)
	}
	cmd := myCred + myTool + `$(pick mariadb-binlog mysqlbinlog) ` + args + " " + strings.Join(paths, " ") + ` | $(pick mariadb mysql) -uroot; rc=$?; rm -rf /tmp/cfy-binlog; exit $rc`
	errOut, code, err := m.pods.ExecLocal(ctx, pod, cmd, nil, nil, 6*time.Hour)
	if err != nil || code != 0 {
		return fmt.Errorf("replaying the binary logs failed: %s", execErr(errOut, code, err))
	}
	return nil
}

// disablePITR stops shipping a pod's change log and frees the space it took
// on the server (PostgreSQL stops archiving; MySQL keeps its binary log,
// which it expires by itself).
func (m *Module) disablePITR(ctx context.Context, pl Plan) {
	p, ok := m.pods.Get(pl.Pod)
	if !ok || p.Node != m.c.NodeID {
		return
	}
	st, _, _ := m.pitrStates().Get(pl.Pod)
	if st.Engine == EnginePostgres && p.Status.Phase == pods.PhaseRunning {
		q := pgUser + `psql -X -tA -U "$U" -d postgres -c `
		if _, err := m.execOut(ctx, p.Name, q+`"ALTER SYSTEM SET archive_command = '/bin/true'"`); err != nil {
			return
		}
		_, _ = m.execOut(ctx, p.Name, q+`"SELECT pg_reload_conf()"`)
		dir := filepath.Join(m.podDir, p.Name, "volumes", walVolume)
		if ents, err := os.ReadDir(dir); err == nil {
			for _, e := range ents {
				_ = os.RemoveAll(filepath.Join(dir, e.Name())) // the folder stays mounted in the pod
			}
		}
	}
	_ = os.RemoveAll(filepath.Join(m.dir, "pitr", p.Name))
	_ = m.pitrStates().Delete(pl.Pod)
}
