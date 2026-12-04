// Package logs keeps pod console output searchable for a set time: each
// server copies its pods' console logs into daily files (one line per
// output line, prefixed with the time it was received), compresses finished
// days, and deletes them after the retention period or when a pod uses more
// than its share of space.
package logs

import (
	"bufio"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	dayLayout  = "2006-01-02"
	timeLayout = "2006-01-02T15:04:05.000Z07:00"
	maxLine    = 16 << 10
)

// dayFile is one stored day of a pod's output.
type dayFile struct {
	Day  time.Time
	Path string
	Gz   bool
	Size int64
}

// days lists a pod's stored days, oldest first.
func days(dir string) []dayFile {
	ents, _ := os.ReadDir(dir)
	var out []dayFile
	for _, e := range ents {
		name := e.Name()
		gz := strings.HasSuffix(name, ".log.gz")
		if !gz && !strings.HasSuffix(name, ".log") {
			continue
		}
		d, err := time.Parse(dayLayout, strings.TrimSuffix(strings.TrimSuffix(name, ".gz"), ".log"))
		if err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, dayFile{Day: d, Path: filepath.Join(dir, name), Gz: gz, Size: info.Size()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day.Before(out[j].Day) })
	return out
}

func (f dayFile) open() (io.ReadCloser, error) {
	r, err := os.Open(f.Path)
	if err != nil {
		return nil, err
	}
	if !f.Gz {
		return r, nil
	}
	zr, err := gzip.NewReader(r)
	if err != nil {
		r.Close()
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{zr, multiCloser{zr, r}}, nil
}

type multiCloser []io.Closer

func (m multiCloser) Close() error {
	for _, c := range m {
		_ = c.Close()
	}
	return nil
}

// compress gzips a finished day file and removes the plain one.
func compress(path string) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := path + ".gz.part"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	zw, _ := gzip.NewWriterLevel(out, gzip.BestSpeed)
	if _, err := io.Copy(zw, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := zw.Close(); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path+".gz"); err != nil {
		return err
	}
	in.Close()
	return os.Remove(path)
}

// enforce deletes days older than the retention and, oldest first, days
// beyond the size cap. Today's file is never deleted for size.
func enforce(dir string, retention time.Duration, maxBytes int64, now time.Time) {
	ds := days(dir)
	cutoff := now.UTC().Add(-retention).Truncate(24 * time.Hour)
	var total int64
	for _, d := range ds {
		total += d.Size
	}
	today := now.UTC().Format(dayLayout)
	for _, d := range ds {
		old := d.Day.Before(cutoff)
		over := maxBytes > 0 && total > maxBytes && d.Day.Format(dayLayout) != today
		if old || over {
			if os.Remove(d.Path) == nil {
				total -= d.Size
			}
		}
	}
}

// scanLines calls fn for each stored line in [since, until), oldest first.
// fn returns false to stop.
func scanLines(dir string, since, until time.Time, fn func(t time.Time, line string) bool) error {
	for _, d := range days(dir) {
		dayEnd := d.Day.Add(24 * time.Hour)
		if !dayEnd.After(since) || !d.Day.Before(until) {
			continue
		}
		r, err := d.open()
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), maxLine+64)
		stop := false
		for sc.Scan() {
			t, line, ok := parseLine(sc.Text())
			if !ok || t.Before(since) || !t.Before(until) {
				continue
			}
			if !fn(t, line) {
				stop = true
				break
			}
		}
		r.Close()
		if stop {
			return nil
		}
	}
	return nil
}

func parseLine(s string) (time.Time, string, bool) {
	i := strings.IndexByte(s, ' ')
	if i < 0 {
		return time.Time{}, "", false
	}
	t, err := time.Parse(timeLayout, s[:i])
	if err != nil {
		return time.Time{}, "", false
	}
	return t, s[i+1:], true
}
