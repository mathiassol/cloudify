package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mathiassol/cloudify/internal/fsutil"
)

// Layout is the on-disk arrangement of installed versions:
//
//	<data>/versions/<version>/cloudifyd   (+ cloudify CLI, manifest.json)
//	/usr/local/bin/cloudifyd -> <data>/versions/<current>/cloudifyd
//	<data>/update/journal.json            (in-flight update state)
type Layout struct {
	Root    string // <data>/versions
	State   string // <data>/update
	Link    string // /usr/local/bin/cloudifyd
	CLILink string // /usr/local/bin/cloudify
}

// NewLayout returns the standard layout for a data dir.
func NewLayout(dataDir string) Layout {
	return Layout{Root: filepath.Join(dataDir, "versions"), State: filepath.Join(dataDir, "update"),
		Link: "/usr/local/bin/cloudifyd", CLILink: "/usr/local/bin/cloudify"}
}

// Dir is the directory of a version.
func (l Layout) Dir(v string) string { return filepath.Join(l.Root, Normalize(v)) }

// Binary is the daemon binary of a version.
func (l Layout) Binary(v string) string { return filepath.Join(l.Dir(v), "cloudifyd") }

// Has reports whether a version's daemon is installed.
func (l Layout) Has(v string) bool {
	st, err := os.Stat(l.Binary(v))
	return err == nil && st.Mode().IsRegular() && st.Size() > 0
}

// Installed lists installed versions, newest first.
func (l Layout) Installed() []string {
	ents, _ := os.ReadDir(l.Root)
	var out []string
	for _, e := range ents {
		if e.IsDir() && l.Has(e.Name()) {
			out = append(out, e.Name())
		}
	}
	sort.Slice(out, func(i, j int) bool { return Compare(out[i], out[j]) > 0 })
	return out
}

// Current returns the version the daemon symlink points at ("" if the
// binary is not managed by the layout yet).
func (l Layout) Current() string {
	target, err := os.Readlink(l.Link)
	if err != nil {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(l.Link), target)
	}
	rel, err := filepath.Rel(l.Root, filepath.Dir(target))
	if err != nil || strings.Contains(rel, "..") {
		return ""
	}
	return rel
}

// Adopt moves an unmanaged install (plain binary at Link) into the layout as
// version v and replaces it with a symlink. exe is the running binary.
func (l Layout) Adopt(v, exe string) error {
	if Normalize(v) == "" || v == "dev" {
		return errors.New("development builds are not managed by the updater")
	}
	if l.Current() == Normalize(v) && l.Has(v) {
		return nil
	}
	if !l.Has(v) {
		if err := copyFile(exe, l.Binary(v), 0o755); err != nil {
			return fmt.Errorf("adopt current binary: %w", err)
		}
	}
	if cli, err := os.Stat(l.CLILink); err == nil && cli.Mode().IsRegular() {
		_ = copyFile(l.CLILink, filepath.Join(l.Dir(v), "cloudify"), 0o755)
	}
	return l.Switch(v)
}

// Switch atomically points the daemon (and CLI, when present) at version v.
func (l Layout) Switch(v string) error {
	if !l.Has(v) {
		return fmt.Errorf("version %s is not installed", v)
	}
	if err := atomicSymlink(l.Binary(v), l.Link); err != nil {
		return err
	}
	if cli := filepath.Join(l.Dir(v), "cloudify"); fileExists(cli) {
		_ = atomicSymlink(cli, l.CLILink)
	}
	return nil
}

func atomicSymlink(target, link string) error {
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	tmp := link + ".new"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		return err
	}
	return fsutil.SyncDir(filepath.Dir(link))
}

// Prune removes installed versions beyond the newest max, never touching keep.
func (l Layout) Prune(max int, keep ...string) {
	keepSet := map[string]bool{}
	for _, k := range keep {
		keepSet[Normalize(k)] = true
	}
	n := 0
	for _, v := range l.Installed() {
		if keepSet[v] {
			continue
		}
		n++
		if n > max {
			_ = os.RemoveAll(l.Dir(v))
		}
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".part"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	return fsutil.SyncDir(filepath.Dir(dst))
}

// ---- journal ----

// Journal phases.
const (
	PhaseProbation   = "probation"    // new version running, being health-checked
	PhaseCommitted   = "committed"    // new version accepted
	PhaseRollingBack = "rolling-back" // reverting to From
	PhaseRolledBack  = "rolled-back"  // reverted (Reason says why)
)

// Baseline is what was healthy before the switch; probation requires the new
// version to restore it.
type Baseline struct {
	RunningPods []string `json:"runningPods,omitempty"`
	Endpoints   []string `json:"endpoints,omitempty"` // podIP:port reachable before
	Tunnel      bool     `json:"tunnel,omitempty"`
	Peers       int      `json:"peers,omitempty"`
}

// Journal records an in-flight update so the new process, the guard and a
// rollback all agree on what is happening.
type Journal struct {
	Phase      string    `json:"phase"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	PlanID     string    `json:"planId,omitempty"`
	StartedAt  time.Time `json:"startedAt"`
	Deadline   time.Time `json:"deadline"`
	DBBackup   string    `json:"dbBackup,omitempty"`
	Baseline   Baseline  `json:"baseline"`
	Reason     string    `json:"reason,omitempty"`
	FinishedAt time.Time `json:"finishedAt,omitempty"`
	Checks     []string  `json:"checks,omitempty"`
}

func (l Layout) journalPath() string { return filepath.Join(l.State, "journal.json") }

// LoadJournal returns the current journal (nil when none).
func (l Layout) LoadJournal() *Journal {
	b, err := os.ReadFile(l.journalPath())
	if err != nil {
		return nil
	}
	var j Journal
	if json.Unmarshal(b, &j) != nil {
		return nil
	}
	return &j
}

// SaveJournal writes the journal atomically.
func (l Layout) SaveJournal(j *Journal) error {
	if err := os.MkdirAll(l.State, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(j, "", "  ")
	return fsutil.WriteFile(l.journalPath(), b, 0o600)
}
