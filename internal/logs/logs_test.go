package logs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func lines(t *testing.T, dir string, since, until time.Time) []string {
	t.Helper()
	var out []string
	_ = scanLines(dir, since, until, func(_ time.Time, l string) bool { out = append(out, l); return true })
	return out
}

func TestCopyRotateTruncate(t *testing.T) {
	tmp := t.TempDir()
	m := &Module{dir: filepath.Join(tmp, "logs")}
	src := filepath.Join(tmp, "console.log")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	c := &cursor{}
	_ = os.MkdirAll(m.podDir("web"), 0o700)
	appendTo := func(p, s string) {
		f, _ := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		f.WriteString(s)
		f.Close()
	}
	appendTo(src, "one\ntwo\npart")
	m.copyNew("web", src, true, c, now)
	appendTo(src, "ial\r\nthree\n")
	m.copyNew("web", src, true, c, now.Add(time.Second))
	all := func() []string { return lines(t, m.podDir("web"), now.Add(-time.Hour), now.Add(time.Hour)) }
	if got := strings.Join(all(), "|"); got != "one|two|partial|three" {
		t.Fatalf("copied %q", got)
	}
	// The runtime starts a new file and moves the old one aside (with a tail
	// we had not read yet).
	appendTo(src, "late line\n")
	if err := os.Rename(src, src+".1"); err != nil {
		t.Fatal(err)
	}
	appendTo(src, "new run\n")
	m.copyNew("web", src, true, c, now.Add(2*time.Second))
	got := strings.Join(all(), "|")
	if !strings.HasSuffix(got, "|new run") {
		t.Fatalf("after rotation: %q", got)
	}
	// Once fully copied, a large console log is emptied; writing goes on.
	truncateAbove = 4
	appendTo(src, "big enough\n")
	m.copyNew("web", src, true, c, now.Add(3*time.Second))
	truncateAbove = 16 << 20
	if fi, _ := os.Stat(src); fi.Size() != 0 {
		t.Fatalf("console log not emptied: %d bytes", fi.Size())
	}
	appendTo(src, "after truncate\n")
	m.copyNew("web", src, true, c, now.Add(3*time.Second))
	if got := all(); got[len(got)-1] != "after truncate" || got[len(got)-2] != "big enough" {
		t.Fatalf("after truncate: %v", got)
	}
	// VM logs are never emptied.
	vm := filepath.Join(tmp, "vm.log")
	appendTo(vm, "serial output\n")
	truncateAbove = 4
	cv := &cursor{}
	m.copyNew("vm", vm, false, cv, now)
	truncateAbove = 16 << 20
	if cv.out != nil {
		cv.out.Close()
	}
	if fi, _ := os.Stat(vm); fi.Size() == 0 {
		t.Fatal("VM log was emptied")
	}
	// A cursor survives a restart of Cloudify: nothing is copied twice.
	if c.out != nil {
		c.out.Close()
	}
	c2 := m.loadCursor("web")
	m.copyNew("web", src, true, c2, now.Add(4*time.Second))
	if n := strings.Count(strings.Join(all(), "|"), "after truncate"); n != 1 {
		t.Fatalf("copied %d times after reloading the cursor", n)
	}
	if c2.out != nil {
		c2.out.Close()
	}
}

func TestCompressEnforceScan(t *testing.T) {
	dir := t.TempDir()
	write := func(day, body string) {
		_ = os.WriteFile(filepath.Join(dir, day+".log"), []byte(body), 0o600)
	}
	write("2026-11-20", "2026-11-20T10:00:00.000Z very old\n")
	write("2026-12-03", "2026-12-03T10:00:00.000Z yesterday ERROR boom\n2026-12-03T11:00:00.000Z yesterday fine\n")
	write("2026-12-04", "2026-12-04T09:00:00.000Z today ERROR again\n")
	if err := compress(filepath.Join(dir, "2026-12-03.log")); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	enforce(dir, 7*24*time.Hour, 0, now)
	ds := days(dir)
	if len(ds) != 2 || !ds[0].Gz {
		t.Fatalf("days after retention: %+v", ds)
	}
	var errs []string
	_ = scanLines(dir, now.Add(-48*time.Hour), now, func(_ time.Time, l string) bool {
		if strings.Contains(l, "ERROR") {
			errs = append(errs, l)
		}
		return true
	})
	if len(errs) != 2 || errs[0] != "yesterday ERROR boom" {
		t.Fatalf("search across a compressed and a plain day: %v", errs)
	}
	// Size cap: older days go first, today stays.
	enforce(dir, 30*24*time.Hour, 1, now)
	if ds := days(dir); len(ds) != 1 || ds[0].Day.Format(dayLayout) != "2026-12-04" {
		t.Fatalf("size cap: %+v", ds)
	}
}
