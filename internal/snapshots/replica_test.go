package snapshots

import (
	"bytes"
	"crypto/rand"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// cycle runs one replication cycle from src (a pod directory) into the
// module's held copy, like the source and holder would over HTTP.
func cycle(t *testing.T, m *Module, src string, man *repManifest) (*repManifest, int64) {
	t.Helper()
	fresh, err := m.beginReplica("web", man.Gen)
	if err != nil {
		t.Fatal(err)
	}
	if fresh {
		man = &repManifest{Files: map[string]*repEntry{}}
	}
	pending := man.clone()
	var sent int64
	for pass := 0; pass < 2; pass++ {
		var buf bytes.Buffer
		zw, _ := zstd.NewWriter(&buf)
		fw := &frameWriter{w: zw}
		if err := diffPass(src, []string{"volumes/data", "volumes/db"}, pending, fw); err != nil {
			t.Fatal(err)
		}
		zw.Close()
		sent += fw.sent
		if err := m.applyReplica("web", &buf); err != nil {
			t.Fatal(err)
		}
	}
	pending.Gen++
	if err := m.commitReplica("web", ReplicaMeta{Pod: "web", Gen: pending.Gen, TakenAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return pending, sent
}

// tree lists a directory: path -> content (files), "->target" (links), "/" (dirs).
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			out[rel] = "->" + l
		case d.IsDir():
			out[rel] = "/"
		default:
			b, _ := os.ReadFile(p)
			out[rel] = string(b)
		}
		return nil
	})
	return out
}

func sameTree(t *testing.T, src, held string) {
	t.Helper()
	a, b := tree(t, filepath.Join(src, "volumes")), tree(t, filepath.Join(held, "volumes"))
	var diffs []string
	for k, v := range a {
		if b[k] != v {
			diffs = append(diffs, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			diffs = append(diffs, k+" (extra)")
		}
	}
	sort.Strings(diffs)
	if len(diffs) > 0 {
		t.Fatalf("held copy differs: %s", strings.Join(diffs, ", "))
	}
}

func write(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReplicaCycles(t *testing.T) {
	src := t.TempDir()
	m := &Module{repDir: t.TempDir()}
	held := filepath.Join(m.repDir, "held", "web", "current")
	big := make([]byte, 3*chunkSize+1234)
	_, _ = rand.Read(big)
	write(t, filepath.Join(src, "volumes/data/big.bin"), big)
	write(t, filepath.Join(src, "volumes/data/a/b/small.txt"), []byte("hello"))
	write(t, filepath.Join(src, "volumes/db/pg.conf"), []byte("x=1"))
	write(t, filepath.Join(src, "volumes/data/gone.txt"), []byte("bye"))
	if err := os.MkdirAll(filepath.Join(src, "volumes/data/empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	links := runtime.GOOS != "windows"
	if links {
		_ = os.Symlink("a/b/small.txt", filepath.Join(src, "volumes/data/link"))
	}

	man, first := cycle(t, m, src, &repManifest{Files: map[string]*repEntry{}})
	sameTree(t, src, held)
	if first < int64(len(big)) {
		t.Fatalf("first cycle sent %d bytes, want the whole data", first)
	}

	// Nothing changed: almost nothing is sent.
	man, again := cycle(t, m, src, man)
	sameTree(t, src, held)
	if again > 1024 {
		t.Fatalf("unchanged cycle sent %d bytes", again)
	}

	// One chunk of the big file changes, a file is deleted, one grows, a
	// directory becomes a file and the other way round.
	copy(big[chunkSize+10:], []byte("CHANGED"))
	write(t, filepath.Join(src, "volumes/data/big.bin"), big)
	_ = os.Remove(filepath.Join(src, "volumes/data/gone.txt"))
	write(t, filepath.Join(src, "volumes/db/pg.conf"), []byte("x=1\ny=2\n"))
	_ = os.RemoveAll(filepath.Join(src, "volumes/data/empty"))
	write(t, filepath.Join(src, "volumes/data/empty"), []byte("now a file"))
	_ = os.RemoveAll(filepath.Join(src, "volumes/data/a"))
	write(t, filepath.Join(src, "volumes/data/a"), []byte("was a directory"))
	if links {
		_ = os.Remove(filepath.Join(src, "volumes/data/link"))
		_ = os.Symlink("empty", filepath.Join(src, "volumes/data/link"))
	}
	man, delta := cycle(t, m, src, man)
	sameTree(t, src, held)
	if delta > 2*chunkSize {
		t.Fatalf("a one-chunk change sent %d bytes", delta)
	}

	// The file shrinks.
	write(t, filepath.Join(src, "volumes/data/big.bin"), big[:100])
	man, _ = cycle(t, m, src, man)
	sameTree(t, src, held)

	// A cycle that dies before its commit leaves the held copy as it was.
	write(t, filepath.Join(src, "volumes/db/pg.conf"), []byte("half"))
	if _, err := m.beginReplica("web", man.Gen); err != nil {
		t.Fatal(err)
	}
	before := tree(t, filepath.Join(held, "volumes"))
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	pending := man.clone()
	_ = diffPass(src, []string{"volumes/data", "volumes/db"}, pending, &frameWriter{w: zw})
	zw.Close()
	if err := m.applyReplica("web", &buf); err != nil {
		t.Fatal(err)
	}
	after := tree(t, filepath.Join(held, "volumes"))
	if after["db/pg.conf"] != before["db/pg.conf"] || after["db/pg.conf"] != "x=1\ny=2\n" {
		t.Fatalf("held copy changed before commit: %q", after["db/pg.conf"])
	}
	// The next cycle continues from the last commit.
	_, _ = cycle(t, m, src, man)
	sameTree(t, src, held)
	if meta, ok := m.heldMeta("web"); !ok || meta.Gen != man.Gen+1 {
		t.Fatalf("meta %+v %v", meta, ok)
	}

	// A source whose generation the holder does not have starts over.
	stale := &repManifest{Gen: 99, Files: map[string]*repEntry{}}
	if fresh, _ := m.beginReplica("web", stale.Gen); !fresh {
		t.Fatal("unknown generation not treated as fresh")
	}
}

func TestApplyRejectsEscapes(t *testing.T) {
	m := &Module{repDir: t.TempDir()}
	if _, err := m.beginReplica("web", 0); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../x", "volumes/../../x", "/etc/passwd", "other/x", "volumes/a/../../b"} {
		var buf bytes.Buffer
		zw, _ := zstd.NewWriter(&buf)
		fw := &frameWriter{w: zw}
		_ = fw.frame(frameHeader{Op: "dir", Path: p}, nil)
		zw.Close()
		if err := m.applyReplica("web", &buf); err == nil {
			t.Errorf("path %q accepted", p)
		}
	}
	// A truncated stream fails.
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	fw := &frameWriter{w: zw}
	_ = fw.frame(frameHeader{Op: "file", Path: "volumes/x/f", Size: 10}, nil)
	zw.Close()
	if err := m.applyReplica("web", io.MultiReader(&buf)); err == nil {
		t.Error("stream ending inside a file accepted")
	}
}
